package aria

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sources"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// ESXi hosts from Aria (docs/sources.md, "ESXi hosts from Aria"). The owner
// asked "look at the ESX in vROps and see what paths it has": per HostSystem,
// read once an hour with the resource list, its properties
//   config|storageDevice|plugStoreTopology|numberofPath   (total paths)
//   config|storageDevice|multipathInfo|numberofActivePath (active)
//   config|storageDevice|multipathInfo|multipathPolicy
//   storageAdapter:<vmhbaN>|port_WWN                       (FC HBAs)
// and every cycle its instanced stats
//   storageAdapter:<vmhbaN>|totalReadLatency_average ...   (per HBA)
//   disk:<naa>|deviceLatency_average, kernelLatency_average ... (DAVG/KAVG per LUN)
// Spellings differ between versions and policies ("configuration|storagedevice|...",
// case): the real keys are learned from one host's property and stat key lists
// once per list, like keyalias.go. Per-LUN series are capped per host
// (aria.host_luns) and kept only for LUNs kuparashit lists for that host.

// HostKind is Aria's resource kind of an ESXi host.
const HostKind = "HostSystem"

const (
	pathPropsLatest = "/suite-api/api/resources/properties/latest/query"
	pathPropsBulk   = "/suite-api/api/resources/properties"
	// hostBatch: hosts per stats query; propBatch: per latest-properties
	// query; propBulkBatch: per GET of every property (the fallback, ids in
	// the URL).
	hostBatch     = 100
	propBatch     = 500
	propBulkBatch = 50
	// hostKeysMax caps the stat keys of one host stats query: a batch whose
	// LUNs would need more is split.
	hostKeysMax = 2000
)

// KupHost is one ESXi host as kuparashit lists it.
type KupHost struct {
	VC, Name, Cluster string
	WWPNs             []string // normalised aa:bb:...
	LUNs              []string // normalised; the LUNs its VMs use first
}

