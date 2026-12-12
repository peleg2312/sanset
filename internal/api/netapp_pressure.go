package api

// NetApp performance headroom and consistency points (docs/netapp-pressure.md).
//
// ONTAP measures, per node CPU and per aggregate, where it sits on its own
// latency/utilisation curve (Harvest's HeadroomCPU and HeadroomAggr
// templates, on by default in RestPerf and ZapiPerf; KeyPerf has none):
// current_utilization against optimal_point_utilization (the knee: past it,
// latency climbs fast for little more work) and current_latency against the
// latency at that point. ewma_daily{metric="utilization"} against
// ewma_daily{metric="optimal_point_utilization"} tells a spike from a trend.
// Consistency points come from Harvest's WAFL template:
// wafl_cp_count{metric=<CP type>} and wafl_total_cp_util. The same rules feed
// the VM diagnosis (diagnose_platforms.go, diagnose_ontap_deep.go), the
// estate-wide list (GET /api/netapp/pressure) and the NetApp health score.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Limits.
const (
	headLatWarn, headLatBad   = 100.0, 150.0 // latency, % of the latency at the optimal point
	headLatCalm               = 90.0         // under this the curve has not bent yet: past the optimal utilisation is a warning, not a cause
	naDeferWarn, naDeferBad   = 5.0, 20.0    // deferred back-to-back CPs, % of all CPs
	naNVFullShare             = 50.0         // NVLog-full CPs: at least this share of all CPs ...
	naNVFullX                 = 2.0          // ... at this many times their normal rate
	naCPTimeWarn, naCPTimeBad = 70.0, 90.0   // time in CPs (wafl_total_cp_util), %
	headConfLow               = 1.5          // optimal_point_confidence_factor under this: ONTAP is not sure of the knee (0-3)
)

// cpKind classifies a wafl_cp_count CP type label. RestPerf writes
// "back_to_back_CP", "deferred_back_to_back_CP", "full_NV_log_generated_CP",
// "wafl_timer_generated_CP"; ZapiPerf and StatPerf "back-to-back CP" or
// "back_to_back_cp". "" = not a CP type of its own ("back-to-back CP start"
// counts a CP already counted under its type; a "total").
func cpKind(label string) string {
	l := strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(label))
	switch {
	case l == "total" || strings.HasSuffix(l, "_start"):
		return ""
	case strings.Contains(l, "deferred_back_to_back"):
		return "deferred"
	case strings.Contains(l, "back_to_back"):
		return "b2b"
	case (strings.Contains(l, "nv_log") || strings.Contains(l, "nvlog")) && strings.Contains(l, "full"):
		return "nvlog"
	case strings.Contains(l, "timer"):
		return "timer"
	}
	return "other"
}

// cpMix: CPs per minute by kind on one node.
type cpMix struct {
	All, B2B, Deferred, NVLog, Timer, Other float64
	n                                       int
}

// cpMixOf adds the CP counts of keys "<pre><type>" in counts.
func cpMixOf(counts map[string]float64, pre string) cpMix {
	var m cpMix
	for k, v := range counts {
		t, ok := strings.CutPrefix(k, pre)
		if !ok || strings.Contains(t, "/") {
			continue
		}
		kind := cpKind(t)
		if kind == "" {
			continue
		}
		m.n++
		m.All += v
		switch kind {
		case "b2b":
			m.B2B += v
		case "deferred":
			m.Deferred += v
		case "nvlog":
			m.NVLog += v
		case "timer":
			m.Timer += v
		default:
			m.Other += v
		}
	}
	return m
}

// headCheck: headroom used (% of the optimal point), with the latency
// against the optimal point's (latPct) and the daily EWMA folded in. Past
// the optimal utilisation while the latency is still under the optimal
// point's is a warning: the curve has not bent yet.
func headCheck(label, what string, used, latPct, daily *float64) Check {
	c := limitCheck(label, "%", used, nil, headWarn, headBad)
	c.Note = "100% = the " + what + "'s optimal point, past which latency climbs fast"
	if c.State == "bad" && latPct != nil && *latPct < headLatCalm {
		c.State = "warn"
		c.Note = fmt.Sprintf("past the optimal utilisation, but latency is only %s of the optimal point's: the curve has not bent yet", pctText(latPct))
	}
	if t := headTrend(used, daily); t != "" {
		c.Note += "; " + t
	}
	return c
}

