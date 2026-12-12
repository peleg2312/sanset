package demo

import (
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// VM configuration cases of the "Why is it slow" panel (api diagnose_vmconf.go):
// numbers only a vcenter source exports (sources/vcenter/vmconf.go), so all four
// VMs are on DirectVC, the vCenter the demo reads directly (vcdirect.go). The
// other vCenters are Aria-only: their VMs show "not collected" for these checks.
//
//   - app-host-vm-snapshot: runs on 3 delta disks, on a snapshot about 5 days.
//   - app-host-vm-iops-limit: its disk capped at 600 IOPS, the VM flat at the cap.
//   - app-host-vm-swap: ESXi reads its memory back from disk at 3.2 MB/s (5 GB swapped, ballooning).
//   - app-host-ds-full: its home datastore is 97 % full; no other case VM is on it.
//
// Picked after every other case, each on a host of its own.

// VMConfCase is one VM's planted configuration.
type VMConfCase struct {
	SnapDepth  float64
	IOPSCap    float64 // per disk (scsi0:0), the VM's only disk
	SwapInMBps float64
	FullDS     string // its datastore, 97 % full
}

const vmConfIOPSCap = 600

func (p *picker) vmConfCases() {
	e := p.e
	if e.VMConf == nil {
		e.VMConf = map[string]*VMConfCase{}
	}
	x := p.exp[DirectVC]
	if x == nil {
		return
	}
	dsOf := func(v *VMInfo) string { return x.VMs[v.Name].Datastore }
	// Datastores some other case VM is on: a full datastore there would add a finding to it.
	taken := map[string]bool{}
	for _, sc := range e.Scenarios {
		if sc.VC == DirectVC {
			taken[x.VMs[sc.VM].Datastore] = true
		}
	}
	for _, v := range e.VMs {
		if v.VC == DirectVC && v.Hot > 0 {
			taken[x.VMs[v.Name].Datastore] = true
		}
	}
	p.skip = func(v *VMInfo) bool { return v.VC != DirectVC }
	defer func() { p.skip = nil }()
	if v := p.pick("host-vm-snapshot", "VM runs on a chain of snapshot delta disks; the SAN is clean", "host", false); v != nil {
		v.Hot = 6.5
		e.VMConf[v.VC+"/"+v.Name] = &VMConfCase{SnapDepth: 3}
		taken[dsOf(v)] = true
	}
	if v := p.pick("host-vm-iops-limit", "VM disk capped at 600 IOPS in vCenter; the VM runs flat at the cap, the array idle", "host", false); v != nil {
		v.Hot = 7
		v.IOPS = vmConfIOPSCap
		e.VMConf[v.VC+"/"+v.Name] = &VMConfCase{IOPSCap: vmConfIOPSCap}
		taken[dsOf(v)] = true
	}
	if v := p.pick("host-vm-swap", "ESXi swaps the VM's memory to disk (host short of RAM); the SAN is clean", "host", false); v != nil {
		v.Hot = 6
		e.VMConf[v.VC+"/"+v.Name] = &VMConfCase{SwapInMBps: 3.2}
		taken[dsOf(v)] = true
	}
	p.skip = func(v *VMInfo) bool { return v.VC != DirectVC || taken[dsOf(v)] }
	if v := p.pick("host-ds-full", "The VM's datastore is 97% full: VMs pause when thin disks or snapshots grow", "host", false); v != nil {
		v.Hot = 6
		e.VMConf[v.VC+"/"+v.Name] = &VMConfCase{FullDS: dsOf(v)}
	}
}

// vmConfVM: the capped VM's IOPS sit flat at its limit during the incident.
func (m *Metrics) vmConfVM(name string, v VMInfo, f func(VMInfo, float64) float64) func(VMInfo, float64) float64 {
	c := m.E.VMConf[v.VC+"/"+v.Name]
	if c == nil || c.IOPSCap == 0 {
		return f
	}
	share := map[string]float64{"sanset_vm_write_iops": 0.6, "sanset_vm_read_iops": 0.4, "sanset_vm_write_iops_peak": 0.6, "sanset_vm_read_iops_peak": 0.4}[name]
	if share == 0 {
		return f
	}
	return func(v VMInfo, t float64) float64 {
		r := m.ramp(t)
		return share * c.IOPSCap * (0.55*wobble(v.Name+name, t)*(1-r) + 0.995*r)
	}
}

// vmConfSeries: what the vcenter source exports for DirectVC.
func (m *Metrics) vmConfSeries(name, q string) ([]gen, bool) {
	e := m.E
	vmLabels := func(vc, vm string) map[string]string {
		return map[string]string{"vc": vc, "vm": vm, "instance": DirectSource, "moid": "vm-" + fmt.Sprint(len(vm)*97)}
	}
	each := func(val func(c *VMConfCase, t float64) float64, extra map[string]string) []gen {
		var out []gen
		for k, c := range e.VMConf {
			vc, vm, _ := strings.Cut(k, "/")
			c := c
			if val(c, 0) == 0 && val(c, 1e12) == 0 {
				continue
			}
			l := vmLabels(vc, vm)
			for a, b := range extra {
				l[a] = b
			}
			out = append(out, gen{labels: l, f: func(t float64) float64 { return val(c, t) }})
		}
		return out
	}
	switch name {
	case "sanset_vcenter_vmconf_vms":
		n := 0.0
		for _, v := range e.VMs {
			if v.VC == DirectVC {
				n++
			}
		}
		return []gen{{labels: map[string]string{"vc": DirectVC, "instance": DirectSource}, f: func(float64) float64 { return n }}}, true
	case "sanset_vm_snapshot_depth":
		count := strings.Contains(q, "count_over_time") // 5-minute samples in 7 days: about 5 days on the snapshot
		return each(func(c *VMConfCase, _ float64) float64 {
			if count && c.SnapDepth > 0 {
				return 1440
			}
			return c.SnapDepth
		}, nil), true
	case "sanset_vm_disk_iops_limit":
		return each(func(c *VMConfCase, _ float64) float64 { return c.IOPSCap }, map[string]string{"disk": "scsi0:0"}), true
	case "sanset_vm_mem_swapin_mbps":
		return each(func(c *VMConfCase, t float64) float64 { return c.SwapInMBps * m.ramp(t) }, nil), true
	case "sanset_vm_mem_swapped_mb":
		return each(func(c *VMConfCase, t float64) float64 {
			if c.SwapInMBps == 0 {
				return 0
			}
			return 800 + 4300*m.ramp(t)
		}, nil), true
	case "sanset_vm_mem_balloon_mb":
		return each(func(c *VMConfCase, t float64) float64 {
			if c.SwapInMBps == 0 {
				return 0
			}
			return 1500 * m.ramp(t)
		}, nil), true
	case "sanset_datastore_capacity_bytes", "sanset_datastore_free_bytes":
		var x *kuparashit.Export
		for _, ex := range e.Exports {
			if ex.VC == DirectVC {
				x = ex
			}
		}
		if x == nil {
			return nil, true
		}
		full := map[string]bool{}
		for _, c := range e.VMConf {
			if c.FullDS != "" {
				full[c.FullDS] = true
			}
		}
		var out []gen
		for ds, d := range x.DS {
			capac := float64(d.Size)
			if capac <= 0 {
				capac = 4 << 40
			}
			v := capac
			if name == "sanset_datastore_free_bytes" {
				v = capac * (0.25 + 0.2*frac(ds))
				if full[ds] {
					v = capac * 0.03
				}
			}
			out = append(out, gen{labels: map[string]string{"vc": DirectVC, "datastore": ds, "instance": DirectSource, "type": "VMFS"},
				f: func(float64) float64 { return v }})
		}
		return out, true
	}
	return nil, false
}
