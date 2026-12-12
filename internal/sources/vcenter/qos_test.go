package vcenter

import (
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/vmware/govmomi/vim25/types"
)

func TestDiskIOAllocation(t *testing.T) {
	i64 := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name   string
		in     *types.StorageIOAllocationInfo
		lim    int64
		shares string
	}{
		{"absent", nil, 0, ""},
		{"unlimited -1", &types.StorageIOAllocationInfo{Limit: i64(-1), Shares: &types.SharesInfo{Level: types.SharesLevelNormal}}, 0, "normal"},
		{"limit nil", &types.StorageIOAllocationInfo{}, 0, ""},
		{"limit 0", &types.StorageIOAllocationInfo{Limit: i64(0)}, 0, ""},
		{"limited", &types.StorageIOAllocationInfo{Limit: i64(2000), Shares: &types.SharesInfo{Shares: 2000, Level: types.SharesLevelHigh}}, 2000, "high"},
	} {
		vm := &VM{}
		unit := int32(1)
		vm.setDevices([]types.BaseVirtualDevice{
			&types.ParaVirtualSCSIController{VirtualSCSIController: types.VirtualSCSIController{VirtualController: types.VirtualController{VirtualDevice: types.VirtualDevice{Key: 1000}}}},
			&types.VirtualDisk{VirtualDevice: types.VirtualDevice{Key: 2001, ControllerKey: 1000, UnitNumber: &unit}, StorageIOAllocation: tc.in},
		})
		if len(vm.Disks) != 1 || vm.Disks[0].IOPSLimit != tc.lim || vm.Disks[0].Shares != tc.shares || vm.Disks[0].Instance != "scsi0:1" {
			t.Errorf("%s: %+v, want limit %d shares %q", tc.name, vm.Disks, tc.lim, tc.shares)
		}
	}
}

func TestVMLimitSamplesQoS(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 5, 0, 0, time.UTC)
	inv := newInventory()
	inv.DS["datastore-1"] = &Datastore{MOID: "datastore-1", Name: "CL01-DS001"}
	inv.VMs["vm-1"] = &VM{MOID: "vm-1", Name: "sql-01", Disks: []Disk{
		{Instance: "scsi0:0", Datastore: "datastore-1"},
		{Instance: "scsi0:1", Datastore: "datastore-1", IOPSLimit: 1000},
		{Instance: "scsi0:2", Datastore: "datastore-1", RDM: "naa.600a", IOPSLimit: 500},
		{Instance: "scsi0:3", Datastore: "datastore-9", IOPSLimit: 5000},
	}}
	inv.VMs["vm-2"] = &VM{MOID: "vm-2", Name: "tmpl", Template: true, Disks: []Disk{{Instance: "scsi0:0", IOPSLimit: 100}}}
	got := map[string]float64{}
	for _, s := range vmLimitSamples(inv, "vc01", "vc-a", now) {
		if strings.HasPrefix(s.Name, "sanset_vm_disk_iops_limit") {
			got[s.Key()] = s.Value
		}
	}
	want := map[string]float64{
		metrics.NewSample("sanset_vm_disk_iops_limit", 0, now, metrics.L("vc", "vc01"), metrics.L("vm", "sql-01"), metrics.L("instance", "vc-a"), metrics.L("disk", "scsi0:1"),
			metrics.L("datastore", "CL01-DS001"), metrics.L("naa", ""), metrics.L("moid", "vm-1")).Key(): 1000,
		metrics.NewSample("sanset_vm_disk_iops_limit", 0, now, metrics.L("vc", "vc01"), metrics.L("vm", "sql-01"), metrics.L("instance", "vc-a"), metrics.L("disk", "scsi0:2"),
			metrics.L("datastore", "CL01-DS001"), metrics.L("naa", "naa.600a"), metrics.L("moid", "vm-1")).Key(): 500,
		metrics.NewSample("sanset_vm_disk_iops_limit", 0, now, metrics.L("vc", "vc01"), metrics.L("vm", "sql-01"), metrics.L("instance", "vc-a"), metrics.L("disk", "scsi0:3"),
			metrics.L("datastore", ""), metrics.L("naa", ""), metrics.L("moid", "vm-1")).Key(): 5000,
		metrics.NewSample("sanset_vm_disk_iops_limits", 0, now, metrics.L("vc", "vc01"), metrics.L("instance", "vc-a")).Key(): 3,
	}
	if len(got) != len(want) {
		t.Errorf("%d samples, want %d: %v", len(got), len(want), got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	// No limits: the count is still sent, as 0.
	ss := vmLimitSamples(newInventory(), "vc01", "vc-a", now)
	if len(ss) != 1 || ss[0].Name != "sanset_vm_disk_iops_limits" || ss[0].Value != 0 {
		t.Errorf("no limits: %v", ss)
	}
}
