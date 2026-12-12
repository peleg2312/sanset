package kuparashit

// A VM's datastores. The vm download may name one datastore per VM (its
// home) or all of them. Not confirmed on site; the parser accepts these
// forms and the probe says which it saw (docs/kuparashit.md):
//
//	"datastore": "ds1"                      one, the home
//	"datastore": ["ds1", "ds2"]             all, home first
//	"datastores": [...] or "ds": [...]      all (a string is one)
//	"disks": [{"datastore": "ds2"}, ...]    per disk

import (
	"bytes"
	"cmp"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
)

// Datastore key forms, as the probe reports them.
const (
	DSFormString = "datastore"
	DSFormList   = "datastore[]"
	DSFormPlural = "datastores"
	DSFormDS     = "ds"
	DSFormDisks  = "disks[].datastore"
)

// UnmarshalJSON reads a VM record with any of the datastore forms above.
func (v *VM) UnmarshalJSON(b []byte) error {
	// Loose types: a hostname or url that is not a string, a disks entry
	// that is not an object, no longer fail the vCenter (looseStr).
	var in map[string]json.RawMessage
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	// Keys in any case, like encoding/json's struct fields ("HostName").
	f := make(map[string]json.RawMessage, len(in))
	for k, x := range in {
		if l := strings.ToLower(k); l == k || f[l] == nil {
			f[l] = x
		}
	}
	list := func(k string) strList {
		var l strList
		if v, ok := f[k]; ok {
			json.Unmarshal(v, &l) // never fails on valid JSON
		}
		return l
	}
	*v = VM{Hostname: looseStr(f["hostname"]), NAAs: list("naas"), URL: looseStr(f["url"])}
	var raw struct {
		Datastore      json.RawMessage
		Datastores, DS strList
		Disks          []json.RawMessage
	}
	raw.Datastore, raw.Datastores, raw.DS = f["datastore"], list("datastores"), list("ds")
	json.Unmarshal(f["disks"], &raw.Disks) // not a list: no disks
	var all []string
	add := func(form string, names []string) {
		n := 0
		for _, s := range names {
			if s != "" && !isNone(s) {
				all = append(all, s)
				n++
			}
		}
		if n > 0 {
			v.DSForms = append(v.DSForms, form)
		}
	}
	if d := bytes.TrimSpace(raw.Datastore); len(d) > 0 {
		var l strList
		if err := json.Unmarshal(d, &l); err != nil {
			return err
		}
		form := DSFormString
		if d[0] == '[' {
			form = DSFormList
		}
		add(form, l)
	}
	add(DSFormPlural, raw.Datastores)
	add(DSFormDS, raw.DS)
	var disks []string
	for _, d := range raw.Disks {
		var x map[string]json.RawMessage
		if json.Unmarshal(d, &x) == nil {
			disks = append(disks, looseStr(x["datastore"]))
		}
	}
	add(DSFormDisks, disks)
	all = dedupeKeep(all)
	v.VDisks = readVDisks(f["vdisks"])
	if len(all) > 0 {
		v.Datastore = all[0]
	}
	if len(all) > 1 {
		v.Datastores = all
	}
	return nil
}

// AllDatastores is every datastore the export names for the VM, home first.
func (v VM) AllDatastores() []string {
	if len(v.Datastores) > 0 {
		return v.Datastores
	}
	if v.Datastore != "" {
		return []string{v.Datastore}
	}
	return nil
}

// MultiDatastore says whether the export names more than one datastore for
// any VM. When it does not, a VM whose second disk sits on another datastore
// is not in the export, so VM counts per datastore are a floor.
func (e *Export) MultiDatastore() bool {
	for _, v := range e.VMs {
		if len(v.AllDatastores()) > 1 {
			return true
		}
	}
	return false
}

// DatastoreForms counts VMs per datastore key form, and VMs naming more
// than one datastore (key "more than one").
func DatastoreForms(vms map[string]VM) map[string]int {
	out := map[string]int{}
	for _, v := range vms {
		for _, f := range v.DSForms {
			out[f]++
		}
		if len(v.AllDatastores()) > 1 {
			out[MoreThanOne]++
		}
	}
	return out
}

// MoreThanOne is DatastoreForms' key for VMs with several datastores.
const MoreThanOne = "more than one"

// DatastoreFormsRaw is DatastoreForms for raw vm download items.
func DatastoreFormsRaw(items map[string]map[string]json.RawMessage) map[string]int {
	vms := map[string]VM{}
	for vc, m := range items {
		for name, b := range m {
			var v VM
			if json.Unmarshal(b, &v) == nil {
				vms[vc+"/"+name] = v
			}
		}
	}
	return DatastoreForms(vms)
}

// FormsText is "datastore 120, datastore[] 8, more than one 3", sorted.
func FormsText(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(k)
		b.WriteByte(' ')
		b.WriteString(strconv.Itoa(m[k]))
	}
	return b.String()
}