// headTrend: the daily EWMA against now: a spike or a trend.
func headTrend(used, daily *float64) string {
	if daily == nil {
		return ""
	}
	switch {
	case *daily >= headBad:
		return "past it on the daily average too (" + pctText(daily) + "): a trend, not a spike"
	case used != nil && *used >= headWarn && *daily < headWarn:
		return "daily average " + pctText(daily) + ": a spike, not the usual load"
	}
	return "daily average " + pctText(daily)
}

// headLatCheck: the latency now as a % of the latency at the optimal point
// (nil-label Check when either is not read).
func headLatCheck(label string, lat, opt *float64) Check {
	if lat == nil || opt == nil || *opt <= 0 {
		return Check{}
	}
	pct := 100 * *lat / *opt
	c := limitCheck(label, "%", &pct, nil, headLatWarn, headLatBad)
	c.Note = msText(lat) + " now, " + msText(opt) + " at the optimal point"
	return c
}

// latPctOf: latency as a % of the optimal point's, nil when unknown.
func latPctOf(lat, opt *float64) *float64 {
	if lat == nil || opt == nil || *opt <= 0 {
		return nil
	}
	v := 100 * *lat / *opt
	return &v
}

// nvFullCheck: NVLog-full CPs per minute against their normal. Bad when they
// are most CPs, at twice their normal rate or more, and the node spends most
// of its time in CPs: writes arrive faster than the CPs drain them.
func nvFullCheck(m cpMix, norm, cpUtil *float64) Check {
	now := m.NVLog
	c := Check{Label: "CPs started by a full NVLog", Unit: "CPs/min", Now: &now, Normal: norm, State: "ok"}
	share := 100 * m.NVLog / m.All
	grew := norm != nil && *norm > 0 && now >= naNVFullX**norm || norm == nil && share >= 80
	if m.All > 0 && share >= naNVFullShare && grew {
		c.State = "warn"
		c.Note = fmt.Sprintf("%.0f%% of CPs: NVLog half fills before the 10-second timer", share)
		if norm != nil && *norm > 0 {
			c.Note += ", " + ratioText(now / *norm) + " the usual rate: writes came in faster"
		}
		if cpUtil != nil && *cpUtil >= naCPTimeWarn {
			c.State = "bad"
			c.Note += fmt.Sprintf("; the node is in a CP %.0f%% of the time, so the next one waits", *cpUtil)
		}
	}
	return c
}

// cpTimeCheck: the share of time the node is in a CP, against its normal.
func cpTimeCheck(u, norm *float64) Check {
	c := limitCheck("Time in consistency points", "%", u, nil, naCPTimeWarn, naCPTimeBad)
	c.Normal = norm
	if c.State != "ok" {
		c.Note = "the node writes NVLog to disk almost all the time: little slack before CPs run back to back"
	}
	return c
}

// ---- The estate-wide list (GET /api/netapp/pressure) ----

// NAHead is one node's CPU or one aggregate's headroom.
type NAHead struct {
	Used     *float64 // % of the optimal point (100 = at it)
	Daily    *float64 // the daily EWMA, same scale
	LatMs    *float64 // latency now
	OptLatMs *float64 // latency at the optimal point
	LatPct   *float64 // LatMs as a % of OptLatMs
	Conf     *float64 // ONTAP's confidence in the optimal point, 0-3
	State    string   // ok | warn | bad | nodata
	Note     string
}

// NACP is one node's consistency points.
type NACP struct {
	PerMin                        float64  // CPs per minute, all types
	B2B, Deferred, NVLog, Timer   float64  // per minute
	B2BPct, DeferredPct, NVLogPct float64  // % of all CPs
	NVLogNormal                   *float64 // NVLog-full CPs per minute, 7-day median
	TimePct, TimeNormal           *float64 // time in CPs, %, and its 7-day median
	State                         string
	Problems                      []string
	b2bState, deferState, nvState string
	timeState                     string
}

// NANodePressure is one ONTAP node.
type NANodePressure struct {
	Cluster, Node string
	Head          NAHead
	CP            *NACP `json:",omitempty"`
	VMs           int   // VMs with a LUN owned by the node
	State         string
	Problems      []string
}