// HostsFromExports lists the kuparashit hosts with their WWPNs and LUNs,
// the LUNs its VMs use (datastores, RDMs) first.
func HostsFromExports(ex []*kuparashit.Export) []KupHost {
	var out []KupHost
	// One copy of each device name: a shared LUN is in the list of every
	// host of its cluster (~1M host-LUN pairs at full scale, ~130 MB as
	// separate strings, kept by the collector between cycles).
	names := map[string]string{}
	naa := func(n string) string {
		x := kuparashit.NormNAA(n)
		if y, ok := names[x]; ok {
			return y
		}
		names[x] = x
		return x
	}
	for _, e := range ex {
		used := map[string][]string{} // lower host -> naas in use
		for _, v := range e.VMs {
			h := strings.ToLower(strings.TrimSpace(v.Hostname))
			for _, ds := range v.AllDatastores() {
				for _, n := range e.DS[ds].Devices() {
					used[h] = append(used[h], naa(n))
				}
			}
			for _, n := range v.NAAs {
				used[h] = append(used[h], naa(n))
			}
		}
		for name, h := range e.ESX {
			k := KupHost{VC: e.VC, Name: name, Cluster: h.Cluster}
			for _, w := range h.PWWNs {
				k.WWPNs = append(k.WWPNs, kuparashit.NormWWPN(w))
			}
			sees := map[string]bool{}
			for _, n := range h.LUNs {
				sees[naa(n)] = true
			}
			seen := map[string]bool{}
			for _, n := range used[strings.ToLower(name)] {
				if sees[n] && !seen[n] {
					seen[n] = true
					k.LUNs = append(k.LUNs, n)
				}
			}
			rest := make([]string, 0, len(sees))
			for n := range sees {
				if !seen[n] {
					rest = append(rest, n)
				}
			}
			sort.Strings(rest)
			k.LUNs = append(k.LUNs, rest...)
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].VC != out[j].VC {
			return out[i].VC < out[j].VC
		}
		if out[i].Cluster != out[j].Cluster {
			return out[i].Cluster < out[j].Cluster
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// keyRef is a learned key: group as Aria spells it ("storageAdapter") and
// the stat after the last "|" ("totalReadLatency_average").
type keyRef struct{ group, stat string }

func (k keyRef) of(instance string) string { return k.group + ":" + instance + "|" + k.stat }

// hostKeys are the keys this Aria uses for hosts.
type hostKeys struct {
	paths, active, policy string            // property keys, "" when not found
	wwn                   keyRef            // storageAdapter:<x>|port_WWN
	hba                   map[string]keyRef // metric name -> stat
	disk                  map[string]keyRef // metric name -> stat
	adapters              []string          // adapter instances the learning host has
	learned               bool              // from a real host's lists (not the defaults)
	diskListed            bool              // the learning host lists per-LUN stats
	diskNAAs              []string          // its LUN instances (for the probe)
	depth                 keyRef            // disk:<naa>|maxQueueDepth_average when listed (hostqdepth.go)
	depthOn               bool              // this cycle asks for it (hourly)
}

// Canonical spellings, used when a list does not show a key.
var (
	propPaths  = "config|storageDevice|plugStoreTopology|numberofPath"
	propActive = "config|storageDevice|multipathInfo|numberofActivePath"
	propPolicy = "config|storageDevice|multipathInfo|multipathPolicy"
	hbaStats   = map[string]string{ // lower stat -> metric
		"totalreadlatency_average":    "sanset_esx_hba_read_latency_ms",
		"totalwritelatency_average":   "sanset_esx_hba_write_latency_ms",
		"numberreadaveraged_average":  "sanset_esx_hba_read_iops",
		"numberwriteaveraged_average": "sanset_esx_hba_write_iops",
		"queuelatency_average":        "sanset_esx_hba_queue_ms",
		"outstandingios_average":      "sanset_esx_hba_outstanding_io",
	}
	diskStats = map[string]string{
		"devicelatency_average": "sanset_esx_lun_device_latency_ms",
		"kernellatency_average": "sanset_esx_lun_kernel_latency_ms",
		"queuelatency_average":  "sanset_esx_lun_queue_latency_ms",
		"totallatency_average":  "sanset_esx_lun_total_latency_ms",
	}
	hbaCanon = map[string]string{
		"sanset_esx_hba_read_latency_ms": "totalReadLatency_average", "sanset_esx_hba_write_latency_ms": "totalWriteLatency_average",
		"sanset_esx_hba_read_iops": "numberReadAveraged_average", "sanset_esx_hba_write_iops": "numberWriteAveraged_average",
		"sanset_esx_hba_queue_ms": "queueLatency_average", "sanset_esx_hba_outstanding_io": "outstandingIOs_average",
		// KBps read and written by the HBA (vSphere storageAdapter.read/write): the HBA card's MB/s.
		"sanset_esx_hba_read_kbps": "read_average", "sanset_esx_hba_write_kbps": "write_average",
	}
	diskCanon = map[string]string{
		"sanset_esx_lun_device_latency_ms": "deviceLatency_average", "sanset_esx_lun_kernel_latency_ms": "kernelLatency_average",
		"sanset_esx_lun_queue_latency_ms": "queueLatency_average", "sanset_esx_lun_total_latency_ms": "totalLatency_average",
	}
)

func defaultHostKeys() hostKeys {
	k := hostKeys{paths: propPaths, active: propActive, policy: propPolicy, wwn: keyRef{"storageAdapter", "port_WWN"},
		hba: map[string]keyRef{}, disk: map[string]keyRef{}}
	for m, s := range hbaCanon {
		k.hba[m] = keyRef{"storageAdapter", s}
	}
	for m, s := range diskCanon {
		k.disk[m] = keyRef{"disk", s}
	}
	return k
}

// splitKey: "storageAdapter:vmhba2|port_WWN" -> group "storageAdapter",
// instance "vmhba2", stat "port_WWN". A key without "|" has no group.
func splitKey(k string) (group, instance, stat string) {
	i := strings.Index(k, "|")
	if i < 0 {
		return "", "", k
	}
	g := k[:i]
	stat = k[strings.LastIndex(k, "|")+1:]
	group, instance, _ = strings.Cut(g, ":")
	return group, instance, stat
}

func lowerAlnum(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// learnHostKeys reads the keys one host has (props: its property names,
// stats: its stat keys; either may be nil) into hostKeys. Missing ones keep
// the canonical spelling.
func learnHostKeys(props, stats []string) hostKeys {
	k := defaultHostKeys()
	k.learned = len(props)+len(stats) > 0
	adapters := map[string]bool{}
	for _, p := range props {
		switch propKind(p) {
		case "paths":
			k.paths = p
		case "active":
			k.active = p
		case "policy":
			k.policy = p
		}
		if g, inst, st := splitKey(p); strings.EqualFold(g, "storageAdapter") && inst != "" && (lowerAlnum(st) == "port_wwn" || lowerAlnum(st) == "portwwn") {
			k.wwn = keyRef{g, st}
			adapters[inst] = true
		}
	}
	for _, s := range stats {
		g, inst, st := splitKey(s)
		if inst == "" {
			continue
		}
		ls := strings.ToLower(st)
		switch lg := strings.ToLower(g); {
		case lg == "storageadapter":
			if m, ok := hbaStats[ls]; ok {
				k.hba[m] = keyRef{g, st}
				adapters[inst] = true
			}
		case lg == "disk" || lg == "storagedevice":
			li := strings.ToLower(inst)
			if m, ok := diskStats[ls]; ok && (strings.HasPrefix(li, "naa.") || strings.HasPrefix(li, "eui.") || strings.HasPrefix(li, "t10.")) {
				k.disk[m] = keyRef{g, st}
				if !k.diskListed || k.diskNAAs[len(k.diskNAAs)-1] != inst {
					k.diskNAAs = append(k.diskNAAs, inst)
				}
				k.diskListed = true
			}
		}
	}
	for a := range adapters {
		k.adapters = append(k.adapters, a)
	}
	sort.Strings(k.adapters)
	k.depth = depthKeyFrom(stats) // queue depth, asked hourly (hostqdepth.go)
	return k
}

// propKind classifies a property name in any spelling seen
// ("config|storageDevice|..." or "configuration|storagedevice|...", case):
// "paths", "active", "policy" or "".
func propKind(p string) string {
	low := strings.ToLower(p)
	last := lowerAlnum(p[strings.LastIndex(p, "|")+1:])
	switch {
	case strings.Contains(low, "plugstoretopology") && strings.HasPrefix(last, "numberofpath"):
		return "paths"
	case strings.Contains(low, "multipathinfo") && strings.HasPrefix(last, "numberofactivepath"):
		return "active"
	case strings.Contains(low, "multipathinfo") && (last == "multipathpolicy" || last == "policy"):
		return "policy"
	}
	return ""
}

// HostProps is what the properties say about one host.
type HostProps struct {
	Paths, Active float64 // -1 when not given
	Policy        string
	WWPN          map[string]string // vmhba -> normalised WWPN (FC adapters only)
}

// parseHostProps reads one host's properties with the learned keys.
func parseHostProps(k hostKeys, props map[string]string) HostProps {
	h := HostProps{Paths: -1, Active: -1, WWPN: map[string]string{}}
	num := func(s string) float64 {
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return -1
		}
		return f
	}
	for name, v := range props {
		switch propKind(name) {
		case "paths":
			h.Paths = num(v)
		case "active":
			h.Active = num(v)
		case "policy":
			h.Policy = strings.TrimSpace(v)
		default:
			g, inst, st := splitKey(name)
			if ls := lowerAlnum(st); inst != "" && strings.EqualFold(g, k.wwn.group) && (ls == "port_wwn" || ls == "portwwn") {
				if w := kuparashit.NormWWPN(v); len(w) == 23 {
					h.WWPN[inst] = w
				}
			}
		}
	}
	return h
}

// PropertiesOf lists one resource's properties (name -> value).
func (c *Client) PropertiesOf(ctx context.Context, id string) (map[string]string, error) {
	var resp struct {
		Property []struct {
			Name  string
			Value anyText
		} `json:"property"`
	}
	path := pathList + "/" + url.PathEscape(id) + "/properties"
	if err := c.authed(ctx, func() error { return c.http.GetJSON(ctx, path, &resp) }); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(resp.Property))
	for _, p := range resp.Property {
		out[p.Name] = string(p.Value)
	}
	return out, nil
}

// propContent is one property in the latest-properties answer: the key as
// a string or {"key": ...}, string values or numbers.
type propContent struct {
	StatKey    any       `json:"statKey"`
	Values     []anyText `json:"values"`
	Data       []statNum `json:"data"`
	Timestamps []statNum `json:"timestamps"`
}

// anyText is a property value read as text whatever JSON type it came as
// (string, number, boolean); null is "".
type anyText string

func (t *anyText) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return nil
		}
		*t = anyText(s)
		return nil
	}
	if string(b) != "null" && len(b) > 0 && b[0] != '{' && b[0] != '[' {
		*t = anyText(b)
	}
	return nil
}

