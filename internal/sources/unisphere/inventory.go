package unisphere

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sources"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Volume is one PowerMax device: the WWN hosts see (the NAA), its size and
// the storage groups it is in.
type Volume struct {
	ID        string   `json:"id"`             // device id, e.g. 00ABC
	Name      string   `json:"name,omitempty"` // identifier (volume name)
	NAA       string   `json:"naa"`            // naa.<effective wwn>
	SizeBytes int64    `json:"size_bytes"`
	SGs       []string `json:"sgs,omitempty"`
	// AllocBytes is the space the device holds in its SRP (allocated_percent
	// of its size): what deleting it gives back. Nil when not reported.
	AllocBytes *int64 `json:"alloc_bytes,omitempty"`
	// Borrowed: the device answers with another device's identity (its
	// effective WWN is not its own WWN): the R2 of an SRDF/Metro pair or the
	// target of a non-disruptive migration. Hosts see one NAA for both.
	Borrowed bool `json:"borrowed,omitempty"`
	// NAAFrom is the attribute the NAA came from (effective_wwn, wwn, another
	// *wwn* attribute) or "derived" (array serial + device id, no WWN given).
	NAAFrom string `json:"naa_from,omitempty"`
	// NGUID is the NVMe namespace id the device answers NVMe hosts with
	// (32 hex digits; ESXi lists it as eui.<NGUID>), when the answer has an
	// attribute with "nguid" in its name (docs/nvme-paths.md: assumed, asked on 10.5+).
	NGUID string `json:"nguid,omitempty"`
}

// ArrayInventory is the devices and front-end ports of one array.
type ArrayInventory struct {
	Array   string   `json:"array"`
	Volumes []Volume `json:"volumes"`
	Ports   []Port   `json:"ports,omitempty"`
	// Masking is the array's masking views, port groups and initiator
	// groups; nil when not read (impact then judges lanes by zoning alone).
	Masking *Masking `json:"masking,omitempty"`
	// Ucode is the array's PowerMaxOS code ("ucode" of
	// /sloprovisioning/symmetrix/{id}, e.g. 10.1.0.2), for the version
	// history and the Rollouts page. Empty when unread.
	Ucode string `json:"ucode,omitempty"`
	// RDF: the SRDF mode of each storage group and RDF group, from the hourly
	// replication read (no call of its own), for the "mixed SRDF modes" check.
	RDF []SGRDFMode `json:"rdf,omitempty"`
	// Metro: each storage group's SRDF/Metro pairs with their state and the
	// RDF group's witness protection, from the same replication read (metro.go).
	Metro []MetroPair `json:"metro,omitempty"`
}

// SGRDFMode is one storage group's SRDF mode on one RDF group.
type SGRDFMode struct {
	SG    string `json:"sg"`
	Group int    `json:"rdf_group"`
	Mode  string `json:"mode"`
}

// rdfModes lists the SRDF modes of a replication read, sorted.
func rdfModes(r Replication) []SGRDFMode {
	var out []SGRDFMode
	for _, s := range r.SRDF {
		if s.SG != "" && s.Mode != "" {
			out = append(out, SGRDFMode{SG: s.SG, Group: s.Group, Mode: s.Mode})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SG != out[j].SG {
			return out[i].SG < out[j].SG
		}
		return out[i].Group < out[j].Group
	})
	return out
}

// Port is one front-end port: its id as the FEPort performance category
// names it ("FA-1D:4") and the WWPN it logs in to the fabric with. It maps a
// zoned target WWPN to the FEPort and FEDirector metrics.
type Port struct {
	ID   string `json:"id"`
	WWPN string `json:"wwpn"`
}

// Director is the director part of a port id: "FA-1D:4" -> "FA-1D".
func (p Port) Director() string {
	d, _, _ := strings.Cut(p.ID, ":")
	return d
}

// Inventory is every array of one Unisphere server; saved hourly as JSON.
type Inventory struct {
	Source    string           `json:"source"`
	Version   string           `json:"version"`
	Collected time.Time        `json:"collected"`
	Arrays    []ArrayInventory `json:"arrays"`
	// Unread are the arrays the server lists whose devices are not in
	// Arrays: their volume read failed with no earlier good copy, the
	// account has no role on them, or they are not read yet. The topology
	// shows them as "unread" (never as absent).
	Unread []UnreadArray `json:"unread,omitempty"`
}

// Unread states of an array the server lists.
const (
	UnreadFailed        = "failed"         // the volume read failed; Reason says how
	UnreadNotRegistered = "not_registered" // 401/403/404: no role on it, or not registered for this account
	UnreadPending       = "pending"        // listed, not reached yet in this pass
)

