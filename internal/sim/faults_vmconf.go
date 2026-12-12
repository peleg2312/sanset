package sim

import "github.com/vmware/govmomi/vim25/types"

// FaultVMConf plants VM configuration that slows a VM with the SAN clean
// (api diagnose_vmconf.go), in the fake vCenter vc01 (internal/sim/vcenter.go)
// only: the data comes from the vcenter source, never from Aria. On the first
// four powered-on VMs of vc01 that nothing else makes slow (VMConfVMs):
//   - host-vm-snapshot: the VM's disks run on a chain of 3 delta disks
//     (backing parents, files <vm>-000003.vmdk);
//   - host-vm-iops-limit: every disk of the VM capped at 150 IOPS while it
//     does far more (the fake's IOPS): flat at the limit;
//   - host-vm-swap: the VM swaps: 6 GB swapped, 4 MB/s read back, ballooning;
//   - host-ds-full: the VM's home datastore has 2 % free.
//
// Each of the four is slow in the fake vCenter (its disk latency x12).
const FaultVMConf = "vmconf"

func init() { FaultModes = append(FaultModes, FaultVMConf) }

// VMConf plant kinds, in VMConfVMs order.
const (
	VMConfSnapshot  = "host-vm-snapshot"
	VMConfIOPSLimit = "host-vm-iops-limit"
	VMConfSwap      = "host-vm-swap"
	VMConfDSFull    = "host-ds-full"
)

// VMConfIOPSCap is the planted per-disk IOPS limit.
const VMConfIOPSCap = 150

// VMConfVMs: under FaultVMConf, the planted vc01 VM name of each kind.
func (e *Estate) VMConfVMs() map[string]string {
	out := map[string]string{}
	if !e.Fault(FaultVMConf) {
		return out
	}
	kinds := []string{VMConfSnapshot, VMConfIOPSLimit, VMConfSwap, VMConfDSFull}
	hot := e.hotVMs()
	usedDS := map[string]bool{}
	for _, v := range e.VMs {
		if len(out) == len(kinds) {
			break
		}
		if v.VC != VCenterName(0) || fnvIdx(v.Name+"#off", 40) == 0 || hot[AriaID(v)] || len(v.RDMs) > 0 {
			continue
		}
		k := kinds[len(out)]
		if k == VMConfDSFull && usedDS[v.Datastore] {
			continue // the full datastore holds none of the other planted VMs
		}
		usedDS[v.Datastore] = true
		out[k] = v.Name
	}
	return out
}

// vmConfOf is the planted kind of VM name in vCenter vc ("" when none).
func (f *fakeVC) vmConfOf(name string) string {
	if f.idx != 0 || !f.e.Fault(FaultVMConf) {
		return ""
	}
	f.vmconfOnce.Do(func() {
		f.vmconf = map[string]string{}
		for k, n := range f.e.VMConfVMs() {
			f.vmconf[n] = k
		}
	})
	return f.vmconf[name]
}

// vmConfDisk changes one planted VM disk: the delta chain or the IOPS limit.
func (f *fakeVC) vmConfDisk(v *VM, d *types.VirtualDisk) {
	switch f.vmConfOf(v.Name) {
	case VMConfSnapshot:
		b, ok := d.Backing.(*types.VirtualDiskFlatVer2BackingInfo)
		if !ok {
			return
		}
		base := *b
		name := b.FileName[:len(b.FileName)-len(".vmdk")]
		chain := &base
		for i := 1; i <= 3; i++ {
			next := base
			next.FileName = name + "-00000" + string(rune('0'+i)) + ".vmdk"
			next.Parent = chain
			chain = &next
		}
		d.Backing = chain
	case VMConfIOPSLimit:
		lim := int64(VMConfIOPSCap)
		d.StorageIOAllocation = &types.StorageIOAllocationInfo{Limit: &lim}
	}
}

// vmConfFree is a datastore's free space under the fault.
func (f *fakeVC) vmConfFree(d dsInfo) int64 {
	if f.idx == 0 && f.e.Fault(FaultVMConf) {
		for _, v := range f.vms {
			if f.vmConfOf(v.Name) == VMConfDSFull && v.Datastore == d.Name {
				return d.Size / 50
			}
		}
	}
	return d.Size * 3 / 10
}

// vmConfHot: the planted VMs are slow in the fake vCenter.
func (f *fakeVC) vmConfHot(v *VM) bool { return f.vmConfOf(v.Name) != "" }

// vmConfValue: the swapping VM's memory counters (KB, KBps).
func (f *fakeVC) vmConfValue(v *VM, counter string, val int64) int64 {
	if f.vmConfOf(v.Name) != VMConfSwap {
		return val
	}
	switch counter {
	case "mem.swapped.average":
		return 6 << 20
	case "mem.vmmemctl.average":
		return 2 << 20
	case "mem.swapinRate.average":
		return 4096
	}
	return val
}