func (p propContent) key() string {
	switch k := p.StatKey.(type) {
	case string:
		return k
	case map[string]any:
		s, _ := k["key"].(string)
		return s
	}
	return ""
}

func (p propContent) value() (string, bool) {
	if n := len(p.Values); n > 0 {
		return string(p.Values[n-1]), true
	}
	if n := len(p.Data); n > 0 && p.Data[n-1].ok {
		return strconv.FormatFloat(p.Data[n-1].v, 'f', -1, 64), true
	}
	return "", false
}

// QueryProperties reads the latest properties of ids: the given keys
// through POST properties/latest/query (one call per 500 hosts), or, where
// this Aria does not have it (404, 405, 400), every property through GET
// resources/properties?resourceId=... (50 per call). bulk says which.
func (c *Client) QueryProperties(ctx context.Context, ids, keys []string) (out map[string]map[string]string, bulk bool, err error) {
	out = map[string]map[string]string{}
	if !c.propsBulk.Load() {
		for _, b := range chunk(ids, propBatch) {
			var resp struct {
				Values []struct {
					ResourceID string `json:"resourceId"`
					Contents   struct {
						Content []propContent `json:"property-content"`
					} `json:"property-contents"`
				} `json:"values"`
			}
			body := map[string]any{"resourceIds": b, "propertyKeys": keys, "instanced": true}
			err = c.authed(ctx, func() error { return c.http.PostJSON(ctx, pathPropsLatest, body, &resp) })
			var se *httpx.StatusError
			if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusMethodNotAllowed || se.Code == http.StatusBadRequest) {
				c.propsBulk.Store(true)
				slog.Info("aria: no latest-properties query here; reading every host property", "instance", c.src.Name, "status", se.Code)
				break
			}
			if err != nil {
				return out, false, err
			}
			for _, v := range resp.Values {
				m := out[v.ResourceID]
				if m == nil {
					m = map[string]string{}
					out[v.ResourceID] = m
				}
				for _, p := range v.Contents.Content {
					if val, ok := p.value(); ok && p.key() != "" {
						m[p.key()] = val
					}
				}
			}
		}
		if !c.propsBulk.Load() {
			return out, false, nil
		}
	}
	out = map[string]map[string]string{}
	for _, b := range chunk(ids, propBulkBatch) {
		q := url.Values{}
		for _, id := range b {
			q.Add("resourceId", id)
		}
		var resp struct {
			List []struct {
				ResourceID string `json:"resourceId"`
				Property   []struct {
					Name  string
					Value anyText
				} `json:"property"`
			} `json:"resourcePropertiesList"`
		}
		if err := c.authed(ctx, func() error { return c.http.GetJSON(ctx, pathPropsBulk+"?"+q.Encode(), &resp) }); err != nil {
			return out, true, err
		}
		for _, r := range resp.List {
			m := map[string]string{}
			for _, p := range r.Property {
				m[p.Name] = string(p.Value)
			}
			out[r.ResourceID] = m
		}
	}
	return out, true, nil
}

