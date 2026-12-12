package demo

import (
	"cmp"
	"fmt"
	"math"
	"strings"
)

// Harvest's Volume perf object and QoS templates for the NetApp object pages
// (internal/api/obj_netapp.go): each volume's IOPS, bytes and latency are its
// LUNs' (naLunOps, naLunLat), so the volume, LUN and VM pages agree; fixed QoS
// policies sit on the throttle case's volume (at its max during the incident)
// and on one ordinary datastore volume in seven (with room to spare).

// naLunOps is an ONTAP LUN's IOPS at t: its usual load, grown by IOPSx in the
// incident, plus a noisy neighbour's extra, held at its QoS max once the policy bites.
func (m *Metrics) naLunOps(l NALun, t float64) float64 {
	ops := l.IOPS * wobble(l.LUN+"i", t)
	if l.IOPSx > 0 {
		ops *= 1 + (l.IOPSx-1)*m.ramp(t)
	}
	ops += m.naDeepVolOps(l.Volume, t)
	if l.QoSMax > 0 {
		if r := m.ramp(t); r > 0 {
			ops = math.Min(ops, l.QoSMax*(0.97+0.03*wobble(l.LUN+"q", t))+(1-r)*ops)
		}
	}
	return ops
}

// naLunLat is an ONTAP LUN's write latency at t, ms (the fake ignores the API's "/ 1000").
func (m *Metrics) naLunLat(l NALun, t float64) float64 {
	return l.Base*wobble(l.LUN, t) + l.Hot*m.ramp(t)
}

// naVolQoS is the fixed QoS policy of a volume: name and max IOPS ("" none).
func (m *Metrics) naVolQoS(v NAVol) (string, float64) {
	for _, l := range m.E.NALuns {
		if l.Volume == v.Volume && l.Cluster == v.Cluster && l.QoSMax > 0 {
			return "pg_" + strings.TrimPrefix(v.Volume, "vol_"), l.QoSMax
		}
	}
	if strings.HasPrefix(v.Volume, "vol_esx_ds_") && h32(v.Volume)%7 == 3 {
		var n float64
		for _, l := range m.E.NALuns {
			if l.Volume == v.Volume {
				n += l.IOPS
			}
		}
		return "pg_ds_gold", math.Ceil(n*3/1000) * 1000
	}
	return "", 0
}

func (m *Metrics) naObjSeries(name string) ([]gen, bool) {
	switch {
	case strings.HasPrefix(name, "volume_") && strings.HasSuffix(name, "_ops") && name != "volume_total_ops" ||
		strings.HasSuffix(name, "_latency") && strings.HasPrefix(name, "volume_") ||
		name == "volume_read_data" || name == "volume_write_data" || name == "volume_total_ops":
	case strings.HasPrefix(name, "qos_policy_fixed_") || name == "qos_workload_labels":
	default:
		return nil, false
	}
	e := m.E
	lunsOf := map[string][]NALun{}
	for _, l := range e.NALuns {
		k := l.Cluster + "/" + l.SVM + "/" + l.Volume
		lunsOf[k] = append(lunsOf[k], l)
	}
	var out []gen
	for _, v := range e.NAVols {
		v := v
		luns := lunsOf[v.Cluster+"/"+v.SVM+"/"+v.Volume]
		lb := map[string]string{"cluster": v.Cluster, "svm": v.SVM, "volume": v.Volume, "aggr": v.Aggr, "node": v.Node}
		if pg, max := m.naVolQoS(v); pg != "" {
			switch name {
			case "qos_workload_labels":
				out = append(out, gen{labels: map[string]string{"cluster": v.Cluster, "svm": v.SVM, "volume": v.Volume, "policy_group": pg, "workload": v.Volume + "-wid1"}, f: func(float64) float64 { return 1 }})
			case "qos_policy_fixed_labels":
				out = append(out, gen{labels: map[string]string{"cluster": v.Cluster, "svm": v.SVM, "policy_group": pg, "max_throughput": fmt.Sprintf("%.0fIOPS", max), "min_throughput": "0"}, f: func(float64) float64 { return 1 }})
			case "qos_policy_fixed_max_throughput_iops":
				out = append(out, gen{labels: map[string]string{"cluster": v.Cluster, "svm": v.SVM, "policy_group": pg}, f: func(float64) float64 { return max }})
			}
		}
		if strings.HasPrefix(name, "qos_") {
			continue
		}
		if v.Idle { // no I/O, but Harvest still reports it (the reclaim list reads a 0)
			out = append(out, gen{labels: lb, f: func(float64) float64 { return 0 }})
			continue
		}
		// One volume's numbers at t: read and write IOPS, bytes, latency.
		at := func(t float64) (rops, wops, lat float64) {
			if len(luns) == 0 {
				ops := (200 + 2000*frac(v.Volume)) * wobble(v.Volume+"i", t)
				ops += m.naDeepVolOps(v.Volume, t)
				return 0.6 * ops, 0.4 * ops, 0.4 + 0.8*frac(v.Volume+"l")*wobble(v.Volume, t)
			}
			var lw float64
			for _, l := range luns {
				o := m.naLunOps(l, t)
				rops += 0.6 * o
				wops += 0.4 * o
				lw += o * m.naLunLat(l, t)
			}
			if rops+wops > 0 {
				lat = lw / (rops + wops)
			}
			return
		}
		out = append(out, gen{labels: lb, f: func(t float64) float64 {
			r, w, lat := at(t)
			switch name {
			case "volume_total_ops":
				return r + w
			case "volume_read_ops":
				return r
			case "volume_write_ops":
				return w
			case "volume_other_ops":
				return 0.02 * (r + w)
			case "volume_read_data":
				return r * 16384
			case "volume_write_data":
				return w * 8192
			case "volume_avg_latency":
				return 0.8 * lat
			case "volume_write_latency":
				return lat
			case "volume_read_latency":
				return 0.6 * lat
			}
			return math.NaN()
		}})
	}
	// Trident FlexVols (OpenShift): a volume's I/O is its namespace's or LUN's
	// (WP8 F61: the volume page had no numbers).
	for _, n := range e.tridentVols() {
		if strings.HasPrefix(name, "qos_") {
			break
		}
		n := n
		lb := map[string]string{"cluster": n.Cluster, "svm": n.SVM, "volume": n.Volume, "aggr": n.Aggr(), "node": n.Node()}
		key := cmp.Or(n.Path, n.Volume)
		out = append(out, gen{labels: lb, f: func(t float64) float64 {
			ops := n.IOPS * wobble(key+"i", t)
			lat := n.Base*wobble(key, t) + n.Hot*m.ramp(t)
			switch name {
			case "volume_total_ops":
				return ops
			case "volume_read_ops":
				return 0.5 * ops
			case "volume_write_ops":
				return 0.5 * ops
			case "volume_other_ops":
				return 0.02 * ops
			case "volume_read_data":
				return 0.5 * ops * 16384
			case "volume_write_data":
				return 0.5 * ops * 8192
			case "volume_avg_latency", "volume_write_latency":
				return lat
			case "volume_read_latency":
				return 0.8 * lat
			}
			return math.NaN()
		}})
	}
	return out, true
}

// vmRise is a VM's IOPS multiplier at t: 1, or its IOPSx as the incident ramps
// (the batch VMs behind the noisy ONTAP volumes, cases.go).
func (m *Metrics) vmRise(v VMInfo, t float64) float64 {
	if v.IOPSx <= 0 {
		return 1
	}
	return 1 + (v.IOPSx-1)*m.ramp(t)
}