// UnreadArray is one array the server lists with no devices read.
type UnreadArray struct {
	Array  string    `json:"array"`
	State  string    `json:"state"`
	Reason string    `json:"reason,omitempty"` // plain words, no secrets
	Since  time.Time `json:"since,omitempty"`  // first failed read in the current run of failures
}

// Hash is stable for the same content.
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Save writes dir/powermax-<source>.json atomically.
func (inv *Inventory) Save(dir string) error {
	return sources.SaveJSON(dir, "powermax-"+inv.Source+".json", inv)
}

// LoadDir reads every saved PowerMax inventory in dir.
func LoadDir(dir string) ([]*Inventory, error) {
	// One unreadable file is left out and reported, not the whole build.
	return sources.LoadJSONFiles[Inventory](dir, "powermax-", config.TypeUnisphere, nil)
}

// volumeFields are the enhanced-API attributes SANset reads. The attribute
// names are not published per release; if Unisphere rejects the select
// (400), Volumes reads the volume metadata and asks again with the wanted
// fields it lists (plus any *wwn* attribute), else without a select.
//
// allocated_percent is NOT a volume attribute of the enhanced API in 10.1,
// 10.2 or 10.3 (PyU4V 10.1.0.2..10.3.0.0 utils/constants.py
// VOLUMES_METADATA); asking for it made every array's volume read a 400
// plus two more calls each hour, and left AllocBytes empty. The space a
// device holds is effective_used_capacity_gb (Double, 10.1+), as
// gopowermax v2.15.0 GetVolumesCapacityBulk reads it.
var volumeFields = []string{"id", "identifier", "wwn", "effective_wwn", "cap_gb", "effective_used_capacity_gb", "storage_groups.id"}

// Volumes reads every device of an array with its WWN, size and storage groups.
// A device whose answer carries no WWN gets the NAA PowerMax gives a device
// of its own (naa.60000970 + array serial + "53" + hex of the device id), so
// devices still map to ESXi datastores and RDMs (NAAFrom "derived").
func (c *Client) Volumes(ctx context.Context, array string) ([]Volume, error) {
	key := c.src.Name + "|" + array + "|volumes-enhanced-missing"
	if c.learn.has(key) {
		return c.volumesClassic(ctx, array)
	}
	vs, err := c.volumesEnhanced(ctx, array)
	if err == nil {
		return vs, nil
	}
	missing := isMissingPath(err)
	if _, bad := isBadRequest(err); !missing && !bad {
		return nil, err
	}
	// Not on this version (303, 404, 405, 501, a page): the classic list, for
	// an hour. A 400 even without any select is tried classic once, not learned.
	if missing {
		c.learn.set(key, nil)
		sources.Problem(config.TypeUnisphere, c.src.Name, "volumes_enhanced_missing",
			"array "+array+": this Unisphere has no enhanced volume list ("+err.Error()+"); devices are read through the classic API, asked again in an hour")
	}
	cv, cerr := c.volumesClassic(ctx, array)
	if cerr != nil {
		return nil, fmt.Errorf("enhanced list: %v; classic list: %w", err, cerr)
	}
	return cv, nil
}

