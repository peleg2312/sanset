// Package ontap reads the NetApp ONTAP inventory SANset needs (clusters,
// SVMs, volumes, LUNs) from Harvest's label metrics in VictoriaMetrics.
// SANset does not poll ONTAP itself: Harvest does, unchanged. The collector
// saves the inventory to the inventory dir; the topology build links each
// LUN to the device ESXi sees (naa.600a0980 + the hex of the LUN serial).
package ontap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// File is the saved inventory's name in the inventory dir.
const File = "ontap-harvest.json"

// Inventory is every ONTAP LUN and volume Harvest reports.
type Inventory struct {
	Collected time.Time `json:"collected"`
	Volumes   []Volume  `json:"volumes"`
	LUNs      []LUN     `json:"luns"`
	// LIFs are the FC LIFs (array target ports) with their WWPN. Empty when
	// Harvest does not run SANset's fc_lif template: the path then falls
	// back to the LUNs seen on the same HBA.
	LIFs []LIF `json:"lifs,omitempty"`
	// Igroups are the initiator groups with their protocol (Harvest's default
	// Rest igroup object, igroup_labels): which hosts speak FC and which
	// iSCSI or NVMe to the cluster. Empty when Harvest has no igroup object.
	Igroups []Igroup `json:"igroups,omitempty"`
	// LunMaps are the LUN maps with their reporting nodes (SANset's lun_map
	// template, lun_map_labels; Selective LUN Map): a host reaches the LUN only
	// through LIFs on these nodes. Empty when Harvest has no lun_map object:
	// every zoned LIF then counts.
	LunMaps []LunMap `json:"lun_maps,omitempty"`
	// Namespaces are the NVMe namespaces (NVMe/FC, NVMe/TCP) Harvest's
	// Namespace object lists (namespace_labels); ESXi shows them as eui.*.
	Namespaces []Namespace `json:"namespaces,omitempty"`
	// Stale lists clusters Harvest stopped reporting: their volumes and
	// LUNs above are the last good ones, kept up to MaxStale.
	Stale map[string]StaleCluster `json:"stale,omitempty"`
	// Read is what this read left out or could not do (not saved): the
	// collector reports it as source problems, sanset probe as plain lines.
	Read ReadNotes `json:"-"`
	// Excluded are the LUNs of clusters and SVMs left out on Settings >
	// NetApp, by NAA: the topology keeps them off the LUN lists (their ESXi
	// side still has them). Only those with a serial (an NAA) are listed.
	Excluded []ExcludedLUN `json:"excluded,omitempty"`
	// Unread are clusters Harvest sends some series for (node_labels,
	// cluster status, LUN performance) but no LUN, volume or FC LIF labels:
	// nothing of them is in the inventory, yet they exist. The topology
	// lists them as unread, never as absent.
	Unread []UnreadCluster `json:"unread,omitempty"`
}

// UnreadCluster is one cluster Harvest reports, with no inventory of it.
type UnreadCluster struct {
	Cluster string    `json:"cluster"`
	State   string    `json:"state"` // "no_inventory"
	Reason  string    `json:"reason"`
	Since   time.Time `json:"since,omitempty"` // first read that saw it so
}

// UnreadNoInventory: Harvest sends series for the cluster but no LUN, volume or FC LIF labels.
const UnreadNoInventory = "no_inventory"

// ReadNotes counts what one Harvest read left out. None of it fails the read.
type ReadNotes struct {
	NoName int // lun_labels series without a cluster or LUN name (or path)
	// QtreeName counts LUNs whose name is their qtree's: Harvest before
	// 24.02 split the LUN path "/vol/v/q/lun" with "split: path / ,,,lun",
	// which names a LUN in a qtree after the qtree (and folds the LUNs of one
	// qtree into one). Their real names are not in Harvest's labels.
	QtreeName int
	// NoSerial counts LUNs without a serial label (no NAA, not on the SAN path).
	NoSerial int
	BadSize  int      // lun_size or volume_size NaN, infinite or negative: size left out
	Gone     int      // series of LUNs, volumes or LIFs no longer reported (deleted) of clusters still reporting
	Failed   []string // reads that failed: lun_size, volume_labels, volume_size, fc_lif_labels (last good kept)
	// LIFs says where the FC LIFs (NetApp front-end ports) came from, per
	// cluster, or why there are none, for the probe: "ntap-01: 4 FC LIFs from
	// fc_lif_labels (wwpn label wwpn)" or "no FC LIF series with a WWPN ...".
	LIFs string
	// Late: clusters with label series in the 6 h window but none in the
	// last 2 h (Harvest stopped exporting them). NoPerf: clusters with LUNs
	// but no lun_total_ops in PerfWindow. PerfErr: that read failed.
	Late    []string
	NoPerf  []string
	PerfErr string
	// PerfCollector: per NoPerf cluster, the perf collector Harvest runs
	// ("ZapiPerf", "RestPerf"), when its metadata says.
	PerfCollector map[string]string

	seen6h, seen2h map[string]bool
	recFailed      bool
}

// GoneLine is the plain line for the objects left out because Harvest
// stopped reporting them (normal after a delete: not a problem), or "".
func (r ReadNotes) GoneLine() string {
	if r.Gone == 0 {
		return ""
	}
	return fmt.Sprintf("%d NetApp LUNs, volumes or FC LIFs Harvest stopped reporting in the last 2 h (deleted or changed): left out", r.Gone)
}

// Lines are the plain problem lines, empty when the read was clean.
func (r ReadNotes) Lines() []string {
	var out []string
	if r.NoName > 0 {
		out = append(out, fmt.Sprintf("%d NetApp LUN series without a cluster, LUN name or path: left out", r.NoName))
	}
	if r.BadSize > 0 {
		out = append(out, fmt.Sprintf("%d NetApp LUN or volume sizes SANset cannot read (NaN or negative): left out, last good size kept", r.BadSize))
	}
	if r.QtreeName > 0 {
		out = append(out, fmt.Sprintf("%d NetApp LUNs in a qtree named after their qtree: Harvest before 24.02 names qtree LUNs so (its lun.yaml path split); LUNs of one qtree fold into one. Upgrade Harvest or add SANset's sanset_lun_serial.yaml (docs/vendor/harvest.md)", r.QtreeName))
	}
	if r.NoSerial > 0 {
		out = append(out, fmt.Sprintf("%d NetApp LUNs without a serial in Harvest's labels: not mapped to ESXi devices (NAA). Harvest exports serial_hex on lun_labels only from 26.02 (Rest collector); on an older Harvest add SANset's sanset_lun_serial.yaml (docs/vendor/harvest.md)", r.NoSerial))
	}
	for _, f := range r.Failed {
		out = append(out, "Harvest read failed, last good kept: "+f)
	}
	out = append(out, r.healthLines()...)
	return out
}

// failed says whether the named read failed.
func (r ReadNotes) failed(name string) bool {
	for _, f := range r.Failed {
		if strings.HasPrefix(f, name+":") {
			return true
		}
	}
	return false
}

