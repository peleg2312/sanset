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

// Datastore names are unique per datacenter, not per vCenter: two
// datacenters may each have "ds01". Both must be exported, each VM pointing
// at its own, whatever the map order.
func TestExportSameDatastoreNameTwice(t *testing.T) {
	for i := 0; i < 20; i++ {
		inv := &Inventory{Hosts: map[string]*Host{}, VMs: map[string]*VM{
			"vm-1": {MOID: "vm-1", Name: "a", Disks: []Disk{{Datastore: "datastore-1"}}},
			"vm-2": {MOID: "vm-2", Name: "b", Disks: []Disk{{Datastore: "datastore-2"}}},
		}, DS: map[string]*Datastore{
			"datastore-1": {MOID: "datastore-1", Name: "ds01", Extents: []string{"naa.60000970000197600123533030303141"}},
			"datastore-2": {MOID: "datastore-2", Name: "ds01", Extents: []string{"naa.60000970000197600123533030303142"}},
		}}
		b, err := Export(inv, "vc01", "", "")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			DS  map[string]struct{ NAA string }
			VMs map[string]struct{ Datastores []string }
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.DS) != 2 {
			t.Fatalf("%d datastores exported, want 2: %s", len(doc.DS), b)
		}
		a, bb := doc.VMs["a"].Datastores[0], doc.VMs["b"].Datastores[0]
		if a == bb || doc.DS[a].NAA == doc.DS[bb].NAA {
			t.Fatalf("both VMs on one datastore: %s", b)
		}
	}
}