func dedupeKeep(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// UnmarshalJSON reads a datastore whose naa is one string or a list (a
// VMFS on several extents). Before, a list failed the whole vCenter.
func (d *Datastore) UnmarshalJSON(b []byte) error {
	var raw struct {
		NAA     strList         `json:"naa"`
		Extents strList         `json:"extents"`
		Cluster json.RawMessage `json:"cluster"` // a string; null when none
		Size    json.RawMessage `json:"size"`
		URL     json.RawMessage `json:"url"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*d = Datastore{Cluster: looseStr(raw.Cluster), URL: looseStr(raw.URL)}
	if size, err := ParseSize(raw.Size); err != nil {
		d.BadSize = strings.TrimSpace(string(raw.Size))
	} else {
		d.Size = num(size)
		// A plain number with no unit is bytes, but no datastore is under
		// a gigabyte: a small one is in GB (PowerCLI's CapacityGB) or MB.
		if plainNumber(raw.Size) && size > 0 && size < 1<<30 {
			if size < 1<<20 {
				d.Size, d.SizeUnit = num(sizeFloat(raw.Size)*(1<<30)), "GB"
			} else {
				d.Size, d.SizeUnit = num(size<<20), "MB"
			}
		}
	}
	d.DSFacts = readDSFacts(b, d.SizeUnit)
	all := append(append([]string{}, raw.NAA...), raw.Extents...)
	if len(all) > 0 {
		d.NAA = all[0]
	}
	if len(all) > 1 {
		d.Extents = all
	}
	return nil
}

// plainNumber says whether a size is a number with no unit (a JSON number
// or a string of one).
func plainNumber(b []byte) bool {
	t := strings.Trim(strings.TrimSpace(string(b)), `"`)
	t = strings.TrimSpace(t)
	if t == "" {
		return false
	}
	_, err := strconv.ParseFloat(strings.ReplaceAll(t, ",", ""), 64)
	return err == nil
}

func sizeFloat(b []byte) float64 {
	t := strings.TrimSpace(strings.Trim(strings.TrimSpace(string(b)), `"`))
	f, _ := strconv.ParseFloat(strings.ReplaceAll(t, ",", ""), 64)
	return f
}

// Devices is every device the datastore sits on, head first; none for NFS
// and vSAN.
func (d Datastore) Devices() []string {
	if len(d.Extents) > 0 {
		return d.Extents
	}
	if d.NAA != "" {
		return []string{d.NAA}
	}
	return nil
}

// normDevices normalises the datastore's devices. "not found", an NFS
// export ("10.1.2.3:/vol/x"), a vSAN or vVol id are no device: before,
// every such datastore became one shared fake LUN "naa.not found", which
// every VM on NFS "could not see".
func (d Datastore) normDevices() Datastore {
	var devs []string
	notSAN, bad := "", ""
	var parts []string
	for _, s := range d.Devices() {
		parts = append(parts, splitIDs(s)...)
	}
	for _, s := range parts {
		if isNone(s) {
			continue
		}
		n, ok := deviceID(s)
		if !ok {
			s = strings.TrimSpace(s)
			switch {
			case !notSANID(s):
				// Neither a device nor an NFS, vSAN or vVol id: the
				// device is unknown. Before, it read as "not on a SAN
				// device", so the datastore's real LUN looked unused.
				if bad == "" {
					bad = s
				}
			case notSAN == "":
				notSAN = s
			}
			continue
		}
		devs = append(devs, n)
	}
	devs = dedupeKeep(devs)
	d.NAA, d.Extents, d.NotSAN, d.BadDevice = "", nil, "", ""
	if len(devs) > 0 {
		d.NAA = devs[0]
	} else if bad != "" && notSAN == "" {
		d.BadDevice = bad
	} else {
		// No naa at all (empty, missing, "not found") is an NFS datastore
		// at the site (Gilad, 2026-12-08), not a datastore whose LUN is
		// unknown: before, each one was a "Datastore with no LUN" problem.
		d.NotSAN = cmp.Or(notSAN, NotSANNoNAA)
	}
	if len(devs) > 1 {
		d.Extents = devs
	}
	return d
}

// notSANID says whether s, which is no device id, names storage that has
// none: an NFS export ("10.1.2.3:/vol/x", "nfs://..."), a vSAN or vVol
// container, or a pmem datastore.
func notSANID(s string) bool {
	l := strings.ToLower(s)
	if strings.Contains(l, ":/") && !strings.HasPrefix(l, "ds:///vmfs/volumes/") || strings.HasPrefix(l, "/") && !strings.Contains(l, "/vmfs/") {
		return true
	}
	for _, k := range []string{"nfs", "vsan", "vvol", "pmem"} {
		if strings.Contains(l, k) {
			return true
		}
	}
	return false
}

// NotSANNoNAA is NotSAN for a datastore whose naa is empty, missing or
// "not found": NFS at the site.
const NotSANNoNAA = "NFS"

// deviceID normalises a SCSI/NVMe device id (naa., eui., t10.), and says
// whether s is one.
func deviceID(s string) (string, bool) {
	n := NormNAA(s)
	pre, id, ok := strings.Cut(n, ".")
	if !ok || id == "" {
		return n, false
	}
	switch pre {
	case "naa", "eui":
		return n, isHex(id)
	case "uuid": // ESXi 8 names some NVMe namespaces by their UUID (NetApp ONTAP)
		return n, isHex(id) && len(id) == 32
	case "t10":
		return n, !strings.ContainsAny(id, "/: ")
	}
	return n, false
}
