package vcenter

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vmware/govmomi/vim25/types"

	"github.com/peleg2312/sanset/internal/sim"
)

func TestDiskConf(t *testing.T) {
	lim := func(n int64) *types.StorageIOAllocationInfo { return &types.StorageIOAllocationInfo{Limit: &n} }
	flat := func(name string, parent *types.VirtualDiskFlatVer2BackingInfo) *types.VirtualDiskFlatVer2BackingInfo {
		return &types.VirtualDiskFlatVer2BackingInfo{VirtualDeviceFileBackingInfo: types.VirtualDeviceFileBackingInfo{FileName: name}, Parent: parent}
	}
	base := flat("[ds1] a/a.vmdk", nil)
	d1 := flat("[ds1] a/a-000001.vmdk", base)
	d2 := flat("[ds1] a/a-000002.vmdk", d1)
	for _, c := range []struct {
		name  string
		disk  types.VirtualDisk
		limit int64
		depth int
	}{
		{"plain", types.VirtualDisk{VirtualDevice: types.VirtualDevice{Backing: base}}, 0, 0},
		{"unlimited -1", types.VirtualDisk{VirtualDevice: types.VirtualDevice{Backing: base}, StorageIOAllocation: lim(-1)}, 0, 0},
		{"limit 500", types.VirtualDisk{VirtualDevice: types.VirtualDevice{Backing: base}, StorageIOAllocation: lim(500)}, 500, 0},
		{"two deltas", types.VirtualDisk{VirtualDevice: types.VirtualDevice{Backing: d2}}, 0, 2},
		{"delta name, no parent", types.VirtualDisk{VirtualDevice: types.VirtualDevice{Backing: flat("[ds1] a/a-000004.vmdk", nil)}}, 0, 1},
		{"sesparse chain", types.VirtualDisk{VirtualDevice: types.VirtualDevice{Backing: &types.VirtualDiskSeSparseBackingInfo{
			Parent: &types.VirtualDiskSeSparseBackingInfo{}}}}, 0, 1},
		{"rdm virtual mode on a snapshot", types.VirtualDisk{VirtualDevice: types.VirtualDevice{Backing: &types.VirtualDiskRawDiskMappingVer1BackingInfo{
			Parent: &types.VirtualDiskRawDiskMappingVer1BackingInfo{}}}}, 0, 1},
	} {
		d := c.disk
		if n := diskDepth(&d); n != c.depth {
			t.Errorf("%s: depth %d, want %d (limit %d is read by inventory.go)", c.name, n, c.depth, c.limit)
		}
	}
}

// The vmconf fault planted in the fake vCenter reaches the cycle's series.
func TestVMConfAgainstFake(t *testing.T) {
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultVMConf); err != nil {
		t.Fatal(err)
	}
	planted := e.VMConfVMs()
	if len(planted) != 4 {
		t.Fatalf("planted %v", planted)
	}
	srv := httptest.NewTLSServer(e.VCenter(0))
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	col.Dir = t.TempDir()
	ctx := context.Background()
	defer col.Close(ctx)
	r, err := col.Cycle(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if m := byName(r.State, "sanset_vcenter_vmconf_vms"); len(m) != 1 || m[0].Value == 0 {
		t.Errorf("marker %+v", m)
	}
	snap := byName(r.State, "sanset_vm_snapshot_depth")
	if len(snap) != 1 || label(snap[0], "vm") != planted[sim.VMConfSnapshot] || snap[0].Value != 3 {
		t.Errorf("snapshot depth %+v, want 3 on %s", snap, planted[sim.VMConfSnapshot])
	}
	lims := byName(r.State, "sanset_vm_disk_iops_limit")
	if len(lims) == 0 {
		t.Error("no IOPS limit series")
	}
	capped := 0 // the sim caps some other VMs' disks too (main's limits)
	for _, s := range lims {
		if label(s, "vm") == planted[sim.VMConfIOPSLimit] {
			if s.Value != sim.VMConfIOPSCap || label(s, "disk") == "" {
				t.Errorf("limit %+v", s)
			}
			capped++
		}
	}
	if capped == 0 {
		t.Errorf("no IOPS limit on the planted VM %s", planted[sim.VMConfIOPSLimit])
	}
	full := 0
	for _, s := range byName(r.State, "sanset_datastore_free_bytes") {
		for _, c := range byName(r.State, "sanset_datastore_capacity_bytes") {
			if label(c, "moid") == label(s, "moid") && s.Value < 0.05*c.Value {
				full++
			}
		}
	}
	if full != 1 {
		t.Errorf("%d datastores under 5%% free, want 1", full)
	}
	swapIn := byName(r.Samples, "sanset_vm_mem_swapin_mbps")
	if len(swapIn) == 0 {
		t.Fatal("no swap-in samples")
	}
	for _, s := range append(swapIn, byName(r.Samples, "sanset_vm_mem_swapped_mb")...) {
		if label(s, "vm") != planted[sim.VMConfSwap] {
			t.Errorf("memory series for a VM that does not swap: %+v", s)
		}
	}
	if s := swapIn[0]; s.Value != 4 {
		t.Errorf("swap-in %v MB/s, want 4", s.Value)
	}
}
