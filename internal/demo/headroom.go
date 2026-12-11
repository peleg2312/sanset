package demo

import (
	"math"
	"strings"
)

// ONTAP headroom (Harvest's HeadroomCPU and HeadroomAggr templates) for the
// demo (internal/api/netapp_pressure.go). Like the other ratios the API
// computes in PromQL, headroom used (current / optimal utilisation * 100),
// its daily EWMA and the latencies (µs / 1000) are answered already
// computed. Past the optimal point the latency bends up: at u times the
// optimal utilisation it is the optimal point's latency times 0.5 + 0.5 u³.
//
// Past their optimal point: node ntap-01-03 (the "node" case: a spike, its
// daily average is normal), the aggr2_* aggregates (the "aggr" case: past it
// all day) and an aggregate whose deep fault list holds "aggr-head" (the
// combined disks-busy case, cases_combo.go).

// naHeadOptLat: the latency at the optimal point, ms.
const naHeadOptLatCPU, naHeadOptLatAggr = 0.45, 0.8

func (m *Metrics) headroomSeries(name, q string) ([]gen, bool) {
	if !strings.HasPrefix(name, "headroom_") {
		return nil, false
	}
	e := m.E
	var out []gen
	add := func(l map[string]string, f func(t float64) float64) { out = append(out, gen{labels: l, f: f}) }
	// what a series answers: used % (now or daily), latency now or at the optimal point, confidence.
	kind := "used"
	switch {
	case strings.HasSuffix(name, "_ewma_daily"):
		kind = "daily"
	case strings.HasSuffix(name, "_current_latency"):
		kind = "lat"
	case strings.HasSuffix(name, "_optimal_point_latency"):
		kind = "opt"
	case strings.HasSuffix(name, "_confidence_factor"):
		kind = "conf"
	case strings.HasSuffix(name, "_optimal_point_utilization"):
		kind = "optu" // the demo's used % is already of the optimal point: current / 100 * 100
	case strings.HasSuffix(name, "_current_utilization"):
	default:
		return nil, true // other headroom counters: not read by SANset
	}
	val := func(used func(t float64) float64, daily func(t float64) float64, opt float64) func(t float64) float64 {
		return func(t float64) float64 {
			switch kind {
			case "daily":
				return daily(t)
			case "lat":
				u := used(t) / 100
				return opt * (0.5 + 0.5*u*u*u)
			case "opt":
				return opt
			case "conf":
				return 3
			case "optu":
				return 100
			}
			return used(t)
		}
	}
	lbl := func(l map[string]string) map[string]string {
		if kind == "daily" {
			l["metric"] = "utilization"
		}
		return l
	}
	if strings.HasPrefix(name, "headroom_cpu_") {
		seen := map[string]bool{}
		var nodes []string
		for _, n := range naNodes {
			seen[n] = true
			nodes = append(nodes, n)
		}
		for _, l := range e.NALuns {
			if l.Cluster == naCluster && !seen[l.Node] {
				seen[l.Node] = true
				nodes = append(nodes, l.Node)
			}
		}
		for _, n := range nodes {
			base := 45 + 15*frac(n)
			used := func(t float64) float64 {
				v := base * wobble(n, t)
				if n == "ntap-01-03" {
					v += 70 * m.ramp(t)
				}
				return v
			}
			daily := func(float64) float64 { return base } // the node case is a spike: normal all day
			add(lbl(map[string]string{"cluster": naCluster, "node": n}), val(used, daily, naHeadOptLatCPU))
		}
		return out, true
	}
	seen := map[string]bool{}
	for _, l := range e.NALuns {
		a, node := l.Aggr, l.Node
		if seen[l.Cluster+"/"+a] {
			continue
		}
		seen[l.Cluster+"/"+a] = true
		f := e.naDeepFault(l.Cluster, "", a)
		base := 40 + 20*frac(a)
		used := func(t float64) float64 {
			v := base * wobble(a, t)
			switch {
			case strings.HasPrefix(a, "aggr2_"):
				v += 75 * m.ramp(t)
			case naHas(f, "aggr-head"):
				v += 75 * m.rampOf("na/"+node+"/disks-busy", t)
			}
			return v
		}
		daily := func(t float64) float64 {
			if strings.HasPrefix(a, "aggr2_") { // the aggregate case: past it all day (a trend)
				return math.Max(base, 105+10*frac(a))
			}
			return base
		}
		add(lbl(map[string]string{"cluster": l.Cluster, "aggr": a, "node": node}), val(used, daily, naHeadOptLatAggr))
	}
	return out, true
}