// NAAggrPressure is one ONTAP aggregate.
type NAAggrPressure struct {
	Cluster, Aggr, Node string
	Head                NAHead
	VMs                 int // VMs with a LUN on a volume of the aggregate
	State               string
	Problems            []string
}

type naPressureResp struct {
	Nodes     []NANodePressure // estate: only nodes with a problem; ?cluster=: every node read
	Aggrs     []NAAggrPressure
	NodesRead int // nodes with headroom or CP numbers
	AggrsRead int
	NodesBad  int
	AggrsBad  int
	NodesWarn int
	AggrsWarn int
	VMsBehind int // VMs on a node or aggregate with a problem (each once)
	NotRead   []string
	Errors    []string
	At        time.Time
	allNodes  []NANodePressure
	allAggrs  []NAAggrPressure
}

// naPressIn is what buildNAPressure reads, keyed cluster/node, cluster/aggr
// and cluster/node/<cp type>.
type naPressIn struct {
	cpuUsed, cpuDaily, cpuLat, cpuOpt, cpuConf      map[string]float64
	aggrUsed, aggrDaily, aggrLat, aggrOpt, aggrConf map[string]float64
	aggrNode                                        map[string]string // cluster/aggr -> node
	cp, cpNorm                                      map[string]float64
	cpUtil, cpUtilNorm                              map[string]float64
	nodeVMs, aggrVMs                                map[string][]int // VM indexes behind each node / aggregate
}

// naHeadOf builds one headroom entry.
func naHeadOf(what string, used, daily, lat, opt, conf *float64) NAHead {
	h := NAHead{Used: used, Daily: daily, LatMs: lat, OptLatMs: opt, LatPct: latPctOf(lat, opt), Conf: conf}
	c := headCheck("", what, used, h.LatPct, daily)
	h.State, h.Note = c.State, c.Note
	if conf != nil && *conf < headConfLow && h.State != "nodata" {
		h.Note += fmt.Sprintf("; ONTAP's confidence in this optimal point is low (%.1f of 3)", *conf)
	}
	return h
}

// naCPOf builds one node's CP entry, nil when nothing is read.
func naCPOf(in naPressIn, nk string) *NACP {
	m := cpMixOf(in.cp, nk+"/")
	u := ptr(in.cpUtil, nk)
	if m.n == 0 && u == nil {
		return nil
	}
	x := &NACP{PerMin: m.All, B2B: m.B2B, Deferred: m.Deferred, NVLog: m.NVLog, Timer: m.Timer, TimePct: u, TimeNormal: ptr(in.cpUtilNorm, nk), State: "ok"}
	var nvNorm *float64
	if v, ok := naCPNormNV(in.cpNorm, nk); ok {
		nvNorm = &v
	}
	x.NVLogNormal = nvNorm
	if m.All > 0 {
		x.B2BPct, x.DeferredPct, x.NVLogPct = 100*m.B2B/m.All, 100*m.Deferred/m.All, 100*m.NVLog/m.All
		b := limitCheck("", "%", &x.B2BPct, nil, naB2BWarn, naB2BBad)
		x.b2bState = b.State
		if b.State != "ok" {
			x.Problems = append(x.Problems, fmt.Sprintf("back-to-back CPs %.0f%% of CPs: writes wait for the disks", x.B2BPct))
		}
		d := limitCheck("", "%", &x.DeferredPct, nil, naDeferWarn, naDeferBad)
		x.deferState = d.State
		if d.State != "ok" {
			x.Problems = append(x.Problems, fmt.Sprintf("deferred back-to-back CPs %.0f%% of CPs: a step before writes wait", x.DeferredPct))
		}
		nv := nvFullCheck(m, nvNorm, u)
		x.nvState = nv.State
		if nv.State != "ok" {
			x.Problems = append(x.Problems, "NVLog-full CPs: "+nv.Note)
		}
	}
	if u != nil {
		t := cpTimeCheck(u, x.TimeNormal)
		if t.State != "ok" && x.TimeNormal != nil && *u <= 1.2**x.TimeNormal {
			t.State = "ok" // as high as its normal: this node always runs long CPs
		}
		x.timeState = t.State
		if t.State != "ok" {
			x.Problems = append(x.Problems, fmt.Sprintf("in a CP %.0f%% of the time", *u))
		}
	}
	x.State = worstOf(x.b2bState, x.deferState, x.nvState, x.timeState)
	return x
}

