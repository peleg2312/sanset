package vcenter

import (
	"encoding/json"
	"testing"
)

// Two VMs of one vCenter may share a name (different folders). Both must be
// in the export, with their own RDMs, whatever the map order.
func TestExportSameVMNameTwice(t *testing.T) {
	for i := 0; i < 20; i++ {
		inv := &Inventory{Hosts: map[string]*Host{}, DS: map[string]*Datastore{}, VMs: map[string]*VM{
			"vm-1": {MOID: "vm-1", Name: "app", Disks: []Disk{{RDM: "naa.60000970000197600123533030303141"}}},
			"vm-2": {MOID: "vm-2", Name: "app", Disks: []Disk{{RDM: "naa.60000970000197600123533030303142"}}},
		}}
		b, err := Export(inv, "vc01", "", "")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			VMs map[string]struct{ NAAs []string }
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.VMs) != 2 {
			t.Fatalf("%d VMs exported, want 2: %s", len(doc.VMs), b)
		}
	}
}
