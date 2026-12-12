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
		return math.Ceil(v.IOPS*1.08/10) * 10 // at the limit: the VM's IOPS swing up to it
	case h%40 == 3:
		return math.Max(500, math.Ceil(v.IOPS*3/500)*500)
	}
	return 0
}

// qosPFLimit is the IOPS limit on a PowerFlex volume's first host (0 = none):
// one volume in 12, one in 400 at it.
func qosPFLimit(v PFVolInfo) float64 {
	if v.IOPS <= 0 {
		return 0
	}
	switch h := h32(v.System + "/" + v.Name + "qos"); {
	case h%400 == 5:
		return math.Ceil(v.IOPS*1.1/10) * 10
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

// qosDay is the QoS planner's view of one demo VM on the day ending at t:
// held = the level it held that day (its usual day high); max = its busiest
// 20-second sample; at = when (unix seconds); p95 = the day's 95th
// percentile of 5-minute IOPS; lat = its worst 5-minute latency (ms) and
// latUsual its 95th percentile. VMs outside the diagnosis cases get one of:
// a sustained far-out day (1 in 25, left out of the need), a lone spike (1 in
// 23, a one-off peak), frequent bursts over the usual (1 in 41), a lasting
// rise (1 in 31) or drop (1 in 97), a routine job at the same time each day
// (1 in 19; half of them big), or a few high-latency days (1 in 37).
type qosDay struct{ held, max, at, p95, lat, latUsual float64 }

func (m *Metrics) qosDay(v VMInfo, t, now float64) qosDay {
	return m.qosDayH(v, fnvStr(fnvOff, v.Name), t, now)
}

// qosDayH is qosDay with the VM's name hashed already (nh = fnvStr(fnvOff,
// v.Name)): the planner's reads ask it for every VM and day, so each series
// hashes the name once instead of ~10 times per point (same numbers).
func (m *Metrics) qosDayH(v VMInfo, nh uint32, t, now float64) qosDay {
	day := int((now - t + 3600) / 86400) // 0 = the last day
	ds := dayStr(day)
	frac3 := func(_, b, c string) float64 { return fracN(nh, b, c) }
	base := v.IOPS * (1.6 + 0.7*frac3(v.Name, "dh", ds))
	d := qosDay{held: base, latUsual: 1 + 3*frac3(v.Name, "lat", "")}
	d.max = base * (1.05 + 0.25*frac3(v.Name, "mx", ds))
	start := math.Ceil(t/86400)*86400 - 86400 // the UTC day the point covers
	d.at = start + 86400*frac3(v.Name, "at", ds)
	d.lat = d.latUsual * (1.2 + 0.4*frac3(v.Name, "lt", ds))
	shift := 1.0
	if v.Hot == 0 && v.IOPSx == 0 {
		h := fnvStr(nh, "plan") // h32(v.Name+"plan") without the string
		switch {
		case h%25 == 3 && day == int(h/25%26)+1:
			d.held *= 4
			d.max *= 4
		case h%23 == 4 && day == int(h/23%20)+2:
			d.max = base * 5 // under a minute: the held level does not move
		case h%41 == 6 && frac3(v.Name, "burst", ds) < 0.45:
			d.max = base * 2.4
		case h%31 == 5 && day < int(h/31%10)+3:
			shift = 2.3
		case h%97 == 9 && day < int(h/97%8)+3:
			shift = 0.4
		case h%19 == 8:
			if frac3(v.Name, "run", ds) < 0.85 {
				mod := 60*(1+int(h/19%5)) + int(h/95%20) // 01:00-05:20
				d.at = start + float64(60*(mod+int(6*frac3(v.Name, "jit", ds))))
				if h%2 == 0 {
					d.max = base * 2.6 // a big backup
				}
			}
		}
		if h%37 == 2 && (day == int(h/37%12)+1 || day == int(h/37%12)+4) {
			d.lat = math.Max(25, 5*d.latUsual)
		}
	}
	d.held *= shift
	d.max *= shift
	d.p95 = base * shift * 0.45
	return d
}

// frac3 is frac(a+b+c) without building the string: qosDay runs for every
// VM and day of each of the planner's 16 reads (17M calls at full scale), and
// the browser demo answers them on one thread.
func frac3(a, b, c string) float64 {
	return float64(fnvStr(fnvStr(fnvStr(fnvOff, a), b), c)%10000) / 10000
}

// fracN is frac3 with a hashed already: fnvStr(fnvOff, a).
func fracN(ha uint32, b, c string) float64 {
	return float64(fnvStr(fnvStr(ha, b), c)%10000) / 10000
}

// dayStrs are strconv.Itoa(0..63), so qosDay builds no string per point.
var dayStrs = func() (out [64]string) {
	for i := range out {
		out[i] = strconv.Itoa(i)
	}
	return
}()

func dayStr(d int) string {
	if d >= 0 && d < len(dayStrs) {
		return dayStrs[d]
	}
	return strconv.Itoa(d)
}

const fnvOff uint32 = 2166136261

// fnvStr continues an FNV-1a hash (h32) over s.
func fnvStr(h uint32, s string) uint32 {
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

func (m *Metrics) qosSeries(name, q string) ([]gen, bool) {
	one := func(v float64) func(float64) float64 { return func(float64) float64 { return v } }
	now := m.now() // once per read: qosDay runs for every VM and day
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
		pick := func(d qosDay) float64 { return share * kb * d.held } // quantile_over_time: the held level
		switch {
		case strings.Contains(q, "tmax_over_time"):
			pick = func(d qosDay) float64 { return d.at }
		case strings.Contains(q, "max_over_time("):
			pick = func(d qosDay) float64 { return share * kb * d.max }
		}
		for _, v := range m.E.VMs {
			v, nh := v, fnvStr(fnvOff, v.Name)
			out = append(out, gen{labels: map[string]string{"vm": v.Name, "vc": v.VC, "instance": m.sourceOf(v.VC)}, f: func(t float64) float64 { return pick(m.qosDayH(v, nh, t, now)) }})
		}
	case "sanset_vm_read_iops", "sanset_vm_write_iops", "sanset_vm_read_latency_ms", "sanset_vm_write_latency_ms":
		lat := strings.Contains(name, "latency")
		switch {
		case !lat && strings.Contains(q, "quantile_over_time(0.95") && strings.Contains(q, "[1d]"):
		case lat && strings.Contains(q, "max_over_time(") && strings.Contains(q, "[1d]"):
		case lat && strings.Contains(q, "quantile_over_time(0.95") && strings.Contains(q, "[720h]"): // the QoS planner's 30-day usual latency
		default:
			return nil, false
		}
		share := 0.6
		if strings.Contains(name, "_read_") {
			share = 0.4
		}
		for _, v := range m.E.VMs {
			v, nh := v, fnvStr(fnvOff, v.Name)
			f := func(t float64) float64 { return share * m.qosDayH(v, nh, t, now).p95 }
			if lat {
				usual := strings.Contains(q, "[720h]")
				f = func(t float64) float64 {
					d := m.qosDayH(v, nh, t, now)
					if usual {
						return d.latUsual
					}
					return d.lat
				}
			}
			out = append(out, gen{labels: map[string]string{"vm": v.Name, "vc": v.VC, "instance": m.sourceOf(v.VC)}, f: f})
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