// naCPNormNV: the normal NVLog-full CPs per minute of node nk.
func naCPNormNV(norm map[string]float64, nk string) (float64, bool) {
	var s float64
	ok := false
	for k, v := range norm {
		if t, hit := strings.CutPrefix(k, nk+"/"); hit && !strings.Contains(t, "/") && cpKind(t) == "nvlog" {
			s += v
			ok = true
		}
	}
	return s, ok
}

func worstOf(states ...string) string {
	rank := map[string]int{"bad": 3, "warn": 2, "ok": 1}
	w := "ok"
	for _, s := range states {
		if rank[s] > rank[w] {
			w = s
		}
	}
	return w
}

// buildNAPressure: every node and aggregate read, with its state. Pure, for tests.
func buildNAPressure(in naPressIn) *naPressureResp {
	out := &naPressureResp{At: time.Now()}
	nodes := map[string]bool{}
	for _, m := range []map[string]float64{in.cpuUsed, in.cpuLat, in.cpUtil} {
		for k := range m {
			nodes[k] = true
		}
	}
	for k := range in.cp {
		if i := strings.LastIndex(k, "/"); i > 0 {
			nodes[k[:i]] = true
		}
	}
	behind := map[int]bool{}
	for nk := range nodes {
		cl, n, _ := strings.Cut(nk, "/")
		x := NANodePressure{Cluster: cl, Node: n, VMs: len(in.nodeVMs[nk])}
		x.Head = naHeadOf("node", ptr(in.cpuUsed, nk), ptr(in.cpuDaily, nk), ptr(in.cpuLat, nk), ptr(in.cpuOpt, nk), ptr(in.cpuConf, nk))
		x.CP = naCPOf(in, nk)
		x.State = worstOf(x.Head.State)
		if x.Head.State == "bad" || x.Head.State == "warn" {
			x.Problems = append(x.Problems, "CPU headroom "+pctText(x.Head.Used)+" of its optimal point (15-min avg)")
		}
		if x.CP != nil {
			x.State = worstOf(x.State, x.CP.State)
			x.Problems = append(x.Problems, x.CP.Problems...)
		}
		out.allNodes = append(out.allNodes, x)
		switch x.State {
		case "bad":
			out.NodesBad++
		case "warn":
			out.NodesWarn++
		}
		if x.State == "bad" {
			for _, v := range in.nodeVMs[nk] {
				behind[v] = true
			}
		}
	}
	aggrs := map[string]bool{}
	for _, m := range []map[string]float64{in.aggrUsed, in.aggrLat} {
		for k := range m {
			aggrs[k] = true
		}
	}
	for ak := range aggrs {
		cl, a, _ := strings.Cut(ak, "/")
		x := NAAggrPressure{Cluster: cl, Aggr: a, Node: in.aggrNode[ak], VMs: len(in.aggrVMs[ak])}
		x.Head = naHeadOf("aggregate", ptr(in.aggrUsed, ak), ptr(in.aggrDaily, ak), ptr(in.aggrLat, ak), ptr(in.aggrOpt, ak), ptr(in.aggrConf, ak))
		x.State = worstOf(x.Head.State)
		if x.State != "ok" {
			// "aggregate headroom", not "disks" (UX audit F104): ONTAP's
			// headroom also weighs latency, so it can pass its optimal point
			// while the disks read normal busy on the aggregate's page.
			x.Problems = append(x.Problems, "aggregate headroom "+pctText(x.Head.Used)+" of its optimal point (15-min avg)")
		}
		out.allAggrs = append(out.allAggrs, x)
		switch x.State {
		case "bad":
			out.AggrsBad++
		case "warn":
			out.AggrsWarn++
		}
		if x.State == "bad" {
			for _, v := range in.aggrVMs[ak] {
				behind[v] = true
			}
		}
	}
	out.NodesRead, out.AggrsRead, out.VMsBehind = len(out.allNodes), len(out.allAggrs), len(behind)
	rank := map[string]int{"bad": 0, "warn": 1, "ok": 2, "nodata": 3}
	sort.Slice(out.allNodes, func(i, j int) bool {
		a, b := out.allNodes[i], out.allNodes[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		if deref(a.Head.Used) != deref(b.Head.Used) {
			return deref(a.Head.Used) > deref(b.Head.Used)
		}
		return a.Cluster+"/"+a.Node < b.Cluster+"/"+b.Node
	})
	sort.Slice(out.allAggrs, func(i, j int) bool {
		a, b := out.allAggrs[i], out.allAggrs[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		if deref(a.Head.Used) != deref(b.Head.Used) {
			return deref(a.Head.Used) > deref(b.Head.Used)
		}
		return a.Cluster+"/"+a.Aggr < b.Cluster+"/"+b.Aggr
	})
	if len(in.cpuUsed) == 0 && len(in.aggrUsed) == 0 {
		out.NotRead = append(out.NotRead, "Headroom: no headroom_cpu_* or headroom_aggr_* series (Harvest's HeadroomCPU/HeadroomAggr templates, RestPerf or ZapiPerf; KeyPerf has none; or the ontap-rest source on ONTAP 9.11+).")
	}
	if len(in.cp) == 0 {
		out.NotRead = append(out.NotRead, "Consistency points: no wafl_cp_count series (Harvest's WAFL template, RestPerf or ZapiPerf).")
	}
	return out
}

// view: the estate's problems only, or one cluster's every node and aggregate.
func (p *naPressureResp) view(cluster string) *naPressureResp {
	v := *p
	v.Nodes, v.Aggrs = nil, nil
	for _, n := range p.allNodes {
		if cluster == "" && (n.State == "bad" || n.State == "warn") || cluster != "" && n.Cluster == cluster {
			v.Nodes = append(v.Nodes, n)
		}
	}
	for _, a := range p.allAggrs {
		if cluster == "" && (a.State == "bad" || a.State == "warn") || cluster != "" && a.Cluster == cluster {
			v.Aggrs = append(v.Aggrs, a)
		}
	}
	return &v
}

// naPressureQueries reads the numbers: 14 instant reads over every node and
// aggregate, each one series per node or aggregate (CP counts: one per CP
// type, about 15 per node). The medians are 7-day ones.
func (s *Server) naPressureQueries(ctx context.Context, in *naPressIn) []string {
	nk := func(l map[string]string) string { return naKeyStr(l["cluster"], l["node"]) }
	ak := func(l map[string]string) string { return naKeyStr(l["cluster"], l["aggr"]) }
	mk := func(l map[string]string) string { return naKeyStr(l["cluster"], l["node"], l["metric"]) }
	var nodeOfAggr map[string]float64
	type job struct {
		what, q string
		key     func(map[string]string) string
		dst     *map[string]float64
	}
	jobs := []job{
		{"node headroom", naHeadUsedQ("cpu", "node", ""), nk, &in.cpuUsed},
		{"node headroom trend", naHeadDailyQ("cpu", "node", ""), nk, &in.cpuDaily},
		{"node latency", naHeadLatQ("cpu", "node", "current_latency", ""), nk, &in.cpuLat},
		{"node optimal-point latency", naHeadLatQ("cpu", "node", "optimal_point_latency", ""), nk, &in.cpuOpt},
		{"node optimal-point confidence", "max by (cluster, node) (avg_over_time(headroom_cpu_optimal_point_confidence_factor[1h]))", nk, &in.cpuConf},
		{"aggregate headroom", naHeadUsedQ("aggr", "aggr", ""), ak, &in.aggrUsed},
		{"aggregate headroom trend", naHeadDailyQ("aggr", "aggr", ""), ak, &in.aggrDaily},
		{"aggregate latency", naHeadLatQ("aggr", "aggr", "current_latency", ""), ak, &in.aggrLat},
		{"aggregate optimal-point latency", naHeadLatQ("aggr", "aggr", "optimal_point_latency", ""), ak, &in.aggrOpt},
		{"aggregate optimal-point confidence", "max by (cluster, aggr, node) (avg_over_time(headroom_aggr_optimal_point_confidence_factor[1h]))",
			func(l map[string]string) string { return naKeyStr(l["cluster"], l["aggr"], l["node"]) }, &nodeOfAggr},
		{"CPs by type", "max by (cluster, node, metric) (avg_over_time(wafl_cp_count[15m]))", mk, &in.cp},
		{"CPs by type, normal", `max by (cluster, node, metric) (quantile_over_time(0.5, wafl_cp_count{metric=~"(?i).*(nv.?log|nv_log).*full.*|.*full.*nv.?log.*"}[7d]))`, mk, &in.cpNorm},
		{"time in CPs", "max by (cluster, node) (avg_over_time(wafl_total_cp_util[15m]))", nk, &in.cpUtil},
		{"time in CPs, normal", "max by (cluster, node) (quantile_over_time(0.5, wafl_total_cp_util[7d]))", nk, &in.cpUtilNorm},
	}
	errs := make([]error, len(jobs))
	fns := make([]func(), len(jobs))
	for i, j := range jobs {
		fns[i] = func() { *j.dst, errs[i] = s.instant(ctx, j.q, j.key) }
	}
	parallel(fns...)
	var out []string
	for i, e := range errs {
		if e != nil {
			out = append(out, jobs[i].what+": "+e.Error())
		}
	}
	// The confidence read carries the aggregate's node: keep both.
	in.aggrConf, in.aggrNode = map[string]float64{}, map[string]string{}
	for k, v := range nodeOfAggr {
		i := strings.LastIndex(k, "/")
		in.aggrConf[k[:i]] = v
		in.aggrNode[k[:i]] = k[i+1:]
	}
	return out
}

// naHeadUsedQ: headroom used, % of the optimal point, 15-minute average.
// fam is cpu or aggr, by its key label, sel an extra matcher list ("" or
// `{cluster=~"..",node=~".."}`).
func naHeadUsedQ(fam, by, sel string) string {
	return fmt.Sprintf("max by (cluster, %s) (avg_over_time(headroom_%s_current_utilization%s[15m]) / avg_over_time(headroom_%s_optimal_point_utilization%s[15m])) * 100", by, fam, sel, fam, sel)
}

// naHeadDailyQ: the daily EWMA of utilisation against the daily EWMA of the
// optimal point's, %.
func naHeadDailyQ(fam, by, sel string) string {
	m := func(metric string) string {
		in := `metric="` + metric + `"`
		if sel != "" {
			in = strings.TrimSuffix(strings.TrimPrefix(sel, "{"), "}") + "," + in
		}
		return fmt.Sprintf("max by (cluster, %s) (last_over_time(headroom_%s_ewma_daily{%s}[1h]))", by, fam, in)
	}
	return m("utilization") + " / " + m("optimal_point_utilization") + " * 100"
}

// naHeadLatQ: a headroom latency (current_latency, optimal_point_latency) in ms.
func naHeadLatQ(fam, by, counter, sel string) string {
	return fmt.Sprintf("max by (cluster, %s) (avg_over_time(headroom_%s_%s%s[15m])) / 1000", by, fam, counter, sel)
}

// naPressureVMs: VM indexes behind each node (cluster/node) and aggregate (cluster/aggr).
func naPressureVMs(dm *topology.DeviceMap) (byNode, byAggr map[string][]int) {
	byNode, byAggr = map[string][]int{}, map[string][]int{}
	for i, v := range dm.VMs {
		seenN, seenA := map[string]bool{}, map[string]bool{}
		for _, li := range v.LUNs {
			l := dm.LUNs[li]
			if l.NACluster == "" {
				continue
			}
			if l.NANode != "" && !seenN[l.NANode] {
				seenN[l.NANode] = true
				k := naKeyStr(l.NACluster, l.NANode)
				byNode[k] = append(byNode[k], i)
			}
			for _, a := range topology.SplitAggrs(l.NAAggr) {
				if a != "" && !seenA[a] {
					seenA[a] = true
					k := naKeyStr(l.NACluster, a)
					byAggr[k] = append(byAggr[k], i)
				}
			}
		}
	}
	return byNode, byAggr
}

// loadNAPressure reads and builds the estate's answer.
func (s *Server) loadNAPressure(ctx context.Context, t *topology.Snapshot) (*naPressureResp, error) {
	var in naPressIn
	errs := s.naPressureQueries(ctx, &in)
	if dm, err := t.DeviceMap(ctx); err == nil {
		in.nodeVMs, in.aggrVMs = naPressureVMs(dm)
	} else {
		errs = append(errs, "VMs behind each node: "+err.Error())
	}
	out := buildNAPressure(in)
	out.Errors = errs
	return out, nil
}

// naPressure answers GET /api/netapp/pressure[?cluster=]: without a cluster,
// the nodes and aggregates with a problem across the estate; with one, every
// node and aggregate of that cluster.
func (s *Server) naPressure(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeJSON(w, &naPressureResp{NotRead: []string{"metrics store not configured"}, At: time.Now()})
		return
	}
	v, err := s.naPressureAll()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, v.view(r.URL.Query().Get("cluster")))
}

