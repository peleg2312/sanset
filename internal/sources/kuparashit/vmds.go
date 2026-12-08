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
	"encoding/json"
	"sort"
	"strconv"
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
	var raw struct {
		Hostname   string          `json:"hostname"`
		Datastore  json.RawMessage `json:"datastore"`
		Datastores strList         `json:"datastores"`
		DS         strList         `json:"ds"`
		Disks      []struct {
			Datastore string `json:"datastore"`
		} `json:"disks"`
		NAAs strList `json:"naas"`
		URL  string  `json:"url"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*v = VM{Hostname: raw.Hostname, NAAs: raw.NAAs, URL: raw.URL}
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
		disks = append(disks, d.Datastore)
	}
	add(DSFormDisks, disks)
	all = dedupeKeep(all)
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