// Fill takes from prev what this read could not give: the volumes or FC
// LIFs whose read failed, and the size of each LUN and volume read without
// one (lun_size or volume_size failed, NaN, or not reported this hour).
// Objects are matched by cluster, SVM, volume (qtree) and name.
func (inv *Inventory) Fill(prev *Inventory) {
	if prev == nil {
		return
	}
	cur := map[string]bool{}
	for _, c := range inv.Clusters() {
		cur[c] = true
	}
	if inv.Read.failed("volume_labels") {
		for _, v := range prev.Volumes {
			if cur[v.Cluster] {
				inv.Volumes = append(inv.Volumes, v)
			}
		}
	}
	if inv.Read.failed("fc_lif_labels") {
		for _, l := range prev.LIFs {
			if cur[l.Cluster] {
				inv.LIFs = append(inv.LIFs, l)
			}
		}
	}
	if inv.Read.failed("igroup_labels") {
		for _, g := range prev.Igroups {
			if cur[g.Cluster] {
				inv.Igroups = append(inv.Igroups, g)
			}
		}
	}
	if inv.Read.failed("lun_map_labels") {
		for _, m := range prev.LunMaps {
			if cur[m.Cluster] {
				inv.LunMaps = append(inv.LunMaps, m)
			}
		}
	}
	if inv.Read.failed("namespace_labels") {
		for _, n := range prev.Namespaces {
			if cur[n.Cluster] {
				inv.Namespaces = append(inv.Namespaces, n)
			}
		}
	}
	lk := func(l LUN) string {
		return l.Cluster + "\x00" + l.SVM + "\x00" + l.Volume + "\x00" + l.Qtree + "\x00" + l.Name
	}
	vk := func(v Volume) string { return v.Cluster + "\x00" + v.SVM + "\x00" + v.Name }
	ls := map[string]int64{}
	for _, l := range prev.LUNs {
		ls[lk(l)] = l.SizeBytes
	}
	vs := map[string]int64{}
	for _, v := range prev.Volumes {
		vs[vk(v)] = v.SizeBytes
	}
	// A LUN's serial never changes: one read without it (the serial series
	// aged out of the 6 h window, a failed side poller) must not drop the
	// LUN from its ESXi device (NAA) until the next good hour.
	sn := map[string]LUN{}
	for _, l := range prev.LUNs {
		if len(l.SerialHex) == 24 && l.SerialKept < MaxSerialKept {
			sn[lk(l)] = l
		}
	}
	for i := range inv.LUNs {
		if inv.LUNs[i].SizeBytes == 0 {
			inv.LUNs[i].SizeBytes = ls[lk(inv.LUNs[i])]
		}
		if len(inv.LUNs[i].SerialHex) != 24 {
			if o, ok := sn[lk(inv.LUNs[i])]; ok {
				inv.LUNs[i].SerialHex = o.SerialHex
				inv.LUNs[i].SerialKept = o.SerialKept + 1
				inv.Read.NoSerial = max(inv.Read.NoSerial-1, 0)
			}
		}
	}
	for i := range inv.Volumes {
		if inv.Volumes[i].SizeBytes == 0 {
			inv.Volumes[i].SizeBytes = vs[vk(inv.Volumes[i])]
		}
	}
	sortInventory(inv)
}

// LIF is one ONTAP FC LIF (Harvest fc_lif_labels, from ONTAP REST
// GET /api/network/fc/interfaces: name, wwpn, svm.name,
// location.home_node.name, location.home_port.name, state).
type LIF struct {
	Cluster  string `json:"cluster"`
	SVM      string `json:"svm"`
	Name     string `json:"name"`
	WWPN     string `json:"wwpn"` // lower case, colon form
	HomeNode string `json:"home_node,omitempty"`
	HomePort string `json:"home_port,omitempty"`
	State    string `json:"state,omitempty"` // up, down
	// Node and Port: where the LIF is now (REST location.node, ZAPI
	// current-node), which differs from home after a failover or a
	// migration. Empty when the template names the home only.
	Node string `json:"node,omitempty"`
	Port string `json:"port,omitempty"`
}

// CurrentNode is the node the LIF serves from now: its current node when
// Harvest says it, else its home node.
func (l LIF) CurrentNode() string {
	if l.Node != "" {
		return l.Node
	}
	return l.HomeNode
}

// Igroup is one ONTAP initiator group (Harvest igroup_labels, from ONTAP REST
// GET /api/protocols/san/igroups: name, svm.name, protocol, initiators; the
// Igroup plugin joins the initiator names with commas into the "initiator"
// label). Protocol is "fcp", "iscsi" or "mixed" (ONTAP) or "nvme" (a guess:
// NVMe subsystems are not igroups in ONTAP; kept for a template that says so).
// Initiators are WWPNs (colon form) or IQNs, lower case.
type Igroup struct {
	Cluster    string   `json:"cluster"`
	SVM        string   `json:"svm"`
	Name       string   `json:"name"`
	Protocol   string   `json:"protocol"`
	Initiators []string `json:"initiators,omitempty"`
}

// LunMap is one ONTAP LUN map (ONTAP REST GET /api/protocols/san/lun-maps:
// svm.name, lun.name (the path), igroup.name, reporting_nodes.name), from
// SANset's lun_map template (lun_map_labels, docs/vendor/harvest.md).
// Nodes are the reporting nodes: ONTAP answers for the LUN only on LIFs of
// these nodes (Selective LUN Map, by default the owner and its HA partner).
type LunMap struct {
	Cluster string   `json:"cluster"`
	SVM     string   `json:"svm"`
	Volume  string   `json:"volume"`
	LUN     string   `json:"lun"`
	Igroup  string   `json:"igroup,omitempty"`
	Nodes   []string `json:"nodes"`
}

// lunMapsFrom reads lun_map_labels. The reporting nodes come as one label,
// comma separated (Harvest joins an array) or as a JSON array ("[\"n1\",\"n2\"]");
// a map without a cluster, a LUN or any node is left out. Pure, for tests.
func lunMapsFrom(ss []metrics.Series) []LunMap {
	var out []LunMap
	seen := map[string]bool{}
	for _, s := range ss {
		l := lunPathLabels(s.Labels)
		m := LunMap{Cluster: l["cluster"], SVM: l["svm"], Volume: l["volume"], LUN: l["lun"], Igroup: firstLabel(l, "igroup", "initiator_group")}
		raw := firstLabel(l, "reporting_nodes", "reporting_node", "nodes")
		for _, n := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '[' || r == ']' || r == '"' }) {
			if !slices.Contains(m.Nodes, n) {
				m.Nodes = append(m.Nodes, n)
			}
		}
		if m.Cluster == "" || m.LUN == "" || len(m.Nodes) == 0 {
			continue
		}
		sort.Strings(m.Nodes)
		k := m.Cluster + "\x00" + m.SVM + "\x00" + m.Volume + "\x00" + m.LUN + "\x00" + m.Igroup
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Cluster+"\x00"+a.SVM+"\x00"+a.Volume+"\x00"+a.LUN+"\x00"+a.Igroup < b.Cluster+"\x00"+b.SVM+"\x00"+b.Volume+"\x00"+b.LUN+"\x00"+b.Igroup
	})
	return out
}