// propKeys are the property keys asked: paths, active, policy and the WWN
// of every adapter instance the learning host has plus vmhba0-15.
func (k hostKeys) propKeys() []string {
	keys := []string{k.paths, k.active, k.policy}
	seen := map[string]bool{}
	for _, a := range k.adapters {
		seen[a] = true
		keys = append(keys, k.wwn.of(a))
	}
	for i := 0; i < 16; i++ {
		if a := "vmhba" + strconv.Itoa(i); !seen[a] {
			keys = append(keys, k.wwn.of(a))
		}
	}
	return keys
}

// hostRow is one Aria host SANset reads.
type hostRow struct {
	Resource
	vc, host string // kuparashit vCenter and host name; host = Aria's name when unmapped
	kup      *KupHost
	props    HostProps
	luns     []string // per-LUN stats asked (capped)
}

// hostCol is the host part of the collector.
type hostCol struct {
	res     []Resource
	at      time.Time // last host list
	keys    hostKeys
	rows    []hostRow
	byID    map[string]int
	lastEnd time.Time
	// last cycle's findings, for the probe and problems
	gotHBA, gotDisk int
	unmapped        int
	wwpnMiss        int
	bulk            bool
	props           map[string]HostProps  // by Aria id, read hourly
	pendingEnd      time.Time             // newest host sample of the cycle not yet written
	depth           map[[3]string]float64 // vc, host, naa -> queue depth, re-sent every cycle (hostqdepth.go)
	depthAt         time.Time             // when it was last asked
}

// remap matches the hosts to kuparashit again (cheap: every cycle) and
// reports what does not match once per list (report).
func (h *hostCol) remap(col *Collector, report bool) {
	var kup []KupHost
	if col.Hosts != nil {
		kup = col.Hosts()
	}
	h.rows, h.unmapped = mapHosts(h.res, col.VC, kup, col.c.src.Aria.HostLUNs)
	h.byID = make(map[string]int, len(h.rows))
	h.wwpnMiss = 0
	for i := range h.rows {
		r := &h.rows[i]
		h.byID[r.ID] = i
		r.props = h.props[r.ID]
		if r.props.WWPN == nil {
			r.props = HostProps{Paths: -1, Active: -1}
		}
		if r.kup != nil {
			for _, w := range r.props.WWPN {
				if !hostHas(r.kup.WWPNs, w) {
					h.wwpnMiss++
				}
			}
		}
	}
	if !report {
		return
	}
	src := col.c.src
	if h.unmapped > 0 {
		sources.Problem(config.TypeAria, src.Name, "host_unmapped", fmt.Sprintf(
			"%d of %d ESXi hosts in Aria match no kuparashit host (vCenter and name): their paths and HBA latency are kept under Aria's name", h.unmapped, len(h.rows)))
	}
	if h.wwpnMiss > 0 {
		sources.Problem(config.TypeAria, src.Name, "host_wwpn_unknown", fmt.Sprintf(
			"%d HBA WWPNs Aria reports are not in the host's kuparashit pwwns", h.wwpnMiss))
	}
}

