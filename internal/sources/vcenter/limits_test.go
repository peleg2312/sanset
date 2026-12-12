package vcenter

import (
	"testing"
	"time"

	"github.com/vmware/govmomi/vim25/types"
)

// The settings that cap a VM on purpose: a virtual disk's IOPS limit (from
// the device list already read) and the VM's CPU limit and reservation
// (config.cpuAllocation), as PropertyCollector sends them.
func TestVMLimits(t *testing.T) {
	i64 := func(v int64) *int64 { return &v }
	unit := int32(1)
	vm := &VM{Name: "app-2272", NumCPU: 4}
	ctl := &types.ParaVirtualSCSIController{VirtualSCSIController: types.VirtualSCSIController{VirtualController: types.VirtualController{BusNumber: 0, VirtualDevice: types.VirtualDevice{Key: 1000}}}}
	d1 := &types.VirtualDisk{VirtualDevice: types.VirtualDevice{Key: 2000, ControllerKey: 1000, UnitNumber: new(int32)}, CapacityInKB: 1 << 20,
		StorageIOAllocation: &types.StorageIOAllocationInfo{Limit: i64(-1)}}
	d2 := &types.VirtualDisk{VirtualDevice: types.VirtualDevice{Key: 2001, ControllerKey: 1000, UnitNumber: &unit}, CapacityInKB: 1 << 20,
		StorageIOAllocation: &types.StorageIOAllocationInfo{Limit: i64(150)}}
	for _, c := range []struct {
		name string
		val  any
		op   types.PropertyChangeOp
	}{
		{"config.hardware.device", types.ArrayOfVirtualDevice{VirtualDevice: []types.BaseVirtualDevice{ctl, d1, d2}}, types.PropertyChangeOpAssign},
		{"config.cpuAllocation", types.ResourceAllocationInfo{Limit: i64(1200), Reservation: i64(0)}, types.PropertyChangeOpAssign},
	} {
		vm.set(types.PropertyChange{Name: c.name, Val: c.val, Op: c.op})
	}
	if len(vm.Disks) != 2 || vm.Disks[0].IOPSLimit != 0 || vm.Disks[1].IOPSLimit != 150 || vm.Disks[1].Instance != "scsi0:1" {
		t.Fatalf("disks %+v", vm.Disks)
	}
	if vm.CPULimitMHz != 1200 || vm.CPUReservMHz != 0 {
		t.Fatalf("cpu %d %d", vm.CPULimitMHz, vm.CPUReservMHz)
	}
	inv := &Inventory{VMs: map[string]*VM{"vm-1": vm, "vm-2": {Name: "plain", Disks: []Disk{{Key: 1, Instance: "scsi0:0"}}}}}
	got := map[string]float64{}
	for _, s := range vmLimitSamples(inv, "vc01", "vc-src", time.Unix(1765087500, 0)) {
		k := s.Name
		for _, l := range s.Labels {
			if l.Name == "disk" || l.Name == "vm" {
				k += " " + l.Value
			}
		}
		got[k] = s.Value
	}
	want := map[string]float64{"sanset_vm_disk_iops_limit scsi0:1 app-2272": 150, "sanset_vm_cpu_limit_mhz app-2272": 1200, "sanset_vm_vcpus app-2272": 4, "sanset_vm_disk_iops_limits": 1}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v (all %v)", k, got[k], v, got)
		}
	}
	// No limit any more: unlimited is -1.
	vm.set(types.PropertyChange{Name: "config.cpuAllocation", Val: types.ResourceAllocationInfo{Limit: i64(-1)}, Op: types.PropertyChangeOpAssign})
	if vm.CPULimitMHz != 0 {
		t.Fatal("-1 is no limit")
	}
}