// igroupsFrom reads igroup_labels. A group without a cluster or a name is
// left out; the same group twice keeps one. Pure, for tests.
func igroupsFrom(ss []metrics.Series) []Igroup {
	var out []Igroup
	seen := map[string]bool{}
	for _, s := range ss {
		l := s.Labels
		g := Igroup{Cluster: l["cluster"], SVM: firstLabel(l, "svm", "vserver", "svm_name"), Name: firstLabel(l, "igroup", "name"),
			Protocol: strings.ToLower(firstLabel(l, "protocol"))}
		if g.Cluster == "" || g.Name == "" {
			continue
		}
		k := g.Cluster + "\x00" + g.SVM + "\x00" + g.Name
		if seen[k] {
			continue
		}
		seen[k] = true
		for _, in := range strings.FieldsFunc(firstLabel(l, "initiator", "initiators"), func(r rune) bool { return r == ',' || r == ' ' }) {
			if w := NormWWPN(in); w != "" {
				g.Initiators = append(g.Initiators, w)
			} else if in = strings.ToLower(strings.TrimSpace(in)); in != "" {
				g.Initiators = append(g.Initiators, in)
			}
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Cluster+"\x00"+a.SVM+"\x00"+a.Name < b.Cluster+"\x00"+b.SVM+"\x00"+b.Name
	})
	return out
}

// NormWWPN writes a WWPN as eight lower-case colon-separated bytes, or "" if
// it is not 16 hex digits ("20:01:00:A0:98:5A:00:40", "2001 00a0985a0040").
func NormWWPN(w string) string {
	w = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(w)), "0x")
	h := strings.Map(func(r rune) rune {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
			return r
		case r >= 'A' && r <= 'F':
			return r + 'a' - 'A'
		case r == ':' || r == '-' || r == ' ' || r == '.':
			return -1
		}
		return 'x'
	}, w)
	if len(h) != 16 || strings.ContainsRune(h, 'x') {
		return ""
	}
	var b strings.Builder
	for i := 0; i < 16; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}

// StaleCluster says when a kept cluster's data was read and since when it is missing.
type StaleCluster struct {
	Collected    time.Time `json:"collected"`
	MissingSince time.Time `json:"missing_since"`
}

// MaxStale is how long a cluster Harvest no longer reports is kept.
const MaxStale = 7 * 24 * time.Hour

// Merge keeps, from prev, every cluster that cur does not report (a Harvest
// poller down, one cluster unreachable), marked stale, so one missing
// cluster never drops its LUNs from the topology. A cluster missing longer
// than MaxStale is dropped. cur is changed and returned.
func Merge(prev, cur *Inventory, now time.Time) *Inventory {
	defer cur.settleUnread(prev) // after the stale clusters are in
	if prev == nil {
		return cur
	}
	have := map[string]bool{}
	for _, c := range cur.Clusters() {
		have[c] = true
	}
	keep := map[string]bool{}
	for _, c := range prev.Clusters() {
		if have[c] {
			continue
		}
		st, ok := prev.Stale[c]
		if !ok {
			st = StaleCluster{Collected: prev.Collected, MissingSince: now.UTC()}
		}
		if now.Sub(st.MissingSince) > MaxStale {
			continue
		}
		if cur.Stale == nil {
			cur.Stale = map[string]StaleCluster{}
		}
		cur.Stale[c] = st
		keep[c] = true
	}
	// A cluster Harvest still reports (its volumes or FC LIFs) but with no
	// LUN, where the last read had some: the Rest Lun object is off or
	// failing for it (a changed role, a template error) while the others
	// work. Its LUNs would drop from the topology and every VM disk on them
	// lose its array side after 6 h, so they are kept like a missing
	// cluster's (up to MaxStale), per kind.
	curLUN, curVol := map[string]bool{}, map[string]bool{}
	for _, l := range cur.LUNs {
		curLUN[l.Cluster] = true
	}
	for _, v := range cur.Volumes {
		curVol[v.Cluster] = true
	}
	keepLUN, keepVol := map[string]bool{}, map[string]bool{}
	hold := func(c string) bool {
		st, ok := prev.Stale[c]
		if !ok {
			st = StaleCluster{Collected: prev.Collected, MissingSince: now.UTC()}
		}
		if now.Sub(st.MissingSince) > MaxStale {
			return false
		}
		if cur.Stale == nil {
			cur.Stale = map[string]StaleCluster{}
		}
		cur.Stale[c] = st
		return true
	}
	for _, l := range prev.LUNs {
		if have[l.Cluster] && !curLUN[l.Cluster] && !keepLUN[l.Cluster] && hold(l.Cluster) {
			keepLUN[l.Cluster] = true
		}
	}
	for _, v := range prev.Volumes {
		if have[v.Cluster] && !curVol[v.Cluster] && !keepVol[v.Cluster] && hold(v.Cluster) {
			keepVol[v.Cluster] = true
		}
	}
	if len(keep) == 0 && len(keepLUN) == 0 && len(keepVol) == 0 {
		return cur
	}
	for _, v := range prev.Volumes {
		if keep[v.Cluster] || keepVol[v.Cluster] {
			cur.Volumes = append(cur.Volumes, v)
		}
	}
	for _, l := range prev.LUNs {
		if keep[l.Cluster] || keepLUN[l.Cluster] {
			cur.LUNs = append(cur.LUNs, l)
		}
	}
	for _, l := range prev.LIFs {
		if keep[l.Cluster] {
			cur.LIFs = append(cur.LIFs, l)
		}
	}
	for _, g := range prev.Igroups {
		if keep[g.Cluster] {
			cur.Igroups = append(cur.Igroups, g)
		}
	}
	for _, m := range prev.LunMaps {
		if keep[m.Cluster] {
			cur.LunMaps = append(cur.LunMaps, m)
		}
	}
	for _, n := range prev.Namespaces {
		if keep[n.Cluster] {
			cur.Namespaces = append(cur.Namespaces, n)
		}
	}
	sortInventory(cur)
	return cur
}