// mapHosts gives each Aria host its kuparashit vCenter and name: the
// vCenter by VCID (as for VMs); the name exact (any case), else by its
// first DNS label (FQDN vs short) when that is unique in the vCenter. A
// host whose vCenter is unknown is matched by name across vCenters when
// only one has it.
func mapHosts(res []Resource, vcOf func(Resource) string, kup []KupHost, perHost int) (rows []hostRow, unmapped int) {
	full, short := map[string]*KupHost{}, map[string]*KupHost{}
	anyFull, anyShort := map[string][]*KupHost{}, map[string][]*KupHost{}
	dup := map[string]bool{}
	for i := range kup {
		h := &kup[i]
		n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h.Name), "."))
		s, _, _ := strings.Cut(n, ".")
		vc := strings.ToLower(h.VC)
		full[vc+"/"+n] = h
		if _, ok := short[vc+"/"+s]; ok {
			dup[vc+"/"+s] = true
		}
		short[vc+"/"+s] = h
		anyFull[n] = append(anyFull[n], h)
		anyShort[s] = append(anyShort[s], h)
	}
	for _, r := range res {
		n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(r.Name), "."))
		s, _, _ := strings.Cut(n, ".")
		row := hostRow{Resource: r, host: r.Name}
		vc := vcOf(r)
		lv := strings.ToLower(vc)
		var k *KupHost
		switch {
		case vc != "" && full[lv+"/"+n] != nil:
			k = full[lv+"/"+n]
		case vc != "" && !dup[lv+"/"+s] && short[lv+"/"+s] != nil:
			k = short[lv+"/"+s]
		case vc == "" && len(anyFull[n]) == 1:
			k = anyFull[n][0]
		case vc == "" && len(anyShort[s]) == 1:
			k = anyShort[s][0]
		}
		row.vc = vc
		if k != nil {
			row.vc, row.host, row.kup = k.VC, k.Name, k
			if perHost > 0 {
				row.luns = k.LUNs[:min(perHost, len(k.LUNs))]
			}
		} else {
			unmapped++
		}
		rows = append(rows, row)
	}
	return rows, unmapped
}