// naPressureAll is the cached estate answer (the health score reads it too).
func (s *Server) naPressureAll() (*naPressureResp, error) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	t := ref.Snap
	return s.naPressCache.get("all", held(s.Snaps, t, func() (*naPressureResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadNAPressure(ctx, t)
	}))
}

// naPressureDeductions: the health score's NetApp performance issues, one
// per cluster and kind (headroom, CPs), from the estate answer.
func naPressureDeductions(p *naPressureResp, add func(kind, name string, d HealthDeduction)) {
	if p == nil {
		return
	}
	type agg struct {
		n, bad    int
		worstNote string // the first noted: the lists are worst first
	}
	head, cp := map[string]*agg{}, map[string]*agg{}
	note := func(m map[string]*agg, cl, state, what string) {
		a := m[cl]
		if a == nil {
			a = &agg{}
			m[cl] = a
		}
		a.n++
		if state == "bad" {
			a.bad++
		}
		if a.n == 1 {
			a.worstNote = what
		}
	}
	for _, n := range p.allNodes {
		if n.Head.State == "bad" || n.Head.State == "warn" {
			note(head, n.Cluster, n.Head.State, fmt.Sprintf("node %s CPU headroom %s of its optimal point (15-min avg)", n.Node, pctText(n.Head.Used)))
		}
		if n.CP != nil && n.CP.State != "ok" {
			note(cp, n.Cluster, n.CP.State, "node "+n.Node+": "+strings.Join(n.CP.Problems, "; "))
		}
	}
	for _, a := range p.allAggrs {
		if a.Head.State == "bad" || a.Head.State == "warn" {
			note(head, a.Cluster, a.Head.State, fmt.Sprintf("aggregate %s headroom %s of its optimal point (15-min avg)", a.Aggr, pctText(a.Head.Used)))
		}
	}
	link := func(cl string) string { return "/arrays/" + url.PathEscape(cl) }
	for cl, a := range head {
		sev := "warn"
		if a.bad > 0 {
			sev = "crit"
		}
		add(hkNetApp, cl, HealthDeduction{Category: catPerf, Severity: sev, Rule: "na_headroom", Title: naObjWord(a.n) + " past or near the optimal point",
			Detail: a.worstNote, Link: link(cl)})
	}
	for cl, a := range cp {
		sev := "warn"
		if a.bad > 0 {
			sev = "crit"
		}
		add(hkNetApp, cl, HealthDeduction{Category: catPerf, Severity: sev, Rule: "na_cp", Title: nWord(a.n, "node") + " with consistency point trouble",
			Detail: a.worstNote, Link: link(cl)})
	}
}