// Volume is one FlexVol (Harvest volume_labels).
type Volume struct {
	Cluster   string `json:"cluster"`
	SVM       string `json:"svm"`
	Name      string `json:"name"`
	Aggr      string `json:"aggr,omitempty"`
	Node      string `json:"node,omitempty"`
	Type      string `json:"type,omitempty"` // rw, dp
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// LUN is one ONTAP LUN (Harvest lun_labels).
type LUN struct {
	Cluster   string `json:"cluster"`
	SVM       string `json:"svm"`
	Volume    string `json:"volume"`
	Qtree     string `json:"qtree,omitempty"` // two LUNs in one volume may share a name in different qtrees
	Name      string `json:"name"`
	Node      string `json:"node,omitempty"`
	SerialHex string `json:"serial_hex"` // lower case
	// SerialKept counts hourly reads that reused the last serial (Fill); a
	// LUN deleted and re-created under one name must not keep the old NAA
	// for ever when the serial never comes back.
	SerialKept int   `json:"serial_kept,omitempty"`
	SizeBytes  int64 `json:"size_bytes,omitempty"`
}

// MaxSerialKept is how many hourly reads (a day) may reuse a LUN's last serial.
const MaxSerialKept = 24

// NAAPrefix starts every ONTAP LUN's device id; the hex of the serial follows.
const NAAPrefix = "naa.600a0980"

// serialHex is the LUN serial as 24 lower-case hex digits: Harvest's
// serial_hex label, else the hex of the 12-character serial label (the
// templates and ONTAP releases that give only "serial", e.g. "wtP9x?PWlb5E").
func serialHex(hx string, serials ...string) string {
	hx = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(hx)), "0x")
	if len(hx) == 24 && isHex(hx) {
		return hx
	}
	for _, serial := range serials {
		if t := strings.TrimSpace(serial); len(t) == 12 || len(t) == 24 {
			serial = t
		}
		if len(serial) == 12 {
			return hex.EncodeToString([]byte(serial))
		}
		// Some templates already give the 24 hex digits under a serial name.
		if t := strings.ToLower(serial); len(t) == 24 && isHex(t) {
			return t
		}
	}
	return ""
}

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// lunPathLabels gives a LUN series the cluster, svm, volume, qtree and lun
// labels SANset keys LUNs by, whatever the Harvest template called them:
//   - svm from vserver (old or hand-written ZAPI templates);
//   - lun holding the full path ("/vol/v1/q1/lun1": a Rest template mapping
//     ONTAP's name, which is the path, to lun) is split like path;
//   - lun, volume and qtree from path (/vol/<volume>/[<qtree>/]<lun>) when a
//     template exports only the path (older Rest lun.yaml, or one trimmed of
//     its LabelAgent split).
//
// It is applied to lun_labels and lun_size alike, so both sides key the same
// LUN the same way. l is not changed.
func lunPathLabels(l map[string]string) map[string]string {
	p := l["path"]
	full := strings.Contains(l["lun"], "/")
	if full {
		p = l["lun"]
	}
	needSVM := l["svm"] == "" && l["vserver"] != ""
	if !needSVM && !full && (p == "" || l["lun"] != "" && l["volume"] != "") {
		return l
	}
	m := make(map[string]string, len(l)+3)
	for k, v := range l {
		m[k] = v
	}
	if needSVM {
		m["svm"] = l["vserver"]
	}
	if full {
		m["lun"] = ""
	}
	f := strings.Split(strings.Trim(p, "/"), "/")
	if len(f) < 3 || f[0] != "vol" {
		if full { // not a /vol/ path: keep the last part as the name
			m["lun"] = f[len(f)-1]
		}
		return m
	}
	if m["volume"] == "" || full {
		m["volume"] = f[1]
	}
	if m["lun"] == "" {
		m["lun"] = f[len(f)-1]
	}
	if m["qtree"] == "" && len(f) == 4 {
		m["qtree"] = f[2]
	}
	return m
}

// LUNLabels is lunPathLabels for other packages: the cluster, svm, volume,
// qtree and lun labels of a Harvest lun_* series, whatever the template
// called them. Group lun_* reads by (cluster, svm, vserver, volume, qtree,
// lun, path) and key them by LUNLabels.
func LUNLabels(l map[string]string) map[string]string { return lunPathLabels(l) }

// NAA is the device id ESXi shows for the LUN, or "" without a serial.
func (l LUN) NAA() string {
	if len(l.SerialHex) != 24 {
		return ""
	}
	return NAAPrefix + strings.ToLower(l.SerialHex)
}

// settleUnread drops unread clusters that now have an inventory (read or
// kept stale), and keeps the first-seen time of those still unread.
func (inv *Inventory) settleUnread(prev *Inventory) {
	if len(inv.Unread) == 0 {
		return
	}
	have := map[string]bool{}
	for _, c := range inv.Clusters() {
		have[c] = true
	}
	var since map[string]time.Time
	if prev != nil {
		since = map[string]time.Time{}
		for _, u := range prev.Unread {
			since[u.Cluster] = u.Since
		}
	}
	out := inv.Unread[:0]
	for _, u := range inv.Unread {
		if have[u.Cluster] {
			continue
		}
		if t := since[u.Cluster]; !t.IsZero() {
			u.Since = t
		}
		out = append(out, u)
	}
	inv.Unread = out
	if len(inv.Unread) == 0 {
		inv.Unread = nil
	}
}

