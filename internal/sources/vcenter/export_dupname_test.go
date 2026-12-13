package vcenter

import (
	"encoding/json"
	"testing"
	"time"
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

// A renamed duplicate ("app (vm-2)") must carry that name in its metrics and
// be found by it; the plain name stays the first VM's.
func TestDuplicateNamesInMetricsAndFind(t *testing.T) {
	inv := &Inventory{Hosts: map[string]*Host{}, DS: map[string]*Datastore{
		"datastore-1": {MOID: "datastore-1", Name: "ds", Capacity: 10},
		"datastore-2": {MOID: "datastore-2", Name: "ds", Capacity: 10},
	}, VMs: map[string]*VM{
		"vm-1": {MOID: "vm-1", Name: "app", devicesSeen: true, Disks: []Disk{{SnapDepth: 1}}},
		"vm-2": {MOID: "vm-2", Name: "app", devicesSeen: true, Disks: []Disk{{SnapDepth: 2}}},
	}}
	got := map[string]string{}
	for _, s := range vmConfSamples(inv, "vc01", "i", time.Now()) {
		var vm, moid, ds string
		for _, l := range s.Labels {
			switch l.Name {
			case "vm":
				vm = l.Value
			case "moid":
				moid = l.Value
			case "datastore":
				ds = l.Value
			}
		}
		if s.Name == "sanset_vm_snapshot_depth" {
			got[moid] = vm
		} else if s.Name == "sanset_datastore_capacity_bytes" {
			got[moid] = ds
		}
	}
	want := map[string]string{"vm-1": "app", "vm-2": "app (vm-2)", "datastore-1": "ds", "datastore-2": "ds (datastore-2)"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s labelled %q, want %q", k, got[k], v)
		}
	}
	col := &Collector{inv: inv}
	if v := col.FindVM("app (vm-2)"); v == nil || v.MOID != "vm-2" {
		t.Errorf("FindVM(app (vm-2)) = %+v", v)
	}
}

// Host metrics carry the host name the topology has (the kuparashit export's
// spelling), not the vCenter's other case or short form.
func TestHostLabelsFollowKuparashitNames(t *testing.T) {
	inv := &Inventory{Hosts: map[string]*Host{
		"host-1": {MOID: "host-1", Name: "ESX01.corp.local"},
		"host-2": {MOID: "host-2", Name: "esx02"},
		"host-3": {MOID: "host-3", Name: "10.0.0.3"},
		"host-4": {MOID: "host-4", Name: "esx04.corp.local"},
	}}
	col := &Collector{KupVCs: func() map[string][]string {
		return map[string][]string{"vc01": {"esx01.corp.local", "esx02.corp.local", "10.0.0.3"}}
	}}
	col.nameHosts(inv, "VC01")
	for id, want := range map[string]string{"host-1": "esx01.corp.local", "host-2": "esx02.corp.local", "host-3": "10.0.0.3", "host-4": "esx04.corp.local"} {
		if got := inv.Hosts[id].metricName(); got != want {
			t.Errorf("%s labelled %q, want %q", id, got, want)
		}
	}
}
