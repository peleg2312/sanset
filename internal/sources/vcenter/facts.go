package vcenter

import (
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"

	"github.com/vmware/govmomi/vim25/types"
)

// RVTools-style facts (docs/vsphere-facts.md), all from properties already
// read: config.hardware.device for the disks, info for VMFS. No new call.

// diskFacts fills a disk's provisioning, RDM mode, sharing, controller bus
// sharing and disk mode.
func (x *Disk) diskFacts(disk *types.VirtualDisk, bus map[int32]string) {
	x.BusSharing = bus[disk.ControllerKey]
	switch b := disk.Backing.(type) {
	case *types.VirtualDiskFlatVer2BackingInfo:
		x.Provision = provisionOf(b.ThinProvisioned, b.EagerlyScrub)
		x.Sharing, x.Mode = b.Sharing, b.DiskMode
	case *types.VirtualDiskRawDiskMappingVer1BackingInfo:
		x.Provision = "rdm"
		x.RDMMode = rdmMode(b.CompatibilityMode)
		x.Sharing, x.Mode = b.Sharing, b.DiskMode
	case *types.VirtualDiskSeSparseBackingInfo:
		x.Provision, x.Mode = "thin", b.DiskMode // sparse: thin by nature
	case *types.VirtualDiskSparseVer2BackingInfo:
		x.Provision, x.Mode = "thin", b.DiskMode
	}
}

// provisionOf is thin, thick-eager or thick-lazy; "" when vCenter left both unset.
func provisionOf(thin, eager *bool) string {
	switch {
	case thin != nil && *thin:
		return "thin"
	case eager != nil && *eager:
		return "thick-eager"
	case thin != nil || eager != nil:
		return "thick-lazy"
	}
	return ""
}

// rdmMode is physical or virtual from physicalMode / virtualMode.
func rdmMode(m string) string {
	switch strings.ToLower(m) {
	case "physicalmode":
		return "physical"
	case "virtualmode":
		return "virtual"
	}
	return m
}

// vmfsFacts reads the VMFS version and UNMAP settings of a VMFS datastore.
func (d *Datastore) vmfsFacts(x *types.VmfsDatastoreInfo) {
	d.VMFSMajor, d.VMFSVersion, d.UnmapPriority, d.UnmapGranKB = 0, "", "", 0
	if x.Vmfs == nil {
		return
	}
	d.VMFSMajor, d.VMFSVersion = x.Vmfs.MajorVersion, x.Vmfs.Version
	d.UnmapPriority, d.UnmapGranKB = x.Vmfs.UnmapPriority, x.Vmfs.UnmapGranularity
}

// facts copies the datastore's vSphere space and VMFS facts into the export.
// Free is written only for a datastore with a capacity (summary was read).
func (x *expDS) facts(d *Datastore) {
	if d.Capacity > 0 {
		f := d.Free
		x.Free = &f
		x.Uncommitted = d.Uncommitted
	}
	x.VMFSVersion, x.VMFSMajor, x.Unmap, x.UnmapGranKB = d.VMFSVersion, d.VMFSMajor, d.UnmapPriority, d.UnmapGranKB
}

// vdiskOf is one disk in the export's vdisks form.
func vdiskOf(d Disk, ds string, lunByUUID map[string]string) kuparashit.VDisk {
	out := kuparashit.VDisk{Unit: d.Instance, Datastore: ds, File: d.File, SizeKB: d.CapKB, Provision: d.Provision,
		RDMMode: d.RDMMode, Sharing: d.Sharing, BusSharing: d.BusSharing, Mode: d.Mode}
	if d.RDM != "" || d.LunUUID != "" {
		out.RDM = d.RDM
		if !sanDevice(out.RDM) {
			out.RDM = lunByUUID[d.LunUUID]
		}
	}
	return out
}