// Clusters lists the cluster names, sorted.
func (inv *Inventory) Clusters() []string {
	seen := map[string]bool{}
	for _, v := range inv.Volumes {
		seen[v.Cluster] = true
	}
	for _, l := range inv.LUNs {
		seen[l.Cluster] = true
	}
	for _, l := range inv.LIFs {
		seen[l.Cluster] = true
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		if c != "" {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

// Hash identifies the content, not the collection time.
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Save merges inv with the saved file (Merge: clusters missing from inv are
// kept, marked stale) and writes dir/File atomically when the result differs.
func (inv *Inventory) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	old, err := Load(dir)
	if err != nil {
		old = nil // a broken file is replaced
	}
	Merge(old, inv, inv.Collected)
	for c := range inv.Stale {
		sources.Problem("ontap", c, "cluster_missing_kept", "Harvest reports nothing for cluster "+c+"; last good LUNs kept")
	}
	if old != nil && old.Hash() == inv.Hash() {
		return nil
	}
	return sources.SaveJSON(dir, File, inv)
}

// Load reads the saved inventory; nil, nil when there is none.
func Load(dir string) (*Inventory, error) {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var inv Inventory
	if err := json.Unmarshal(b, &inv); err != nil {
		return nil, fmt.Errorf("%s: %w", File, err)
	}
	inv.DropExcluded() // a file saved before a cluster or SVM was excluded
	return &inv, nil
}

// ExcludedLUN is one LUN of an excluded cluster or SVM.
type ExcludedLUN struct {
	Cluster string `json:"cluster"`
	SVM     string `json:"svm"`
	NAA     string `json:"naa"`
}

// ExcludedLUNs reads the LUNs of the excluded clusters and SVMs (one
// lun_labels read, only when something is excluded), for Inventory.Excluded.
func ExcludedLUNs(ctx context.Context, q Querier, now time.Time) ([]ExcludedLUN, error) {
	if !metrics.NetAppExcludeSet() {
		return nil, nil
	}
	ll, err := q.QueryRange(metrics.WithAllNetApp(ctx), qLUNLabels, now, now, time.Minute)
	if err != nil {
		return nil, err
	}
	var out []ExcludedLUN
	for _, l := range fromSeries(ll, nil, nil, nil, now).LUNs {
		if n := l.NAA(); n != "" && metrics.NetAppExcluded(l.Cluster, l.SVM) {
			out = append(out, ExcludedLUN{Cluster: l.Cluster, SVM: l.SVM, NAA: n})
		}
	}
	return out, nil
}

// DropExcluded removes the excluded NetApp clusters and SVMs (Settings >
// NetApp, metrics.NetAppExcluded): the Harvest reads already leave them out,
// and this keeps Merge from keeping an excluded cluster as "stale".
func (inv *Inventory) DropExcluded() {
	if inv == nil {
		return
	}
	ex := metrics.NetAppExcluded
	keep := inv.Excluded[:0]
	seen := map[string]bool{}
	for _, e := range inv.Excluded {
		if ex(e.Cluster, e.SVM) && !seen[e.NAA] {
			seen[e.NAA] = true
			keep = append(keep, e)
		}
	}
	for _, l := range inv.LUNs {
		if n := l.NAA(); n != "" && ex(l.Cluster, l.SVM) && !seen[n] {
			seen[n] = true
			keep = append(keep, ExcludedLUN{Cluster: l.Cluster, SVM: l.SVM, NAA: n})
		}
	}
	inv.Excluded = keep
	if len(inv.Excluded) == 0 {
		inv.Excluded = nil
	}
	inv.Volumes = slices.DeleteFunc(inv.Volumes, func(v Volume) bool { return ex(v.Cluster, v.SVM) })
	inv.LUNs = slices.DeleteFunc(inv.LUNs, func(l LUN) bool { return ex(l.Cluster, l.SVM) })
	inv.LIFs = slices.DeleteFunc(inv.LIFs, func(l LIF) bool { return ex(l.Cluster, l.SVM) })
	inv.Namespaces = slices.DeleteFunc(inv.Namespaces, func(n Namespace) bool { return ex(n.Cluster, n.SVM) })
	for c := range inv.Stale {
		if ex(c, "") {
			delete(inv.Stale, c)
		}
	}
}

// Querier is the read side of VictoriaMetrics (metrics.VMClient).
type Querier interface {
	QueryRange(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]metrics.Series, error)
}

// The reads: labels and sizes of LUNs and volumes, and the FC LIFs (SANset's
// own Harvest Rest template, docs/sources.md), last value in 6 h
// (Harvest's Rest collector runs hourly; 6 h rides over a Harvest restart or
// a few missed polls without losing the cluster).
const (
	// Every label kept (no "max by"): a site's own FC LIF template may name
	// the WWPN port_address or port_name and the SVM vserver; and under
	// another object name than SANset's fc_lif.
	// qClusterSeen: every cluster Harvest's cluster and node objects name (tiny).
	qClusterSeen = `count by (cluster) (last_over_time(node_labels[6h]) or last_over_time(cluster_new_status[6h]))`
	qLIFLabels   = `last_over_time({__name__=~"fc_lif_labels|fcp_lif_labels|fc_interface_labels|fc_interfaces_labels|fcp_interface_labels"}[6h])`
	// qFcpLIF: Harvest's default RestPerf FcpLif object (on in every
	// Harvest): one series per FC LIF with svm, lif, node and port, no WWPN.
	// Read only when no FC LIF with a WWPN was found, to say why.
	qFcpLIF = `count by (cluster, svm, lif, node, port) (last_over_time({__name__=~"fcp_lif_total_ops|fcp_lif_read_ops|fcp_lif_avg_latency"}[6h]))`
	// lun_serial_labels too: Harvest's own lun templates carry no LUN serial
	// before Harvest 26.02 (Rest lun.yaml moved to the private CLI with
	// serial_hex then; ZAPI never had one), so a site on an older Harvest adds
	// SANset's sanset_lun_serial.yaml (object lun_serial, serial_number label;
	// not sanset_: that prefix routes a read to SANset's own database,
	// docs/vendor/harvest.md). Its series fill the serial of the same LUN.
	qLUNLabels = `max by (cluster, svm, vserver, volume, qtree, lun, node, node_name, location_node, owner_node, path, serial_hex, serial, serial_number, serial_number_hex) (last_over_time({__name__=~"lun_labels|lun_serial_labels"}[6h]))`
	// path and qtree too: a template without the lun label (path only) would
	// otherwise fold every LUN of a volume into one size.
	qLUNSize = `max by (cluster, svm, vserver, volume, qtree, lun, path) (last_over_time(lun_size[6h]))`
	// igroup_labels: Harvest's default Rest Igroup object (conf/rest/9.12.0/igroup.yaml:
	// instance keys igroup and svm, labels protocol, os_type, initiator).
	qIgroupLabels = `max by (cluster, svm, vserver, igroup, name, protocol, initiator) (last_over_time(igroup_labels[6h]))`
	// lun_map_labels: SANset's lun_map template (Rest, api/protocols/san/lun-maps).
	qLunMapLabels = `max by (cluster, svm, vserver, lun, path, volume, igroup, reporting_nodes) (last_over_time(lun_map_labels[6h]))`
	// namespace_labels: Harvest's default Rest/Zapi Namespace object (namespace.go).
	qVolLabels = `max by (cluster, svm, vserver, volume, aggr, node, node_name, owner_node, type) (last_over_time(volume_labels[6h]))`
	qVolSize   = `max by (cluster, svm, vserver, volume) (last_over_time(volume_size[6h]))`
)

// recentWindow is the second, short read of each label metric. A LUN that
// was deleted and re-created with the same name (new serial), a volume that
// moved node or aggregate, or a LIF whose state changed has two series in the
// 6 h window; the one still reported in the last 2 h is the current one.
// (A portable query: Harvest may write to Prometheus, which has no
// tlast_over_time.)
const recentWindow = "[2h]"

func recent(q string) string { return strings.Replace(q, "[6h]", recentWindow, 1) }

// preferRecent orders all so the series also in recent come first (stable):
// the readers keep the first series of each object. It also drops, for each
// cluster that recent still reports, the series recent no longer has: a LUN,
// volume or LIF deleted (or a label that changed) in the last 6 h would
// otherwise stay in the inventory up to 6 h. A cluster missing from recent
// (Harvest down, a missed poll) keeps all its series. gone counts the drops.
func preferRecent(all, rec []metrics.Series) (out []metrics.Series, gone int) {
	if len(rec) == 0 {
		return all, 0
	}
	id := func(l map[string]string) string {
		ks := make([]string, 0, len(l))
		for k, v := range l {
			ks = append(ks, k+"="+v)
		}
		sort.Strings(ks)
		return strings.Join(ks, "\x00")
	}
	now := make(map[string]bool, len(rec))
	live := map[string]bool{}
	for _, s := range rec {
		now[id(s.Labels)] = true
		live[s.Labels["cluster"]] = true
	}
	out = make([]metrics.Series, 0, len(all))
	for _, s := range all {
		if live[s.Labels["cluster"]] && !now[id(s.Labels)] {
			gone++
			continue
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return now[id(out[i].Labels)] && !now[id(out[j].Labels)] })
	return out, gone
}

// FromHarvest reads the inventory at now. An empty answer is not an error:
// the site may have no ONTAP, or Harvest may not be wired yet. Only a failed
// lun_labels read fails it; the other reads failing are noted in inv.Read
// (Fill then keeps their last good values).
func FromHarvest(ctx context.Context, q Querier, now time.Time) (*Inventory, error) {
	var notes ReadNotes
	read := func(name, expr string) ([]metrics.Series, error) {
		s, err := q.QueryRange(ctx, expr, now, now, time.Minute)
		if err != nil {
			return nil, fmt.Errorf("harvest %s: %w", name, err)
		}
		return s, nil
	}
	// Label reads: the 6 h answer, with the series still reported in the
	// last 2 h first (preferRecent). The short read failing is not fatal.
	readLabels := func(name, expr string) ([]metrics.Series, error) {
		all, err := read(name, expr)
		if err != nil || len(all) == 0 {
			return all, err
		}
		rec, err := read(name, recent(expr))
		if name != "fc_lif_labels" {
			notes.labelClusters(all, rec, err == nil)
		}
		if err != nil {
			return all, nil
		}
		out, gone := preferRecent(all, rec)
		notes.Gone += gone
		return out, nil
	}
	// optional: a failed read is noted, not fatal.
	optional := func(name string, ss []metrics.Series, err error) []metrics.Series {
		if err != nil {
			notes.Failed = append(notes.Failed, name+": "+err.Error())
		}
		return ss
	}
	ll, err := readLabels("lun_labels", qLUNLabels)
	if err != nil {
		return nil, err
	}
	ls, err := read("lun_size", qLUNSize)
	ls = optional("lun_size", ls, err)
	vl, err := readLabels("volume_labels", qVolLabels)
	vl = optional("volume_labels", vl, err)
	vs, err := read("volume_size", qVolSize)
	vs = optional("volume_size", vs, err)
	inv := fromSeries(ll, ls, vl, vs, now)
	// LIFs are optional: a site without the fc_lif template answers empty.
	fl, err := readLabels("fc_lif_labels", qLIFLabels)
	fl = optional("fc_lif_labels", fl, err)
	inv.LIFs = lifsFrom(fl)
	// A LIF template that names only the home node: Harvest's default RestPerf
	// FcpLif object (node, port = where the LIF is now) gives the current one.
	if needCurrentNode(inv.LIFs) {
		fp, err := read("fcp_lif", qFcpLIF)
		inv.LIFs, _ = withCurrentNodes(inv.LIFs, optional("fcp_lif", fp, err))
	}
	// Igroups are optional too: without them the transport of a NetApp LUN
	// is told from the ports its host is zoned to.
	ig, err := read("igroup_labels", qIgroupLabels)
	inv.Igroups = igroupsFrom(optional("igroup_labels", ig, err))
	// LUN maps (reporting nodes) are optional: without them every zoned LIF counts.
	lm, err := read("lun_map_labels", qLunMapLabels)
	inv.LunMaps = lunMapsFrom(optional("lun_map_labels", lm, err))
	// NVMe namespaces are optional too (a site with no NVMe has none).
	nl, err := read("namespace_labels", qNamespaceLabels)
	if nl = optional("namespace_labels", nl, err); len(nl) > 0 {
		ns, err := read("namespace_size", qNamespaceSize)
		inv.Namespaces = namespacesFrom(nl, optional("namespace_size", ns, err))
	}
	if len(inv.LIFs) == 0 {
		notes.LIFs = lifNote(fl, func() ([]metrics.Series, error) { return read("fcp_lif", qFcpLIF) })
	} else {
		notes.LIFs = lifCountNote(inv.LIFs)
	}
	crossFill(ctx, q, inv, now)
	inv.Read.Gone += notes.Gone
	inv.Read.Failed = notes.Failed
	inv.Read.LIFs = notes.LIFs
	inv.Read.seen6h, inv.Read.seen2h, inv.Read.recFailed = notes.seen6h, notes.seen2h, notes.recFailed
	var perfSeries []metrics.Series
	if len(inv.LUNs) > 0 { // which clusters Harvest still measures (one small read)
		perf, err := read("lun_total_ops", qPerfByCluster)
		perfSeries = perf
		inv.Read.finishHealth(inv, perf, err)
		if len(inv.Read.NoPerf) > 0 { // name the collector in the note (one small read)
			md, merr := read("metadata_collector", qPerfCollectors)
			inv.Read.PerfCollector = map[string]string{}
			for _, c := range inv.Read.NoPerf {
				if merr == nil {
					inv.Read.PerfCollector[c] = perfCollectorsFor(c, md)
				}
			}
		}
	} else {
		inv.Read.finishHealth(inv, nil, nil)
	}
	// Clusters Harvest sends something for but no labels: unread, not absent.
	var perfSeen []metrics.Series
	if len(inv.LUNs) > 0 {
		perfSeen = perfSeries
	}
	seen, err := read("node_labels", qClusterSeen)
	optional("node_labels", seen, err)
	inv.Unread = unreadClusters(inv, append(seen, perfSeen...), now)
	return inv, nil
}

// unreadClusters lists the clusters in seen (any series with a cluster
// label) that the inventory has no LUN, volume or FC LIF of. Pure, for tests.
func unreadClusters(inv *Inventory, seen []metrics.Series, now time.Time) []UnreadCluster {
	have := map[string]bool{}
	for _, c := range inv.Clusters() {
		have[c] = true
	}
	var out []UnreadCluster
	done := map[string]bool{}
	for _, s := range seen {
		c := s.Labels["cluster"]
		if c == "" || have[c] || done[c] || metrics.NetAppExcluded(c, "") {
			continue
		}
		done[c] = true
		out = append(out, UnreadCluster{Cluster: c, State: UnreadNoInventory, Since: now.UTC(),
			Reason: "Harvest sends series for NetApp cluster " + c + " but no LUN, volume or FC LIF labels: its Rest collector is off or failing for it, or its objects are not exported"})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Cluster < out[j].Cluster })
	return out
}

// lifsFrom builds the FC LIFs from fc_lif_labels. A LIF without a valid WWPN
// is left out; a WWPN seen twice keeps its first LIF. Pure, for tests.
func lifsFrom(ss []metrics.Series) []LIF {
	var out []LIF
	seen := map[string]bool{}
	for _, s := range ss {
		l := s.Labels
		w, _ := lifWWPN(l)
		if w == "" || l["cluster"] == "" || seen[w] {
			continue
		}
		seen[w] = true
		// Current node and port: labels that say "current" (SANset's template:
		// node and port; ZAPI current-node) or REST location.node. A template
		// that names only "node" or "port" is read as the home (older SANset
		// template: node was the home), so the current stays empty then.
		home := firstLabel(l, "home_node", "location_home_node")
		homePort := firstLabel(l, "home_port", "location_home_port")
		cur := firstLabel(l, "current_node", "location_node")
		curPort := firstLabel(l, "current_port", "location_port")
		if home != "" { // a bare node / port label next to a home one is the current
			if cur == "" {
				cur = strings.TrimSpace(l["node"])
			}
			if curPort == "" {
				curPort = strings.TrimSpace(l["port"])
			}
		} else {
			home, homePort = firstLabel(l, "node", "current_node"), firstLabel(l, "port", "current_port")
		}
		out = append(out, LIF{Cluster: l["cluster"], SVM: firstLabel(l, "svm", "vserver", "svm_name"), Name: firstLabel(l, "lif", "name", "interface", "lif_name"), WWPN: w,
			HomeNode: home, HomePort: homePort, Node: cur, Port: curPort,
			State: strings.ToLower(firstLabel(l, "state", "status"))})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Cluster+"\x00"+a.SVM+"\x00"+a.Name+"\x00"+a.WWPN < b.Cluster+"\x00"+b.SVM+"\x00"+b.Name+"\x00"+b.WWPN
	})
	return out
}

