package vcenter

import (
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/vmware/govmomi/vim25/types"

	"github.com/peleg2312/sanset/internal/metrics"
)

// VM configuration that slows a VM without any fault on the SAN (the slow-VM
// causes host-vm-snapshot, host-vm-iops-limit, host-ds-full, host-vm-swap;
// docs/diagnosis.md, docs/vcenter.md "VM configuration"). Everything here
// comes from answers the collector already gets: each disk's backing chain
// and storageIOAllocation are in config.hardware.device, a datastore's
// capacity and free space in its summary. No call or property is added.
// Written every cycle at collection time (re-emitted every 5 minutes):
//
//   - sanset_vcenter_vmconf_vms{vc,instance}: VMs whose devices were read; the
//     API reads it as "this vCenter's VM configuration is known", so a VM with
//     no snapshot or limit series has none (and an Aria-only vCenter shows "no data").
//   - sanset_vm_snapshot_depth{vc,vm,moid,instance}: delta disks under the VM's
//     deepest disk, only for VMs running on a snapshot.
//   - sanset_vm_disk_iops_limit{vc,vm,moid,instance,disk}: per disk, only for
//     VMs with at least one limited disk; -1 for its unlimited disks.
//   - sanset_datastore_capacity_bytes, sanset_datastore_free_bytes
//     {vc,datastore,moid,type,instance}: every datastore with a capacity.

// reDelta is a snapshot delta disk's file name: vm-000001.vmdk.
var reDelta = regexp.MustCompile(`-\d{6}\.vmdk$`)

// diskConf is a disk's IOPS limit (0: none) and snapshot depth.
func diskConf(d *types.VirtualDisk) (limit int64, depth int) {
	if a := d.StorageIOAllocation; a != nil && a.Limit != nil && *a.Limit > 0 {
		limit = *a.Limit
	}
	depth = chainDepth(d.Backing)
	if depth == 0 {
		if fb, ok := d.Backing.(types.BaseVirtualDeviceFileBackingInfo); ok && reDelta.MatchString(fb.GetVirtualDeviceFileBackingInfo().FileName) {
			depth = 1 // a delta disk whose parents the answer left out
		}
	}
	return limit, depth
}

// chainDepth counts the parents of a disk backing: each one is a snapshot
// level the disk runs on.
func chainDepth(b types.BaseVirtualDeviceBackingInfo) int {
	n := 0
	for i := 0; i < 64 && b != nil; i++ { // vSphere's hard limit is 32 levels
		var next types.BaseVirtualDeviceBackingInfo
		switch x := b.(type) {
		case *types.VirtualDiskFlatVer2BackingInfo:
			if x.Parent != nil {
				next = x.Parent
			}
		case *types.VirtualDiskSeSparseBackingInfo:
			if x.Parent != nil {
				next = x.Parent
			}
		case *types.VirtualDiskSparseVer2BackingInfo:
			if x.Parent != nil {
				next = x.Parent
			}
		case *types.VirtualDiskRawDiskMappingVer1BackingInfo:
			if x.Parent != nil {
				next = x.Parent
			}
		case *types.VirtualDiskFlatVer1BackingInfo:
			if x.Parent != nil {
				next = x.Parent
			}
		case *types.VirtualDiskSparseVer1BackingInfo:
			if x.Parent != nil {
				next = x.Parent
			}
		}
		if next == nil {
			break
		}
		n++
		b = next
	}
	return n
}

// swapSeen: any sample of the VM's swapped, balloon or swap-in counters
// above zero in this window. Only those VMs get memory series: most VMs
// never swap, and 36,000 series of zeros would say nothing.
func swapSeen(ss ...*series) bool {
	for _, s := range ss {
		if s == nil {
			continue
		}
		for _, v := range s.v {
			if v > 0 {
				return true
			}
		}
	}
	return false
}

func swapName(n string) bool {
	return n == "sanset_vm_mem_swapped_mb" || n == "sanset_vm_mem_balloon_mb" || n == "sanset_vm_mem_swapin_mbps"
}

// vmConfSamples: snapshots, disk IOPS limits and datastore space, at collection time.
func vmConfSamples(inv *Inventory, vc, inst string, now time.Time) []metrics.Sample {
	il, vl := metrics.L("instance", inst), metrics.L("vc", vc)
	var out []metrics.Sample
	read := 0
	ids := make([]string, 0, len(inv.VMs))
	for id := range inv.VMs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		v := inv.VMs[id]
		if v.Template || v.Name == "" || !v.devicesSeen {
			continue
		}
		read++
		depth, limited := 0, false
		for _, d := range v.Disks {
			depth = max(depth, d.SnapDepth)
			limited = limited || d.IOPSLimit > 0
		}
		base := []metrics.Label{metrics.L("vm", v.Name), vl, metrics.L("moid", v.MOID), il}
		if depth > 0 {
			out = append(out, metrics.NewSample("sanset_vm_snapshot_depth", float64(depth), now, base...))
		}
		if !limited {
			continue
		}
		for _, d := range v.Disks {
			disk := d.Instance
			if disk == "" {
				disk = fmt.Sprintf("key%d", d.Key)
			}
			lim := float64(d.IOPSLimit)
			if d.IOPSLimit <= 0 {
				lim = -1
			}
			out = append(out, metrics.NewSample("sanset_vm_disk_iops_limit", lim, now, append(append([]metrics.Label{}, base...), metrics.L("disk", disk))...))
		}
	}
	out = append(out, metrics.NewSample("sanset_vcenter_vmconf_vms", float64(read), now, il, vl))
	dsIDs := make([]string, 0, len(inv.DS))
	for id := range inv.DS {
		dsIDs = append(dsIDs, id)
	}
	sort.Strings(dsIDs)
	for _, id := range dsIDs {
		d := inv.DS[id]
		if d.Name == "" || d.Capacity <= 0 {
			continue
		}
		l := []metrics.Label{metrics.L("datastore", d.Name), vl, metrics.L("moid", d.MOID), metrics.L("type", d.Type), il}
		out = append(out, metrics.NewSample("sanset_datastore_capacity_bytes", float64(d.Capacity), now, l...),
			metrics.NewSample("sanset_datastore_free_bytes", float64(d.Free), now, l...))
	}
	return out
}
