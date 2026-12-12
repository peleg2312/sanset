package demo

import (
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// vSphere facts in the demo (docs/vsphere-facts.md): datastore free space and
// thin provisioning as vCenter reports them, VMFS version and UNMAP, and each
// VM's virtual disks (scsiX:Y, thin/thick, RDM mode, bus sharing). Every
// vCenter but the last has them, as with a vcenter source; the last one is
// kuparashit only, so its pages show "not read".
func (e *Estate) vsphereFacts() {
	for i, x := range e.Exports {
		if i == len(e.Exports)-1 && len(e.Exports) > 1 {
			continue
		}
		for name, d := range x.DS {
			f := frac(x.VC + "/" + name + "#space")
			size := int64(d.Size)
			if size <= 0 {
				continue
			}
			usedPct := 0.35 + 0.45*frac(name+"#used")
			switch {
			case f < 0.005:
				usedPct = 0.965 // nearly full: VMs stop when it fills
			case f < 0.025:
				usedPct = 0.88
			}
			free := int64(float64(size) * (1 - usedPct))
			unc := int64(float64(size) * 0.4 * frac(name+"#unc"))
			if f >= 0.025 && f < 0.06 {
				unc = int64(float64(size) * (0.9 + 0.5*frac(name+"#oc"))) // thin overcommitted
			}
			d.Free, d.Uncommitted = &free, &unc
			if d.NotSAN == "" && d.NAA != "" {
				d.VMFSMajor, d.VMFSVersion, d.UnmapPriority, d.UnmapGranKB = 6, "6.82", "low", 1024
				switch g := frac(name + "#vmfs"); {
				case g < 0.015:
					d.VMFSMajor, d.VMFSVersion, d.UnmapPriority, d.UnmapGranKB = 5, "5.81", "", 0
				case g < 0.025:
					d.UnmapPriority = "none"
				}
			}
			x.DS[name] = d
		}
		for name, v := range x.VMs {
			cl := x.ESX[v.Hostname].Cluster
			clustered := strings.Contains(cl, "RAC") || strings.Contains(cl, "SQL-FCI")
			var disks []kuparashit.VDisk
			for k, ds := range v.AllDatastores() {
				prov := "thin"
				switch {
				case strings.Contains(cl, "ORA") || strings.Contains(cl, "SQL") || strings.Contains(cl, "HANA"):
					prov = "thick-eager"
				case frac(name+ds+"#lazy") < 0.1:
					prov = "thick-lazy"
				}
				disks = append(disks, kuparashit.VDisk{Unit: fmt.Sprintf("scsi0:%d", k), Datastore: ds, SizeKB: int64(80+40*k) << 20, Provision: prov, Mode: "persistent"})
			}
			for k, n := range v.NAAs {
				ctl, unit := 1+k/15, k%15
				if unit >= 7 {
					unit++ // unit 7 is the controller's own
				}
				vd := kuparashit.VDisk{Unit: fmt.Sprintf("scsi%d:%d", ctl, unit), Datastore: v.Datastore, SizeKB: 256 << 20, Provision: "rdm", RDM: n, RDMMode: "physical", Mode: "independent_persistent"}
				if !clustered && frac(name+n+"#vrdm") < 0.2 {
					vd.RDMMode, vd.Mode = "virtual", "persistent"
				}
				if clustered {
					vd.BusSharing = "physicalSharing"
				}
				disks = append(disks, vd)
			}
			if clustered && len(disks) > 1 {
				disks[len(disks)-1].Sharing = "sharingMultiWriter"
			}
			v.VDisks = disks
			x.VMs[name] = v
		}
	}
}
