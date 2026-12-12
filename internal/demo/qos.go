package demo

import (
	"math"
	"strconv"
	"strings"
)

// QoS limits the collectors read for the QoS page (internal/api/qos.go) that
// the rest of the demo does not make: virtual disk IOPS limits of the VMs of
// the vCenter read directly (DirectVC; Aria does not give them) and per-SDC
// PowerFlex volume limits. A few of each run at their limit, the rest have room.

// qosVMLimit is the IOPS limit on a VM's first disk (0 = none): one VM in 40
// of DirectVC, and one in 300 of those sits at it.
func qosVMLimit(v VMInfo) float64 {
	if v.VC != DirectVC || v.IOPS <= 0 {
		return 0
	}
	switch h := h32(v.Name + "qos"); {
	case h%300 == 7:
		return math.Ceil(v.IOPS*1.02/10) * 10 // at the limit: the VM's IOPS swing up to it
	case h%40 == 3:
		return math.Max(500, math.Ceil(v.IOPS*3/500)*500)
	}
	return 0
}

// qosPFLimit is the IOPS limit on a PowerFlex volume's first host (0 = none):
// one volume in 12, the one in 60 at it.
func qosPFLimit(v PFVolInfo) float64 {
	if v.IOPS <= 0 {
		return 0
	}
	switch h := h32(v.System + "/" + v.Name + "qos"); {
	case h%60 == 5:
		return math.Ceil(v.IOPS*1.03/10) * 10
	case h%12 == 1:
		return math.Max(1000, math.Ceil(v.IOPS*4/1000)*1000)
	}
	return 0
}

// pfFirstSDC is each PowerFlex volume's first mapped host's name (system/volume -> name).
func (m *Metrics) pfFirstSDC() map[string]string {
	out := map[string]string{}
	for _, inv := range m.E.Inputs.PowerFlex {
		names := map[string]string{}
		for _, s := range inv.SDCs {
			names[s.ID] = s.Name
		}
		for _, v := range inv.Volumes {
			if len(v.SDCs) > 0 {
				out[inv.System+"/"+v.Name] = orName(names[v.SDCs[0]], v.SDCs[0])
			}
		}
	}
	return out
}

func orName(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// qosDayHigh is a VM's highest 20-second IOPS of the day ending at t, for the
// QoS planner's "max_over_time(...[1d])" reads: its usual peaks, plus, on VMs
// outside the diagnosis cases, a one-off spike day (1 in 25), a lasting rise
// (1 in 31) or drop (1 in 97) some days ago.
func (m *Metrics) qosDayHigh(v VMInfo, t float64) float64 {
	day := int((m.now() - t + 3600) / 86400) // 0 = the last day
	x := v.IOPS * (1.6 + 0.7*frac(v.Name+"dh"+strconv.Itoa(day)))
	if v.Hot != 0 || v.IOPSx != 0 {
		return x
	}
	h := h32(v.Name + "plan")
	switch {
	case h%25 == 3 && day == int(h/25%26)+1:
		x *= 4
	case h%31 == 5 && day < int(h/31%10)+3:
		x *= 2.3
	case h%97 == 9 && day < int(h/97%8)+3:
		x *= 0.4
	}
	return x
}

func (m *Metrics) qosSeries(name, q string) ([]gen, bool) {
	one := func(v float64) func(float64) float64 { return func(float64) float64 { return v } }
	var out []gen
	switch name {
	case "sanset_vm_read_iops_peak", "sanset_vm_write_iops_peak", "sanset_vm_read_kbps_peak", "sanset_vm_write_kbps_peak":
		if !strings.Contains(q, "[1d]") {
			return nil, false // every other read of the peaks: the usual made-up numbers
		}
		share := 0.6
		if strings.Contains(name, "_read_") {
			share = 0.4
		}
		kb := 1.0
		if strings.HasSuffix(name, "_kbps_peak") {
			kb = 20 // ~20 KB per I/O
		}
		for _, v := range m.E.VMs {
			v := v
			out = append(out, gen{labels: map[string]string{"vm": v.Name, "vc": v.VC, "instance": m.sourceOf(v.VC)}, f: func(t float64) float64 { return share * kb * m.qosDayHigh(v, t) }})
		}
	case "sanset_vm_disk_iops_limit":
		for _, v := range m.E.VMs {
			if l := qosVMLimit(v); l > 0 {
				out = append(out, gen{labels: map[string]string{"vc": v.VC, "vm": v.Name, "disk": "scsi0:0", "datastore": "", "naa": "", "instance": DirectSource}, f: one(l)})
			}
		}
	case "sanset_vm_disk_iops_limits":
		if m.directOf(DirectVC) == "" {
			return nil, true
		}
		n := 0.0
		for _, v := range m.E.VMs {
			if qosVMLimit(v) > 0 {
				n++
			}
		}
		out = append(out, gen{labels: map[string]string{"vc": DirectVC, "instance": DirectSource}, f: one(n)})
	case "sanset_powerflex_volume_sdc_limit_iops", "sanset_powerflex_volume_sdc_limit_mbs":
		sdc := m.pfFirstSDC()
		for _, v := range m.E.PFVols {
			l := qosPFLimit(v)
			if l <= 0 {
				continue
			}
			if name == "sanset_powerflex_volume_sdc_limit_mbs" {
				if h32(v.Name+"mb")%3 != 0 {
					continue
				}
				l = math.Max(200, math.Ceil(l*16/1024/100)*100) // 16 KB I/O, room on the MB/s axis
			}
			out = append(out, gen{labels: map[string]string{"system": v.System, "volume": v.Name, "pool": v.Pool, "sdc": orName(sdc[v.System+"/"+v.Name], "sdc-"+v.Name), "instance": v.System}, f: one(l)})
		}
	case "sanset_powerflex_sdc_limits":
		n := map[string]float64{}
		for _, v := range m.E.PFVols {
			if qosPFLimit(v) > 0 {
				n[v.System]++
			} else if _, ok := n[v.System]; !ok {
				n[v.System] = 0
			}
		}
		for s, c := range n {
			out = append(out, gen{labels: map[string]string{"system": s, "instance": s}, f: one(c)})
		}
	default:
		if strings.HasPrefix(name, "sanset_vast_") && strings.Contains(name, "qos") {
			return nil, true // the demo has no VAST
		}
		return nil, false
	}
	return out, true
}