// hostBatches groups hosts (already in vCenter and cluster order) so that
// one stats query holds at most hostBatch hosts and hostKeysMax keys.
func hostBatches(rows []hostRow, adapterKeys, diskKeys int) [][]int {
	var out [][]int
	var cur []int
	naas := map[string]bool{}
	for i, r := range rows {
		add := 0
		for _, n := range r.luns {
			if !naas[n] {
				add++
			}
		}
		if len(cur) > 0 && (len(cur) >= hostBatch || adapterKeys+(len(naas)+add)*diskKeys > hostKeysMax) {
			out = append(out, cur)
			cur, naas = nil, map[string]bool{}
		}
		cur = append(cur, i)
		for _, n := range r.luns {
			naas[n] = true
		}
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// statKeysFor are the stat keys of one batch: every HBA stat of every
// adapter its hosts have (WWNs read, else the learning host's), and every
// per-LUN stat of their LUNs.
func (k hostKeys) statKeysFor(rows []hostRow, idx []int) []string {
	ads := map[string]bool{}
	naas := map[string]bool{}
	for _, i := range idx {
		for a := range rows[i].props.WWPN {
			ads[a] = true
		}
		for _, n := range rows[i].luns {
			naas[n] = true
		}
	}
	if len(ads) == 0 {
		for _, a := range k.adapters {
			ads[a] = true
		}
	}
	if len(ads) == 0 { // nothing listed anywhere: the usual FC adapter names
		for i := 0; i < 8; i++ {
			ads["vmhba"+strconv.Itoa(i)] = true
		}
	}
	var keys []string
	for a := range ads {
		for _, r := range k.hba {
			keys = append(keys, r.of(a))
		}
	}
	for n := range naas {
		for _, r := range k.disk {
			keys = append(keys, r.of(n))
		}
	}
	keys = append(keys, k.depthKeys(naas)...)
	keys = append(keys, hostCPUKey) // one key more in the same call: host CPU usage (host page, "limit vs contention")
	sort.Strings(keys)
	return keys
}

// hostCPUKey is the host's CPU usage, % (vSphere cpu.usage.average), read
// in the same stats call as the HBA numbers: no call of its own.
const (
	hostCPUKey    = "cpu|usage_average"
	hostCPUMetric = "sanset_esx_cpu_usage_pct"
)

// hostSamples turns a host stats answer into samples: HBA stats of FC
// adapters (those with a WWN; every adapter when the host has no WWN read),
// per-LUN stats of the LUNs asked.
func (k hostKeys) hostSamples(rows []hostRow, byID map[string]int, in []Sample, instance string) (out []metrics.Sample, hba, disk int) {
	hbaOf, diskOf := map[string]string{}, map[string]string{}
	for m, r := range k.hba {
		hbaOf[strings.ToLower(r.group+"|"+r.stat)] = m
	}
	for m, r := range k.disk {
		diskOf[strings.ToLower(r.group+"|"+r.stat)] = m
	}
	for _, s := range in {
		i, ok := byID[s.ResourceID]
		if !ok {
			continue
		}
		r := &rows[i]
		if strings.EqualFold(s.Key, hostCPUKey) {
			out = append(out, metrics.NewSample(hostCPUMetric, s.Value, s.Time, metrics.L("vc", r.vc), metrics.L("host", r.host), metrics.L("instance", instance)))
			continue
		}
		g, inst, st := splitKey(s.Key)
		gk := strings.ToLower(g + "|" + st)
		if m, ok := hbaOf[gk]; ok {
			w, fc := r.props.WWPN[inst]
			if !fc && len(r.props.WWPN) > 0 {
				continue // not an FC adapter (local controller, iSCSI)
			}
			out = append(out, metrics.NewSample(m, s.Value, s.Time, metrics.L("vc", r.vc), metrics.L("host", r.host),
				metrics.L("hba", inst), metrics.L("wwpn", w), metrics.L("instance", instance)))
			hba++
			continue
		}
		if k.isDepth(gk) && hostHas(r.luns, kuparashit.NormNAA(inst)) { // queue depth (hostqdepth.go)
			out = append(out, metrics.NewSample(depthMetric, s.Value, s.Time, metrics.L("vc", r.vc), metrics.L("host", r.host),
				metrics.L("naa", kuparashit.NormNAA(inst)), metrics.L("instance", instance)))
			continue
		}
		if m, ok := diskOf[gk]; ok {
			naa := kuparashit.NormNAA(inst)
			if !hostHas(r.luns, naa) {
				continue // not a LUN SANset keeps for this host
			}
			out = append(out, metrics.NewSample(m, s.Value, s.Time, metrics.L("vc", r.vc), metrics.L("host", r.host),
				metrics.L("naa", naa), metrics.L("instance", instance)))
			disk++
		}
	}
	return out, hba, disk
}

func hostHas(luns []string, n string) bool {
	for _, x := range luns {
		if x == n {
			return true
		}
	}
	return false
}

// hostState are the hourly properties as gauges, sent every cycle (the
// collector re-emits them between cycles).
func (h *hostCol) hostState(now time.Time, instance string) []metrics.Sample {
	var out []metrics.Sample
	withProps := 0
	for _, r := range h.rows {
		l := []metrics.Label{metrics.L("vc", r.vc), metrics.L("host", r.host), metrics.L("instance", instance)}
		if r.props.Paths >= 0 {
			out = append(out, metrics.NewSample("sanset_esx_paths", r.props.Paths, now, l...))
			withProps++
		}
		if r.props.Active >= 0 {
			out = append(out, metrics.NewSample("sanset_esx_paths_active", r.props.Active, now, l...))
		}
		if r.props.Policy != "" {
			out = append(out, metrics.NewSample("sanset_esx_multipath_policy", 1, now, append(l, metrics.L("policy", r.props.Policy))...))
		}
	}
	out = append(out,
		metrics.NewSample("sanset_aria_hosts", float64(len(h.rows)), now, metrics.L("instance", instance)),
		metrics.NewSample("sanset_aria_hosts_unmapped", float64(h.unmapped), now, metrics.L("instance", instance)),
		metrics.NewSample("sanset_aria_hosts_with_paths", float64(withProps), now, metrics.L("instance", instance)))
	return out
}

// hostCycle reads the hosts: list, keys and properties hourly, stats every
// cycle. Errors are the host part's own; they never fail the VM cycle.
func (col *Collector) hostCycle(ctx context.Context, now time.Time) (samples, state []metrics.Sample, err error) {
	src := col.c.src
	if !src.Aria.HostsOn() {
		return nil, nil, nil
	}
	if col.h == nil {
		col.h = &hostCol{}
	}
	h := col.h
	iv := src.Interval.Duration
	if h.res == nil || now.Sub(h.at) >= time.Hour {
		res, _, lerr := col.c.list(ctx, HostKind)
		if lerr != nil && len(res) == 0 {
			if h.res == nil {
				return nil, nil, fmt.Errorf("list %s: %w", HostKind, lerr)
			}
		} else {
			live, _ := liveOnly(res)
			h.res, h.at = live, now
			h.keys = col.c.learnHostKeysFrom(ctx, live)
			ids := make([]string, len(live))
			for i, r := range live {
				ids[i] = r.ID
			}
			props, bulk, perr := col.c.QueryProperties(ctx, ids, h.keys.propKeys())
			h.bulk = bulk
			if perr != nil {
				slog.Warn("aria: host properties", "instance", src.Name, "err", perr)
			}
			h.props = make(map[string]HostProps, len(live))
			for _, id := range ids {
				h.props[id] = parseHostProps(h.keys, props[id])
			}
			h.remap(col, true)
		}
	}
	h.remap(col, false) // kuparashit hosts may have arrived since (first topology build)
	state = h.hostState(now, src.Name)
	if len(h.rows) == 0 {
		return nil, state, nil
	}
	begin := now.Add(-2 * iv)
	if !h.lastEnd.IsZero() {
		begin = h.lastEnd.Add(-iv)
		if floor := now.Add(-col.RefillStep); col.RefillStep > 0 && begin.Before(floor) {
			begin = floor // hosts refill at most one step: VM numbers come first
		}
	}
	nh := len(h.keys.hba)
	ads := max(len(h.keys.adapters), 4)
	h.gotHBA, h.gotDisk = 0, 0
	var newest time.Time
	h.keys.depthOn = h.depthDue(now)
	diskKeys := len(h.keys.disk)
	if h.keys.depthOn && h.keys.depth.stat != "" {
		diskKeys++
	}
	for _, idx := range hostBatches(h.rows, ads*nh, diskKeys) {
		ids := make([]string, len(idx))
		for j, i := range idx {
			ids[j] = h.rows[i].ID
		}
		a, qerr := col.c.queryStatsWith(ctx, ids, h.keys.statKeysFor(h.rows, idx), begin, now)
		if qerr != nil {
			err = qerr
			if httpx.IsUnavailable(qerr) {
				break
			}
			continue
		}
		s, nb, nd := h.keys.hostSamples(h.rows, h.byID, a.Samples, src.Name)
		s = h.takeDepth(s)
		samples = append(samples, s...)
		h.gotHBA += nb
		h.gotDisk += nd
		for _, x := range a.Samples {
			if x.Time.After(newest) {
				newest = x.Time
			}
		}
	}
	h.pendingEnd = time.Time{}
	if err == nil {
		h.pendingEnd = newest // applied by the cycle's Commit, after the write
		if h.keys.depthOn {
			h.depthAt = now
		}
	}
	state = append(state, h.depthState(now, src.Name)...)
	return samples, state, err
}

// learnHostKeysFrom asks one collecting host for its property and stat
// keys (two small calls, once per host list).
func (c *Client) learnHostKeysFrom(ctx context.Context, res []Resource) hostKeys {
	id := c.firstCollecting(res)
	if id == "" {
		return defaultHostKeys()
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var props []string
	if m, err := c.PropertiesOf(cctx, id); err == nil {
		for k := range m {
			props = append(props, k)
		}
	} else {
		slog.Info("aria: one host's properties not read (keys stay the usual ones)", "instance", c.src.Name, "err", err)
	}
	stats, err := c.StatKeysOf(cctx, id)
	if err != nil {
		slog.Info("aria: one host's stat keys not read (keys stay the usual ones)", "instance", c.src.Name, "err", err)
	}
	return learnHostKeys(props, stats)
}

// probeHosts is the probe's host part: rows "aria host paths keys", "aria
// HBA metrics" and "aria per-LUN DAVG/KAVG", each saying what was found or
// is missing.
func (c *Client) probeHosts(ctx context.Context, rec *probe.Recorder, now time.Time) {
	if !c.src.Aria.HostsOn() {
		rec.R.Check(probe.Info, "aria host paths keys", "aria.hosts is off: ESXi host paths and HBA latency are not read")
		return
	}
	var res []Resource
	if err := rec.Step("list "+HostKind, func() (int, error) {
		var err error
		res, _, err = c.list(ctx, HostKind)
		res, _ = liveOnly(res)
		return len(res), err
	}); err != nil || len(res) == 0 {
		rec.R.Check(probe.Warn, "aria host paths keys", "no ESXi hosts (HostSystem) listed: host paths and HBA latency cannot be read")
		return
	}
	var k hostKeys
	_ = rec.Step("keys of one host", func() (int, error) {
		k = c.learnHostKeysFrom(ctx, res)
		return len(k.adapters), nil
	})
	ids := make([]string, len(res))
	for i, r := range res {
		ids[i] = r.ID
	}
	var props map[string]map[string]string
	var bulk bool
	_ = rec.Step(fmt.Sprintf("host properties, %d hosts", len(ids)), func() (int, error) {
		var err error
		props, bulk, err = c.QueryProperties(ctx, ids, k.propKeys())
		return len(props), err
	})
	withPaths, inactive, withWWN := 0, 0, 0
	policies := map[string]int{}
	for _, id := range ids {
		hp := parseHostProps(k, props[id])
		if hp.Paths >= 0 {
			withPaths++
		}
		if hp.Paths >= 0 && hp.Active >= 0 && hp.Active < hp.Paths {
			inactive++
		}
		if len(hp.WWPN) > 0 {
			withWWN++
		}
		if hp.Policy != "" {
			policies[hp.Policy]++
		}
	}
	how := "POST properties/latest/query"
	if bulk {
		how = "GET resources/properties (this Aria has no latest-properties query: every property is read, 50 hosts per call)"
	}
	line := fmt.Sprintf("%d of %d hosts with path counts (%s; %s), %d with fewer active paths than total, %d with FC HBA WWNs (%s); read by %s",
		withPaths, len(ids), k.paths, k.active, inactive, withWWN, k.wwn.of("<vmhba>"), how)
	lvl := probe.Info
	if withPaths == 0 {
		lvl = probe.Warn
		line = fmt.Sprintf("no host has %s: the host page's Paths card stays empty (keys this Aria has: %s)", k.paths, hostKeysLine(k))
	}
	if len(policies) > 0 {
		var ps []string
		for p, n := range policies {
			ps = append(ps, fmt.Sprintf("%s=%d", p, n))
		}
		sort.Strings(ps)
		line += "; policies " + strings.Join(ps, ", ")
	}
	rec.R.Check(lvl, "aria host paths keys", line)

	// HBA and per-LUN stats: one query for up to 100 hosts, the learning
	// host's LUN instances for the per-LUN part.
	b := ids[:min(hostBatch, len(ids))]
	rows := make([]hostRow, len(b))
	byID := map[string]int{}
	for i, id := range b {
		rows[i] = hostRow{Resource: Resource{ID: id}, props: parseHostProps(k, props[id])}
		byID[id] = i
	}
	// The learning host is the first collecting one: put it in the batch
	// with its own LUN instances.
	if id := c.firstCollecting(res); id != "" && len(k.diskNAAs) > 0 {
		i, ok := byID[id]
		if !ok {
			i = len(b) - 1
			delete(byID, b[i])
			b = append(append([]string(nil), b[:i]...), id)
			rows[i] = hostRow{Resource: Resource{ID: id}, props: parseHostProps(k, props[id])}
			byID[id] = i
		}
		for _, n := range k.diskNAAs[:min(16, len(k.diskNAAs))] {
			rows[i].luns = append(rows[i].luns, kuparashit.NormNAA(n))
		}
	}
	idx := make([]int, len(rows))
	for i := range idx {
		idx[i] = i
	}
	var a Answer
	k.depthOn = true // the probe checks the hourly queue depth key too (hostqdepth.go)
	err := rec.Step(fmt.Sprintf("host stats, %d hosts", len(b)), func() (int, error) {
		var err error
		a, err = c.queryStatsWith(ctx, b, k.statKeysFor(rows, idx), now.Add(-2*c.src.Interval.Duration), now)
		return len(a.Samples), err
	})
	if err != nil {
		rec.R.Check(probe.Warn, "aria HBA metrics", "host stats query failed: "+sources.Explain(err))
		return
	}
	hs, nh, nd := k.hostSamples(rows, byID, a.Samples, c.src.Name)
	hbas := map[string]bool{}
	for _, s := range a.Samples {
		if g, inst, _ := splitKey(s.Key); strings.EqualFold(g, k.hba[hbaFirst].group) {
			hbas[s.ResourceID+"/"+inst] = true
		}
	}
	if nh > 0 {
		rec.R.Check(probe.Info, "aria HBA metrics", fmt.Sprintf("%d samples for %d HBAs of %d hosts (latency read/write, IOPS, queue)", nh, len(hbas), len(b)))
	} else {
		rec.R.Check(probe.Warn, "aria HBA metrics", fmt.Sprintf("no per-HBA numbers (%s) for %d hosts: Aria does not collect storageAdapter instance metrics here (policy)", k.hba[hbaFirst].of("<vmhba>"), len(b)))
	}
	switch {
	case nd > 0:
		rec.R.Check(probe.Info, "aria per-LUN DAVG/KAVG", fmt.Sprintf("%d samples for %d LUNs of one host (%s): device, kernel, queue and total latency", nd, len(k.diskNAAs[:min(16, len(k.diskNAAs))]), k.disk[diskFirst].of("<naa>")))
	case !k.diskListed:
		rec.R.Check(probe.Info, "aria per-LUN DAVG/KAVG", "not collected: the host lists no disk:<naa> stats (Aria policies keep per-device instanced metrics off by default). Without them the slow-VM diagnosis cannot tell DAVG from KAVG")
	default:
		rec.R.Check(probe.Warn, "aria per-LUN DAVG/KAVG", "the host lists disk:<naa> stats but the query returned none for its LUNs")
	}
	probeDepth(rec, k, hs)
}

const (
	hbaFirst  = "sanset_esx_hba_read_latency_ms"
	diskFirst = "sanset_esx_lun_device_latency_ms"
)

func (c *Client) firstCollecting(res []Resource) string {
	for _, r := range res {
		if r.Collecting() {
			return r.ID
		}
	}
	return ""
}

// hostKeysLine names the learned keys, for the probe.
func hostKeysLine(k hostKeys) string {
	if !k.learned {
		return "none listed"
	}
	return fmt.Sprintf("paths %q, active %q, policy %q, %d adapters", k.paths, k.active, k.policy, len(k.adapters))
}