// needCurrentNode: some LIF has no current node label.
func needCurrentNode(lifs []LIF) bool {
	for _, l := range lifs {
		if l.Node == "" {
			return true
		}
	}
	return false
}

// withCurrentNodes sets Node and Port of the LIFs that have none from the
// fcp_lif perf series (cluster, svm, lif; node and port are where the LIF
// serves now). It returns how many it set. Pure, for tests.
func withCurrentNodes(lifs []LIF, ss []metrics.Series) ([]LIF, int) {
	type k struct{ c, s, l string }
	cur := map[k][2]string{}
	for _, s := range ss {
		l := s.Labels
		if l["node"] != "" && l["lif"] != "" {
			cur[k{l["cluster"], firstLabel(l, "svm", "vserver"), l["lif"]}] = [2]string{l["node"], l["port"]}
		}
	}
	n := 0
	for i := range lifs {
		if lifs[i].Node != "" {
			continue
		}
		if c, ok := cur[k{lifs[i].Cluster, lifs[i].SVM, lifs[i].Name}]; ok {
			lifs[i].Node, lifs[i].Port = c[0], c[1]
			n++
		}
	}
	return lifs, n
}

func last(s metrics.Series) (float64, bool) {
	if n := len(s.Points); n > 0 {
		return s.Points[n-1][1], true
	}
	return 0, false
}

