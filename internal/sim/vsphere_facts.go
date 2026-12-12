package sim

import (
	"strings"

	"github.com/vmware/govmomi/vim25/types"
)

// vSphere facts of the fake vCenter (docs/vsphere-facts.md): thin overcommit
// per datastore, VMFS version and UNMAP, disk provisioning, RDM mode and
// bus sharing, so full-scale runs read and carry every one of them.

// simUncommitted: what thin disks may still grow by; about one datastore in
// six is overcommitted past 150%.
func simUncommitted(name string, size int64) int64 {
	if fnvIdx(name+"#oc", 6) == 0 {
		return size * 9 / 10 // used 70% + 90% = 160% provisioned
	}
	return size * int64(fnvIdx(name+"#unc", 40)) / 100
}

// simVmfs: VMFS 6 with low UNMAP priority; one in 25 still VMFS 5, one in 30 with UNMAP off.
func simVmfs(name string, v *types.HostVmfsVolume) *types.HostVmfsVolume {
	v.MajorVersion, v.Version, v.UnmapPriority, v.UnmapGranularity = 6, "6.82", "low", 1024
	if fnvIdx(name+"#vmfs5", 25) == 0 {
		v.MajorVersion, v.Version, v.UnmapPriority, v.UnmapGranularity = 5, "5.81", "", 0
	} else if fnvIdx(name+"#unmap", 30) == 0 {
		v.UnmapPriority = "none"
	}
	return v
}

// simFlat: thin for most disks, eager zeroed thick for database disks, lazy for a few.
func simFlat(vm string, i int, b *types.VirtualDiskFlatVer2BackingInfo) *types.VirtualDiskFlatVer2BackingInfo {
	t, f := true, false
	switch {
	case strings.Contains(vm, "ora") || strings.Contains(vm, "sql"):
		b.ThinProvisioned, b.EagerlyScrub = &f, &t
	case fnvIdx(vm+"#lazy"+string(rune('0'+i%10)), 8) == 0:
		b.ThinProvisioned, b.EagerlyScrub = &f, &f
	default:
		b.ThinProvisioned = &t
	}
	if strings.Contains(vm, "rac") && i > 0 {
		b.Sharing = "sharingMultiWriter"
	}
	return b
}

// simRDMMode: physical for clustered (RAC, MSCS) VMs, virtual for one RDM in five of the others.
func simRDMMode(vm string, i int) string {
	if !strings.Contains(vm, "rac") && fnvIdx(vm+"#vrdm"+string(rune('0'+i%10)), 5) == 0 {
		return "virtualMode"
	}
	return "physicalMode"
}

// simBusSharing: clustered VMs (RAC, MSCS) share their SCSI bus physically.
func simBusSharing(v *VM, devs []types.BaseVirtualDevice) {
	if !strings.Contains(v.Name, "rac") && !strings.Contains(v.Name, "mscs") {
		return
	}
	for _, d := range devs {
		if c, ok := d.(*types.ParaVirtualSCSIController); ok && c.BusNumber > 0 {
			c.SharedBus = types.VirtualSCSISharingPhysicalSharing
		}
	}
}
