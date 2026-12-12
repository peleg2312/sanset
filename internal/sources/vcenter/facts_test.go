package vcenter

import (
	"encoding/json"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/vmware/govmomi/vim25/types"
)

func TestDiskFacts(t *testing.T) {
	yes, no := true, false
	unit := func(n int32) *int32 { return &n }
	ctl := &types.ParaVirtualSCSIController{VirtualSCSIController: types.VirtualSCSIController{
		VirtualController: types.VirtualController{VirtualDevice: types.VirtualDevice{Key: 1001}, BusNumber: 1}, SharedBus: types.VirtualSCSISharingPhysicalSharing}}
	disk := func(b types.BaseVirtualDeviceBackingInfo) *types.VirtualDisk {
		return &types.VirtualDisk{VirtualDevice: types.VirtualDevice{Key: 2000, ControllerKey: 1001, UnitNumber: unit(3), Backing: b}, CapacityInKB: 1024}
	}
	for _, c := range []struct {
		name                         string
		b                            types.BaseVirtualDeviceBackingInfo
		prov, rdm, sharing, diskMode string
	}{
		{"thin", &types.VirtualDiskFlatVer2BackingInfo{ThinProvisioned: &yes, DiskMode: "persistent"}, "thin", "", "", "persistent"},
		{"eager", &types.VirtualDiskFlatVer2BackingInfo{ThinProvisioned: &no, EagerlyScrub: &yes, Sharing: "sharingMultiWriter"}, "thick-eager", "", "sharingMultiWriter", ""},
		{"lazy", &types.VirtualDiskFlatVer2BackingInfo{ThinProvisioned: &no}, "thick-lazy", "", "", ""},
		{"not given", &types.VirtualDiskFlatVer2BackingInfo{}, "", "", "", ""},
		{"prdm", &types.VirtualDiskRawDiskMappingVer1BackingInfo{CompatibilityMode: "physicalMode", DeviceName: "/vmfs/devices/disks/naa.1"}, "rdm", "physical", "", ""},
		{"vrdm", &types.VirtualDiskRawDiskMappingVer1BackingInfo{CompatibilityMode: "virtualMode", DiskMode: "independent_persistent"}, "rdm", "virtual", "", "independent_persistent"},
	} {
		var vm VM
		vm.setDevices([]types.BaseVirtualDevice{ctl, disk(c.b)})
		d := vm.Disks[0]
		if d.Instance != "scsi1:3" || d.Provision != c.prov || d.RDMMode != c.rdm || d.Sharing != c.sharing || d.Mode != c.diskMode || d.BusSharing != "physicalSharing" {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

func TestExportVSphereFacts(t *testing.T) {
	unc := int64(3 << 30)
	inv := &Inventory{VMs: map[string]*VM{"vm-1": {MOID: "vm-1", Name: "db1", Disks: []Disk{{Instance: "scsi0:0", Datastore: "ds-1", CapKB: 8, Provision: "thin"}}}},
		Hosts: map[string]*Host{}, DS: map[string]*Datastore{
			"ds-1": {MOID: "ds-1", Name: "DS1", Capacity: 10 << 30, Free: 2 << 30, Uncommitted: &unc, VMFSMajor: 6, VMFSVersion: "6.82", UnmapPriority: "low", Extents: []string{"naa.1"}},
			"ds-2": {MOID: "ds-2", Name: "DS2", Extents: []string{"naa.2"}}, // summary not read: no free
		}, Pods: map[string]string{}, Compute: map[string]string{}, Cluster: map[string]bool{}}
	b, err := Export(inv, "vc", "", "")
	if err != nil {
		t.Fatal(err)
	}
	e, err := kuparashit.Parse(b, "vc")
	if err != nil {
		t.Fatal(err)
	}
	d1 := e.DS["DS1"]
	if d1.Free == nil || *d1.Free != 2<<30 || d1.Uncommitted == nil || *d1.Uncommitted != unc || d1.VMFSMajor != 6 || d1.UnmapPriority != "low" {
		t.Errorf("DS1 %+v", d1.DSFacts)
	}
	if e.DS["DS2"].Free != nil {
		t.Error("DS2 without summary: want free not read")
	}
	if v := e.VMs["db1"]; len(v.VDisks) != 1 || v.VDisks[0].Datastore != "DS1" || v.VDisks[0].Provision != "thin" {
		raw, _ := json.Marshal(v.VDisks)
		t.Errorf("db1 vdisks %s", raw)
	}
}