func (c *Client) volumesEnhanced(ctx context.Context, array string) ([]Volume, error) {
	base := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/volumes"
	var raw json.RawMessage
	// A select this server refused once is not asked again: the one that
	// worked is remembered (no 400 + metadata + retry per array per hour).
	first := strings.Join(volumeFields, ",")
	if c.is105() { // NVMe/TCP arrays: the namespace id, if the release has it (a refusal drops it, remembered)
		first += ",nguid"
	}
	if p := c.volSel.Load(); p != nil {
		first = *p
	}
	q := base
	if first != "" {
		q = base + "?" + url.Values{"select": {first}}.Encode()
	}
	err := c.getList(ctx, q, &raw)
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest && first != "" {
		// The refusal names a field: ask again without just that one (and
		// remember, for this server). The metadata path below is for a
		// refusal that names none.
		if named := namedFields(se.Body, diffFields(strings.Split(first, ","), []string{"id"})); len(named) > 0 {
			sel := strings.Join(diffFields(strings.Split(first, ","), named), ",")
			raw = nil
			if err2 := c.getList(ctx, base+"?"+url.Values{"select": {sel}}.Encode(), &raw); err2 == nil {
				c.volSel.Store(&sel)
				err = nil
			} else {
				err = err2
			}
		}
	}
	if errors.As(err, &se) && se.Code == http.StatusBadRequest && first != "" {
		sel := c.volumeSelect(ctx)
		slog.Warn("unisphere volumes: select refused, asking with the fields the metadata lists", "source", c.src.Name, "array", array, "select", sel, "err", err)
		if sel != "" && sel != first {
			raw = nil
			err = c.getList(ctx, base+"?"+url.Values{"select": {sel}}.Encode(), &raw)
			if err == nil {
				c.volSel.Store(&sel)
			}
		}
		if sel == "" || sel == first || errors.As(err, &se) && se.Code == http.StatusBadRequest {
			raw = nil
			err = c.getList(ctx, base, &raw)
			if err == nil {
				none := ""
				c.volSel.Store(&none)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	vs, bad, err := parseVolumesBad(raw, array)
	if err == nil {
		info := VolumeFieldInfo(raw, vs)
		c.volInfo.Store(&info)
		msg := bad.String()
		c.volBad.Store(&msg)
		if msg != "" {
			sources.Problem(config.TypeUnisphere, c.src.Name, "volume_values_unreadable", "array "+array+": "+msg)
		}
		if n := countFrom(vs, "derived"); n > 0 {
			slog.Warn("unisphere volumes: no WWN in the answer, NAA derived from array serial and device id", "source", c.src.Name, "array", array, "derived", n, "of", len(vs), "fields", info)
		}
	}
	return vs, err
}

// volumeSelect asks the enhanced API which volume attributes exist
// (GET /systems/volumes/metadata) and returns the wanted ones it lists plus
// every attribute with "wwn" in its name. "" when the metadata is unreadable.
func (c *Client) volumeSelect(ctx context.Context) string {
	var raw json.RawMessage
	if err := c.http.GetJSON(ctx, "/univmax/rest/v1/systems/volumes/metadata", &raw); err != nil {
		slog.Warn("unisphere volumes metadata", "source", c.src.Name, "err", err)
		return ""
	}
	return volumeSelectFrom(raw)
}

// volumeSelectFrom picks the select list from a metadata answer. The answer's
// shape is not documented: every string under a "name" or "attribute" key
// (at any depth), or every string of a plain list, is taken as an attribute.
func volumeSelectFrom(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	have := map[string]bool{}
	var walk func(any, string)
	walk = func(x any, key string) {
		switch t := x.(type) {
		case map[string]any:
			for k, y := range t {
				walk(y, k)
			}
		case []any:
			for _, y := range t {
				walk(y, key)
			}
		case string:
			if k := strings.ToLower(key); k == "" || k == "name" || k == "attribute" || k == "attribute_name" || k == "attributes" {
				have[t] = true
			}
		}
	}
	walk(v, "")
	var sel []string
	for _, f := range volumeFields {
		top, _, _ := strings.Cut(f, ".")
		if have[f] || have[top] {
			sel = append(sel, f)
		}
	}
	extra := []string{}
	for k := range have {
		if l := strings.ToLower(k); (strings.Contains(l, "wwn") || strings.Contains(l, "nguid")) && !slices.Contains(sel, k) {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	sel = append(sel, extra...)
	if !slices.Contains(sel, "id") {
		return ""
	}
	return strings.Join(sel, ",")
}

// VolumeFieldInfo says, for the probe and the logs, which attributes the
// first device carried and where the NAAs came from, e.g.
// "keys: cap_gb,effective_wwn,id,wwn; naa from: effective_wwn 900, wwn 12".
func VolumeFieldInfo(raw json.RawMessage, vs []Volume) string {
	items, _ := volumeItems(raw)
	var ks []string
	if len(items) > 0 {
		for k := range items[0] {
			ks = append(ks, k)
		}
		sort.Strings(ks)
	}
	from := map[string]int{}
	for _, v := range vs {
		f := v.NAAFrom
		if f == "" {
			f = "none"
		}
		from[f]++
	}
	var fs []string
	for f, n := range from {
		fs = append(fs, fmt.Sprintf("%s %d", f, n))
	}
	sort.Strings(fs)
	return "keys: " + strings.Join(ks, ",") + "; naa from: " + strings.Join(fs, ", ")
}

// VolumeInfo is VolumeFieldInfo of the last Volumes answer ("" before one).
func (c *Client) VolumeInfo() string {
	if p := c.volInfo.Load(); p != nil {
		return *p
	}
	return ""
}

func countFrom(vs []Volume, from string) int {
	n := 0
	for _, v := range vs {
		if v.NAAFrom == from {
			n++
		}
	}
	return n
}

// volumeItems finds the device list: a bare JSON array or the one array
// field of an object (the key differs per release).
func volumeItems(raw json.RawMessage) ([]map[string]any, error) {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err == nil {
		return items, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("unexpected volume list shape: %w", err)
	}
	for _, v := range obj {
		if json.Unmarshal(v, &items) == nil && items != nil {
			return items, nil
		}
	}
	return nil, fmt.Errorf("no volume list in response (keys: %s)", keys(obj))
}

// wwnOf returns the WWN a device answers with and the attribute it came
// from: effective_wwn, else wwn, else any other attribute whose name holds
// "wwn" (effectiveWwn, volume_wwn ... in other releases) and whose value is
// 32 hex digits. own is the device's own WWN ("" when not given).
func wwnOf(it map[string]any) (wwn, from, own string) {
	own = strOf(it["wwn"])
	if w := strOf(it["effective_wwn"]); w != "" {
		return w, "effective_wwn", own
	}
	if own != "" {
		return own, "wwn", own
	}
	var ks []string
	for k := range it {
		if strings.Contains(strings.ToLower(k), "wwn") {
			ks = append(ks, k)
		}
	}
	sort.Slice(ks, func(i, j int) bool { // effective first
		ei, ej := strings.Contains(strings.ToLower(ks[i]), "eff"), strings.Contains(strings.ToLower(ks[j]), "eff")
		if ei != ej {
			return ei
		}
		return ks[i] < ks[j]
	})
	for _, k := range ks {
		w := strOf(it[k])
		if n := strings.TrimPrefix(kuparashit.NormNAA(w), "naa."); len(n) == 32 && isHexStr(n) {
			if !strings.Contains(strings.ToLower(k), "eff") {
				own = w
			}
			return w, k, own
		}
	}
	return "", "", own
}

func isHexStr(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return s != ""
}

// DeriveNAA is the NAA PowerMax gives a device of its own: 60000970, the
// 12-digit array serial, then "53" and the hex of the 5-character device id
// (naa.60000970000197900049533030303530 is device 00050 of 000197900049).
// "" when the array or device id does not fit. An SRDF/Metro R2 or a
// migration target answers with another device's WWN, which this cannot know.
func DeriveNAA(array, dev string) string {
	array = strings.TrimSpace(array)
	dev = strings.ToUpper(strings.TrimSpace(dev))
	if len(array) > 12 || array == "" || len(dev) == 0 || len(dev) > 5 {
		return ""
	}
	for _, c := range array {
		if c < '0' || c > '9' {
			return ""
		}
	}
	for _, c := range dev {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'F') {
			return ""
		}
	}
	array = strings.Repeat("0", 12-len(array)) + array
	dev = strings.Repeat("0", 5-len(dev)) + dev
	return "naa.60000970" + array + "53" + hex.EncodeToString([]byte(dev))
}

func parseVolumes(raw json.RawMessage, array string) ([]Volume, error) {
	vs, _, err := parseVolumesBad(raw, array)
	return vs, err
}

// volBad counts devices whose size (cap_gb/cap_mb) or allocated_percent
// was given but could not be read ("N/A", "-"): the device is kept, the
// value left out. Example is the first such value.
type volBad struct {
	Size, Alloc int
	Example     string
}

func (b volBad) String() string {
	var parts []string
	if b.Size > 0 {
		parts = append(parts, fmt.Sprintf("%d volumes with a size SANset cannot read", b.Size))
	}
	if b.Alloc > 0 {
		parts = append(parts, fmt.Sprintf("%d volumes with a used capacity SANset cannot read", b.Alloc))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ", ") + " (" + b.Example + "): left out, the devices are kept"
}

func parseVolumesBad(raw json.RawMessage, array string) ([]Volume, volBad, error) {
	var bad volBad
	items, err := volumeItems(raw)
	if err != nil {
		return nil, bad, err
	}
	out := make([]Volume, 0, len(items))
	for _, it := range items {
		v := Volume{ID: strOf(it["id"]), Name: strOf(it["identifier"])}
		if v.ID == "" {
			v.ID = strOf(it["volumeId"])
		}
		wwn, from, own := wwnOf(it)
		if wwn != "" {
			v.NAA, v.NAAFrom = kuparashit.NormNAA(wwn), from
		} else if d := DeriveNAA(array, v.ID); d != "" {
			v.NAA, v.NAAFrom = d, "derived"
		}
		v.Borrowed = own != "" && kuparashit.NormNAA(own) != v.NAA
		v.NGUID = nguidOf(it)
		// Sizes may come as numbers or text ("1,024.00", "12 GB"); a size
		// SANset cannot read leaves the device in, without a size.
		if b, ok := sizeOf(it["cap_gb"], 1<<30); ok {
			v.SizeBytes = b
		} else if b, ok := sizeOf(it["cap_mb"], 1<<20); ok {
			v.SizeBytes = b
		} else if unread(it["cap_gb"]) || unread(it["cap_mb"]) {
			bad.Size++
			if bad.Example == "" {
				bad.Example = fmt.Sprintf("%s cap_gb %v", v.ID, pick(it, "cap_gb", "cap_mb"))
			}
		}
		if pct, ok := numOf(it["allocated_percent"]); ok && v.SizeBytes > 0 {
			b := int64(float64(v.SizeBytes) * min(max(pct, 0), 100) / 100)
			v.AllocBytes = &b
		} else if b, ok := sizeOf(it["effective_used_capacity_gb"], 1<<30); ok {
			if v.SizeBytes > 0 {
				b = min(max(b, 0), v.SizeBytes)
			}
			v.AllocBytes = &b
		} else if unread(it["effective_used_capacity_gb"]) {
			bad.Alloc++
			if bad.Example == "" {
				bad.Example = fmt.Sprintf("%s effective_used_capacity_gb %v", v.ID, it["effective_used_capacity_gb"])
			}
		} else if !ok && unread(it["allocated_percent"]) {
			bad.Alloc++
			if bad.Example == "" {
				bad.Example = fmt.Sprintf("%s allocated_percent %v", v.ID, it["allocated_percent"])
			}
		}
		v.SGs = sgNames(it["storage_groups"])
		if v.SGs == nil {
			v.SGs = sgNames(it["storage_group_ids"])
		}
		if v.ID != "" {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, bad, nil
}

// portFields are the attributes asked for; as with volumes, a refused select
// falls back to every attribute and the fields are picked by name.
var portFields = []string{"id", "identifier", "wwn", "port_wwn"}

// Ports reads an array's ports with their WWPNs. Ports without a WWPN
// (iSCSI, NVMe/TCP, back-end) are left out.
func (c *Client) Ports(ctx context.Context, array string) ([]Port, error) {
	base := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/ports"
	var raw json.RawMessage
	err := c.getList(ctx, base+"?"+url.Values{"select": {strings.Join(portFields, ",")}}.Encode(), &raw)
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest {
		err = c.getList(ctx, base, &raw)
	}
	if err != nil {
		return nil, err
	}
	return parsePorts(raw)
}

func parsePorts(raw json.RawMessage) ([]Port, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("unexpected port list shape: %w", err)
	}
	ps, _ := parsePortsStat(raw)
	return ps, nil
}

func isWWPN(s string) bool { return len(s) == 23 && strings.Count(s, ":") == 7 }

// sgNames reads ["SG1"], [{"id":"SG1"}] or [{"storage_group_id":"SG1"}].
func sgNames(v any) []string {
	list := asList(v)
	var out []string
	for _, x := range list {
		switch t := x.(type) {
		case string:
			if t != "" {
				out = append(out, t)
			}
		case map[string]any:
			for _, k := range []string{"id", "storage_group_id", "name"} {
				if s := strOf(t[k]); s != "" {
					out = append(out, s)
					break
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// nguidOf is the NVMe NGUID a device answers with: the first attribute whose
// name holds "nguid" (nguid, volume_nguid, nvme_nguid ...) and whose value
// is 32 hex digits (any case, with or without "eui." and separators). ""
// when none: the release does not have it, or the device is not NVMe.
func nguidOf(it map[string]any) string {
	keys := make([]string, 0, 2)
	for k := range it {
		if strings.Contains(strings.ToLower(k), "nguid") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		h := strings.ToLower(strOf(it[k]))
		h = strings.TrimPrefix(h, "eui.")
		h = strings.NewReplacer(":", "", "-", "", " ", "").Replace(strings.TrimPrefix(h, "0x"))
		if len(h) == 32 && strings.Trim(h, "0123456789abcdef") == "" && strings.Trim(h, "0") != "" {
			return h
		}
	}
	return ""
}

// asList is v as a list: a list stays, one value (a string or an object, as
// a server that unwraps one-element lists sends it) becomes a list of one,
// null and absent are empty.
func asList(v any) []any {
	switch t := v.(type) {
	case nil:
		return nil
	case []any:
		return t
	}
	return []any{v}
}