// sizeOf is a size sample as bytes; ok false for NaN, infinite, negative or
// past int64 (a sample SANset cannot read: the size is left out).
func sizeOf(v float64) (int64, bool) {
	if math.IsNaN(v) || v < 0 || v >= math.MaxInt64 {
		return 0, false
	}
	return int64(v), true
}

// withSVM fills svm from vserver (old or hand-written ZAPI templates).
func withSVM(l map[string]string) map[string]string {
	if l["svm"] != "" || l["vserver"] == "" {
		return l
	}
	m := make(map[string]string, len(l)+1)
	for k, v := range l {
		m[k] = v
	}
	m["svm"] = l["vserver"]
	return m
}

// fromSeries builds the inventory from the four answers. Pure, for tests.
// LUNs are keyed by cluster, SVM, volume, qtree and name (names repeat
// across clusters, SVMs, volumes and qtrees). A LUN size is matched with the
// qtree, else without it when that is unambiguous (one side may know the
// qtree only from the path).
func fromSeries(lunLabels, lunSize, volLabels, volSize []metrics.Series, now time.Time) *Inventory {
	inv := &Inventory{Collected: now.UTC()}
	vkey := func(l map[string]string) string { return l["cluster"] + "\x00" + l["svm"] + "\x00" + l["volume"] }
	lkey := func(l map[string]string, qtree bool) string {
		k := vkey(l) + "\x00" + l["lun"]
		if qtree {
			k += "\x00" + l["qtree"]
		}
		return k
	}
	lunSizes, lunNoQ, volSizes := map[string]int64{}, map[string]int64{}, map[string]int64{}
	ambiguous := map[string]bool{}
	for _, s := range lunSize {
		v, ok := last(s)
		if !ok {
			continue
		}
		b, ok := sizeOf(v)
		l := lunPathLabels(s.Labels)
		if !ok {
			inv.Read.BadSize++
			continue
		}
		if l["lun"] == "" {
			continue
		}
		full, noQ := lkey(l, true), lkey(l, false)
		lunSizes[full] = b
		if old, ok := lunNoQ[noQ]; ok && old != b {
			ambiguous[noQ] = true
		}
		lunNoQ[noQ] = b
	}
	for _, s := range volSize {
		v, ok := last(s)
		if !ok {
			continue
		}
		b, ok := sizeOf(v)
		if !ok {
			inv.Read.BadSize++
			continue
		}
		volSizes[vkey(withSVM(s.Labels))] = b
	}
	seen := map[string]bool{}
	for _, s := range volLabels {
		l := withSVM(s.Labels)
		k := vkey(l)
		if l["cluster"] == "" || l["volume"] == "" || seen[k] {
			continue
		}
		seen[k] = true
		inv.Volumes = append(inv.Volumes, Volume{Cluster: l["cluster"], SVM: l["svm"], Name: l["volume"], Aggr: l["aggr"], Node: nodeLabel(l),
			Type: l["type"], SizeBytes: volSizes[k]})
	}
	seen = map[string]bool{}
	seenNoQ := map[string]bool{} // labelled LUNs without their qtree: a size series may lack the qtree label
	at := map[string]int{}       // LUN key -> index in inv.LUNs
	for _, s := range lunLabels {
		l := lunPathLabels(s.Labels)
		k := lkey(l, true)
		if l["cluster"] == "" || l["lun"] == "" {
			inv.Read.NoName++
			continue
		}
		sh := serialHex(l["serial_hex"], l["serial"], l["serial_number"], l["serial_number_hex"])
		if i, ok := at[k]; ok {
			// The same LUN again (lun_serial_labels next to lun_labels, or a
			// series with other labels): it may bring the serial.
			if inv.LUNs[i].SerialHex == "" && sh != "" {
				inv.LUNs[i].SerialHex = sh
			}
			continue
		}
		seen[k] = true
		at[k] = len(inv.LUNs)
		seenNoQ[lkey(l, false)] = true
		size, ok := lunSizes[k]
		if noQ := lkey(l, false); !ok && !ambiguous[noQ] {
			size = lunNoQ[noQ]
		}
		inv.LUNs = append(inv.LUNs, LUN{Cluster: l["cluster"], SVM: l["svm"], Volume: l["volume"], Qtree: l["qtree"], Name: l["lun"], Node: nodeLabel(l),
			SerialHex: sh, SizeBytes: size})
	}
	// LUNs Harvest sizes but has no lun_labels for (a template without
	// labels, or labels not yet exported): listed without a serial, so the
	// LUN list still shows them (topology.KindNoNAA).
	for _, s := range lunSize {
		l := lunPathLabels(s.Labels)
		k := lkey(l, true)
		if l["cluster"] == "" || l["lun"] == "" || seen[k] || (l["qtree"] == "" && seenNoQ[lkey(l, false)]) {
			continue
		}
		seen[k] = true
		size, ok := lunSizes[k]
		if noQ := lkey(l, false); !ok && !ambiguous[noQ] {
			size = lunNoQ[noQ]
		}
		inv.LUNs = append(inv.LUNs, LUN{Cluster: l["cluster"], SVM: l["svm"], Volume: l["volume"], Qtree: l["qtree"], Name: l["lun"], Node: nodeLabel(l), SizeBytes: size})
	}
	// A LUN with no node label lives on its volume's node (volume_labels).
	vnode := map[string]string{}
	for _, v := range inv.Volumes {
		if v.Node != "" {
			vnode[v.Cluster+"\x00"+v.SVM+"\x00"+v.Name] = v.Node
		}
	}
	for i := range inv.LUNs {
		if l := &inv.LUNs[i]; l.Node == "" {
			l.Node = vnode[l.Cluster+"\x00"+l.SVM+"\x00"+l.Volume]
		}
	}
	for _, l := range inv.LUNs {
		if l.SerialHex == "" {
			inv.Read.NoSerial++
		}
		if l.Qtree != "" && l.Name == l.Qtree {
			inv.Read.QtreeName++
		}
	}
	sortInventory(inv)
	return inv
}