// naObjWord: "1 node or aggregate", "3 nodes or aggregates".
func naObjWord(n int) string {
	if n == 1 {
		return "1 node or aggregate"
	}
	return fmt.Sprintf("%d nodes or aggregates", n)
}

// naAggrHead: the aggregate headroom check past its limit with the highest
// value in the na-node step (its latency checks start "Latency of aggregate").
func naAggrHead(find func(k, label string, states ...string) (*DiagItem, *Check)) (*DiagItem, *Check) {
	return find("na-node", "Aggregate", "bad")
}

// naHeadLatWords: ", and its latency is 1.2 ms against 0.4 ms at that point" from a latency check.
func naHeadLatWords(c *Check) string {
	if c == nil || c.Now == nil {
		return ""
	}
	now, at, ok := strings.Cut(c.Note, " now, ")
	if !ok {
		return ""
	}
	return fmt.Sprintf(", and its latency is %s against %s at that point (%s)", now, strings.TrimSuffix(at, " at the optimal point"), pctText(c.Now))
}

// naHeadTrendWords: the daily-average sentence from a headroom check's note.
func naHeadTrendWords(c *Check) string {
	_, t, ok := strings.Cut(c.Note, "; ")
	if !ok || t == "" {
		return ""
	}
	return " " + strings.ToUpper(t[:1]) + t[1:] + "."
}
