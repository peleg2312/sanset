package sim

import "sort"

// ONTAP performance headroom (Harvest's HeadroomCPU and HeadroomAggr
// templates, internal/api/netapp_pressure.go). The Harvest fake serves these
// series and the ontap-rest fake builds its headroom_cpu and
// headroom_aggregate counter tables from them (ontaprest.go), so both
// collectors see the same numbers. Names (conf/restperf/9.12.0/
// resource_headroom_*.yaml): headroom_cpu_* {node}, headroom_aggr_*
// {aggr, disk_type, node} (the Headroom plugin splits DISK_SSD_<aggr>_<uuid>):
// current_utilization, current_latency (µs), optimal_point_utilization,
// optimal_point_latency (µs), optimal_point_confidence_factor (0-3) and
// ewma_hourly / ewma_daily {metric=utilization, optimal_point_utilization,
// latency, optimal_point_latency}.
const (
	FaultONTAPHeadNode = "ontap-headroom-node" // ntap-01-01's CPU at ~140% of its optimal point (a spike: daily average normal)
	FaultONTAPHeadAggr = "ontap-headroom-aggr" // aggr1_01 at ~130% of its optimal point, all day (a trend)
)

func init() { FaultModes = append(FaultModes, FaultONTAPHeadNode, FaultONTAPHeadAggr) }

// headCurve: latency at u times the optimal utilisation, as a multiple of
// the optimal point's latency: flat under the knee, bending up past it.
func headCurve(u float64) float64 { return 0.5 + 0.5*u*u*u }

// headroomLines writes one node's CPU or one aggregate's headroom (fam cpu
// or aggr): utilisation now (cur) and at the optimal point (opt), %, the
// optimal point's latency in µs, and the daily EWMA of utilisation.
func headroomLines(line func(string, map[string]string, float64), fam string, l map[string]string, cur, opt, optLat, daily float64) {
	p := "headroom_" + fam + "_"
	lat := optLat * headCurve(cur/opt)
	line(p+"current_utilization", l, cur)
	line(p+"optimal_point_utilization", l, opt)
	line(p+"current_latency", l, lat)
	line(p+"optimal_point_latency", l, optLat)
	line(p+"optimal_point_confidence_factor", l, 3)
	for name, v := range map[string][2]float64{"ewma_hourly": {cur, lat}, "ewma_daily": {daily, optLat * headCurve(daily/opt)}} {
		ml := func(m string) map[string]string {
			x := map[string]string{"metric": m}
			for k, v := range l {
				x[k] = v
			}
			return x
		}
		line(p+name, ml("utilization"), v[0])
		line(p+name, ml("optimal_point_utilization"), opt)
		line(p+name, ml("latency"), v[1])
		line(p+name, ml("optimal_point_latency"), optLat)
	}
}

// ontapHeadroomPerf writes the headroom of cluster idx's nodes and
// aggregates. Aggregates are past their optimal point on a bad day too
// (badday.go hotAggr).
func (e *Estate) ontapHeadroomPerf(idx int, vols []SimVol, now int64, line func(string, map[string]string, float64)) {
	if len(vols) == 0 {
		return
	}
	t := now / 300
	cl := vols[0].Cluster
	on := func(f string) bool { return idx == 0 && e.Fault(f) }
	nodes, aggrs := map[string]bool{}, map[string]string{}
	for _, v := range vols {
		nodes[v.Node] = true
		aggrs[v.Aggr] = v.Node
	}
	ns := make([]string, 0, len(nodes))
	for n := range nodes {
		ns = append(ns, n)
	}
	sort.Strings(ns)
	for _, n := range ns {
		opt := 62 + 8*noise(cl+n+"hopt", 0) // the knee moves little: ONTAP learns it over weeks
		cur := 25 + 15*noise(cl+n+"hcpu", t)
		daily := 30 + 5*noise(cl+n+"hcpud", t/288)
		if n == cl+"-01" && on(FaultONTAPHeadNode) {
			cur = opt * (1.35 + 0.1*noise(cl+n+"hcpu", t))
		}
		if on(FaultNetAppHealth) && (n == cl+"-03" || n == cl+"-04") { // the HA pair that cannot carry a takeover (harvest_health.go)
			cur = opt * (0.62 + 0.05*noise(cl+n+"hcpu", t))
		}
		headroomLines(line, "cpu", map[string]string{"datacenter": "sim", "cluster": cl, "node": n}, cur, opt, 350+100*noise(cl+n+"hlat", 0), daily)
	}
	as := make([]string, 0, len(aggrs))
	for a := range aggrs {
		as = append(as, a)
	}
	sort.Strings(as)
	for _, a := range as {
		n := aggrs[a]
		opt := 80.0
		cur := 30 + 30*noise(a+cl, t)
		daily := 35 + 10*noise(a+cl+"d", t/288)
		if e.hotAggr(cl, a) {
			cur = 95 + 20*noise(a+cl, t)
		}
		if a == "aggr1_01" && on(FaultONTAPHeadAggr) {
			cur, daily = opt*(1.25+0.1*noise(a+cl, t)), opt*1.15
		}
		headroomLines(line, "aggr", map[string]string{"datacenter": "sim", "cluster": cl, "node": n, "aggr": a, "disk_type": "SSD"}, cur, opt, 700+300*noise(cl+a+"hlat", 0), daily)
	}
}