func sortInventory(inv *Inventory) {
	sort.Slice(inv.Volumes, func(i, j int) bool {
		a, b := inv.Volumes[i], inv.Volumes[j]
		return a.Cluster+"\x00"+a.SVM+"\x00"+a.Name < b.Cluster+"\x00"+b.SVM+"\x00"+b.Name
	})
	sort.Slice(inv.LUNs, func(i, j int) bool {
		a, b := inv.LUNs[i], inv.LUNs[j]
		return a.Cluster+"\x00"+a.SVM+"\x00"+a.Volume+"\x00"+a.Name+"\x00"+a.Qtree < b.Cluster+"\x00"+b.SVM+"\x00"+b.Volume+"\x00"+b.Name+"\x00"+b.Qtree
	})
}

// lifWWPNLabels are the labels an FC LIF's WWPN may be under, best first
// (ONTAP REST names it wwpn; port_address is the FC address in some
// releases' CLI, port_name the WWPN in fcp's CLI).
var lifWWPNLabels = []string{"wwpn", "port_address", "port_name", "wwn", "lif_wwpn", "address"}

// lifWWPN is the series' WWPN and the label it came from ("" when none).
// After the known names, any label whose name holds "wwpn" or "wwn" (not
// the node name, wwnn) and whose value is a WWPN.
func lifWWPN(l map[string]string) (string, string) {
	for _, k := range lifWWPNLabels {
		if w := NormWWPN(l[k]); w != "" {
			return w, k
		}
	}
	ks := make([]string, 0, len(l))
	for k := range l {
		lk := strings.ToLower(k)
		if (strings.Contains(lk, "wwpn") || strings.Contains(lk, "wwn")) && !strings.Contains(lk, "wwnn") && !strings.Contains(lk, "node") {
			ks = append(ks, k)
		}
	}
	sort.Strings(ks)
	for _, k := range ks {
		if w := NormWWPN(l[k]); w != "" {
			return w, k
		}
	}
	return "", ""
}

// nodeLabel is the node a LUN or volume lives on. Harvest's Rest and ZAPI
// lun.yaml and volume.yaml both export "node" (conf/rest/9.12.0/lun.yaml:
// ^node => node; zapi cdot lun.yaml: ^node); the others are spellings a
// hand-made template may use (guesses).
func nodeLabel(l map[string]string) string {
	return firstLabel(l, "node", "node_name", "location_node", "owner_node")
}

func firstLabel(l map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(l[k]); v != "" {
			return v
		}
	}
	return ""
}

// lifCountNote: "ntap-01 4, ntap-02 4 FC LIFs with a WWPN".
func lifCountNote(lifs []LIF) string {
	n := map[string]int{}
	for _, l := range lifs {
		n[l.Cluster]++
	}
	cs := make([]string, 0, len(n))
	for c := range n {
		cs = append(cs, c)
	}
	sort.Strings(cs)
	parts := make([]string, len(cs))
	for i, c := range cs {
		parts[i] = fmt.Sprintf("%s %d", c, n[c])
	}
	return "FC LIFs with a WWPN per cluster: " + strings.Join(parts, ", ")
}

// lifNote says why no FC LIF has a WWPN: no LIF label series at all (the
// site's Harvest runs no FC LIF template), or series whose labels hold no
// WWPN (the labels seen are listed). fcp reads Harvest's default FcpLif perf
// series, which name the LIFs but carry no WWPN. Pure but for fcp.
func lifNote(labels []metrics.Series, fcp func() ([]metrics.Series, error)) string {
	var why string
	if len(labels) == 0 {
		why = "0 FC LIFs with a WWPN: Harvest has no fc_lif_labels (SANset's sanset_fc_lif.yaml template is not in this Harvest)"
	} else {
		ks := map[string]bool{}
		for k := range labels[0].Labels {
			ks[k] = true
		}
		names := make([]string, 0, len(ks))
		for k := range ks {
			names = append(names, k)
		}
		sort.Strings(names)
		why = fmt.Sprintf("0 FC LIFs with a WWPN: %d %s series but no WWPN in their labels (labels seen: %s)", len(labels), labels[0].Labels["__name__"], strings.Join(names, ","))
	}
	ss, err := fcp()
	if err != nil {
		return why + "; fcp_lif perf read failed: " + err.Error()
	}
	if len(ss) == 0 {
		return why + "; no fcp_lif perf series either (Harvest's FcpLif RestPerf object is off)"
	}
	n := map[string]int{}
	var sample string
	for _, s := range ss {
		l := s.Labels
		n[l["cluster"]]++
		if sample == "" {
			sample = l["cluster"] + " " + l["svm"] + "/" + l["lif"] + " on " + l["node"] + " " + l["port"]
		}
	}
	cs := make([]string, 0, len(n))
	for c := range n {
		cs = append(cs, fmt.Sprintf("%s %d", c, n[c]))
	}
	sort.Strings(cs)
	return why + fmt.Sprintf("; Harvest's fcp_lif perf names %d FC LIFs (%s; e.g. %s) but no WWPN: add sanset_fc_lif.yaml to this Harvest (docs/sources.md) to put them on the SAN path",
		len(ss), strings.Join(cs, ", "), sample)
}
