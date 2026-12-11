package api

// Slow decay report (docs/decay.md). Alerts and the seasonal anomaly
// (anomaly.go) catch sudden change; nothing caught creep: a storage group
// 10% slower each week is never "off normal", because its normal moves
// with it. This report compares each object with ITSELF over 5 weekly
// windows: this week against 4 weeks ago, and the trend in between.
//
//   - One range read per series family: start = 4 weeks ago, step = 1 week,
//     each point a [1w] window (p95 for latency and busy, the average for
//     IOPS and I/O size, the increase for error counters). Pools: the used
//     share at 6 weekly points, so 5 weekly growths. About 19 reads, once an
//     hour (decayTTL), at most metricsParallel at a time, through the same
//     query slots as every page.
//   - A row is "worse" when now - then >= MinAbs AND now / max(then, Floor)
//     >= MinRel AND at least decayMinUp of the 4 week-to-week steps went
//     up (one bad week is the anomaly page's job). Ranked by the ratio.
//   - Storage groups and FE ports: only the top movers (decayTop each).

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/logx"
)

const (
	decayWeeks   = 5                  // weekly points per row
	decayWeek    = 7 * 24 * time.Hour // one window
	decayTTL     = time.Hour          // the report is weekly: one compute an hour per replica
	decayTimeout = 2 * time.Minute    // all reads together
	decayTop     = 20                 // rows kept per measure of the many-object kinds (top movers)
	decayMinUp   = 2                  // of the 4 week-to-week steps, at least this many up
)

// decayMeasure is one thing that can slowly get worse, for one kind of object.
type decayMeasure struct {
	ID, Kind, KindLabel, Measure, Unit string
	// Thresholds: change >= MinAbs, now / max(then, Floor) >= MinRel.
	MinAbs, MinRel, Floor float64
	Top                   int  // keep at most this many rows (0: all)
	Growth                bool // build gives levels (decayWeeks+1 points); the row shows weekly growth
	Reads                 []string
	build                 func(d *decayData) map[decayKey][]float64
}

type decayKey struct{ System, Object string }

// decayData is the answers of the reads, by read id.
type decayData struct {
	ser          map[string][]Series
	start        float64 // unix seconds of the first point of a weekly read
	levelStart   float64 // the first point of a level read (one week earlier)
	hostCl, vmCl map[string]string
	hasHostCl    bool
	errs         []string
}

// Weekly reads. "[1w]" marks them (the demo answers a [1w] window with the
// whole week, not one instant). Levels ([1d]) are read at decayWeeks+1 points.
var decayReads = map[string]string{
	"srp":    "max by (array) (quantile_over_time(0.95, sanset_powermax_srp_response_time[1w]))",
	"sg":     "max by (array, id) (quantile_over_time(0.95, sanset_powermax_storage_group_write_response_time[1w]))",
	"sgio":   "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios[1w]))",
	"sgmb":   "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_mbs[1w]))",
	"fedir":  "max by (array, id) (quantile_over_time(0.95, sanset_powermax_fe_director_percent_busy[1w]))",
	"feport": "max by (array, id) (quantile_over_time(0.95, sanset_powermax_fe_port_percent_busy[1w]))",
	"pflex":  "quantile by (system) (0.95, max by (system, volume) (quantile_over_time(0.95, sanset_powerflex_volume_write_latency_ms[1w])))",
	// ONTAP: the weekly mean per LUN, then the p95 across a cluster's LUNs. A per-LUN
	// quantile_over_time over ~24k LUNs and 5 weeks ran past VictoriaMetrics'
	// query time limit at full scale. Harvest: µs, read as ms.
	"ontap": "quantile by (cluster) (0.95, max by (cluster, svm, volume, lun) " +
		latAlt("lun_avg_write_latency", func(m string) string { return "avg_over_time(" + m + "[1w])" }) + ") * 0.001",
	"mdsutil": "max by (instance, fabric, port) (quantile_over_time(0.95, sanset_mds_port_utilization_ratio[1w]))",
	"mdscrc":  "sum by (instance, fabric) (increase(sanset_mds_port_crc_errors_total[1w]))",
	"paths":   "max by (vc, host) (avg_over_time(sanset_esx_paths[1w]))",
	"active":  "max by (vc, host) (avg_over_time(sanset_esx_paths_active[1w]))",
	"vm":      "max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms[1w]))",
	// Levels.
	"srpU": "max by (array, srp) (last_over_time(sanset_powermax_srp_used_bytes[1d]))",
	"srpC": "max by (array, srp) (last_over_time(sanset_powermax_srp_capacity_bytes[1d]))",
	"pfU":  "max by (system, pool) (last_over_time(sanset_powerflex_pool_used_bytes[1d]))",
	"pfC":  "max by (system, pool) (last_over_time(sanset_powerflex_pool_capacity_bytes[1d]))",
	"agU":  "max by (cluster, aggr) (last_over_time(aggr_space_used[1d]))",
	"agT":  "max by (cluster, aggr) (last_over_time(aggr_space_total[1d]))",
}

func decayLevelRead(id string) bool { return strings.Contains(decayReads[id], "[1d]") }

// pts are a series' points by week, NaN where missing.
func (d *decayData) pts(x Series, n int, start float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	step := decayWeek.Seconds()
	for _, p := range x.Points {
		i := int(math.Round((p[0] - start) / step))
		if i >= 0 && i < n && !math.IsNaN(p[1]) && !math.IsInf(p[1], 0) {
			out[i] = p[1]
		}
	}
	return out
}

// group folds a read's series into rows: key gives the row ("" System and
// Object: skip), combine folds several series of one row per point
// ("max", "sum", "p95"), scale multiplies.
func (d *decayData) group(id string, key func(l map[string]string) (decayKey, bool), combine string, scale float64) map[decayKey][]float64 {
	n, start := decayWeeks, d.start
	if decayLevelRead(id) {
		n, start = decayWeeks+1, d.levelStart
	}
	acc := map[decayKey][][]float64{}
	for _, x := range d.ser[id] {
		k, ok := key(x.Labels)
		if !ok {
			continue
		}
		p := d.pts(x, n, start)
		if acc[k] == nil {
			acc[k] = make([][]float64, n)
		}
		for i, v := range p {
			if !math.IsNaN(v) {
				acc[k][i] = append(acc[k][i], v*scale)
			}
		}
	}
	out := make(map[decayKey][]float64, len(acc))
	for k, cols := range acc {
		row := make([]float64, n)
		for i, vs := range cols {
			row[i] = foldVals(vs, combine)
		}
		out[k] = row
	}
	return out
}

// foldVals combines the values of one row and week. NaN for none.
func foldVals(vs []float64, how string) float64 {
	if len(vs) == 0 {
		return math.NaN()
	}
	switch how {
	case "sum":
		s := 0.0
		for _, v := range vs {
			s += v
		}
		return s
	case "p95":
		c := append([]float64(nil), vs...)
		sort.Float64s(c)
		return c[int(math.Ceil(0.95*float64(len(c))))-1]
	}
	m := vs[0]
	for _, v := range vs[1:] {
		m = math.Max(m, v)
	}
	return m
}

// ratioOf joins two level reads into a used share in % (used / total).
func (d *decayData) ratioOf(used, total string, key func(l map[string]string) (decayKey, bool)) map[decayKey][]float64 {
	u, t := d.group(used, key, "max", 1), d.group(total, key, "max", 1)
	out := map[decayKey][]float64{}
	for k, uv := range u {
		tv, ok := t[k]
		if !ok {
			continue
		}
		row := make([]float64, len(uv))
		for i := range uv {
			row[i] = math.NaN()
			if tv[i] > 0 && !math.IsNaN(uv[i]) {
				row[i] = 100 * uv[i] / tv[i]
			}
		}
		out[k] = row
	}
	return out
}

func lk(sys, obj string) func(l map[string]string) (decayKey, bool) {
	return func(l map[string]string) (decayKey, bool) {
		k := decayKey{System: l[sys]}
		if obj != "" {
			k.Object = l[obj]
		}
		return k, k.System != "" && (obj == "" || k.Object != "")
	}
}

// decayMeasures is every measure of the report, in display order.
var decayMeasures = []decayMeasure{
	{ID: "array_lat", Kind: "array", KindLabel: "PowerMax array", Measure: "Pool latency p95", Unit: "ms",
		MinAbs: 0.3, MinRel: 1.25, Floor: 0.3, Reads: []string{"srp"},
		build: func(d *decayData) map[decayKey][]float64 { return d.group("srp", lk("array", ""), "max", 1) }},
	{ID: "array_iops", Kind: "array", KindLabel: "PowerMax array", Measure: "IOPS", Unit: "IOPS",
		MinAbs: 2000, MinRel: 1.3, Floor: 1000, Reads: []string{"sgio"},
		build: func(d *decayData) map[decayKey][]float64 { return d.group("sgio", lk("array", ""), "sum", 1) }},
	{ID: "sg_lat", Kind: "sg", KindLabel: "Storage group", Measure: "Write latency p95", Unit: "ms",
		MinAbs: 0.3, MinRel: 1.3, Floor: 0.3, Top: decayTop, Reads: []string{"sg"},
		build: func(d *decayData) map[decayKey][]float64 { return d.group("sg", lk("array", "id"), "max", 1) }},
	{ID: "sg_iops", Kind: "sg", KindLabel: "Storage group", Measure: "IOPS", Unit: "IOPS",
		MinAbs: 500, MinRel: 1.3, Floor: 200, Top: decayTop, Reads: []string{"sgio"},
		build: func(d *decayData) map[decayKey][]float64 { return d.group("sgio", lk("array", "id"), "max", 1) }},
	{ID: "sg_iosize", Kind: "sg", KindLabel: "Storage group", Measure: "I/O size", Unit: "KB",
		MinAbs: 8, MinRel: 1.3, Floor: 4, Top: decayTop, Reads: []string{"sgio", "sgmb"},
		build: func(d *decayData) map[decayKey][]float64 {
			ios, mbs := d.group("sgio", lk("array", "id"), "max", 1), d.group("sgmb", lk("array", "id"), "max", 1)
			out := map[decayKey][]float64{}
			for k, io := range ios {
				mb, ok := mbs[k]
				if !ok {
					continue
				}
				row := make([]float64, len(io))
				for i := range io {
					row[i] = math.NaN()
					if io[i] >= 50 && !math.IsNaN(mb[i]) { // under 50 IOPS the size is noise
						row[i] = mb[i] * 1024 / io[i]
					}
				}
				out[k] = row
			}
			return out
		}},
	{ID: "fe_dir", Kind: "fe_dir", KindLabel: "FE director", Measure: "Busy p95", Unit: "%",
		MinAbs: 8, MinRel: 1.2, Floor: 10, Reads: []string{"fedir"},
		build: func(d *decayData) map[decayKey][]float64 { return d.group("fedir", lk("array", "id"), "max", 1) }},
	{ID: "fe_port", Kind: "fe_port", KindLabel: "FE port", Measure: "Busy p95", Unit: "%",
		MinAbs: 8, MinRel: 1.2, Floor: 10, Top: decayTop, Reads: []string{"feport"},
		build: func(d *decayData) map[decayKey][]float64 { return d.group("feport", lk("array", "id"), "max", 1) }},
	{ID: "pool_growth", Kind: "pool", KindLabel: "Pool", Measure: "Used % growth per week", Unit: "pts/week",
		MinAbs: 0.25, MinRel: 1.5, Floor: 0.1, Growth: true, Reads: []string{"srpU", "srpC", "pfU", "pfC", "agU", "agT"},
		build: func(d *decayData) map[decayKey][]float64 {
			out := d.ratioOf("srpU", "srpC", lk("array", "srp"))
			for k, v := range d.ratioOf("pfU", "pfC", lk("system", "pool")) {
				out[k] = v
			}
			for k, v := range d.ratioOf("agU", "agT", lk("cluster", "aggr")) {
				out[k] = v
			}
			return out
		}},
	{ID: "pflex_lat", Kind: "pflex", KindLabel: "PowerFlex system", Measure: "Volume write latency p95", Unit: "ms",
		MinAbs: 0.3, MinRel: 1.25, Floor: 0.3, Reads: []string{"pflex"},
		build: func(d *decayData) map[decayKey][]float64 { return d.group("pflex", lk("system", ""), "p95", 1) }},
	{ID: "ontap_lat", Kind: "ontap", KindLabel: "ONTAP cluster", Measure: "LUN write latency p95 (of weekly means)", Unit: "ms",
		MinAbs: 0.3, MinRel: 1.25, Floor: 0.3, Reads: []string{"ontap"},
		build: func(d *decayData) map[decayKey][]float64 { return d.group("ontap", lk("cluster", ""), "p95", 1) }},
	{ID: "switch_busy", Kind: "switch", KindLabel: "MDS switch", Measure: "Port busy p95", Unit: "%",
		MinAbs: 8, MinRel: 1.2, Floor: 10, Reads: []string{"mdsutil"},
		build: func(d *decayData) map[decayKey][]float64 {
			return d.group("mdsutil", lk("fabric", "instance"), "p95", 100)
		}},
	{ID: "switch_crc", Kind: "switch", KindLabel: "MDS switch", Measure: "CRC errors per week", Unit: "errors",
		MinAbs: 100, MinRel: 2, Floor: 20, Reads: []string{"mdscrc"},
		build: func(d *decayData) map[decayKey][]float64 {
			return d.group("mdscrc", lk("fabric", "instance"), "sum", 1)
		}},
	{ID: "esx_degraded", Kind: "esx_cluster", KindLabel: "ESXi cluster", Measure: "Hosts with paths down", Unit: "hosts",
		MinAbs: 2, MinRel: 1.5, Floor: 1, Reads: []string{"paths", "active"},
		build: func(d *decayData) map[decayKey][]float64 {
			if !d.hasHostCl {
				return nil
			}
			hk := func(l map[string]string) (decayKey, bool) {
				return decayKey{System: l["vc"], Object: l["host"]}, l["host"] != ""
			}
			paths, act := d.group("paths", hk, "max", 1), d.group("active", hk, "max", 1)
			out := map[decayKey][]float64{}
			for h, p := range paths {
				cl := d.hostCl[h.System+"/"+h.Object]
				a, ok := act[h]
				if cl == "" || !ok {
					continue
				}
				k := decayKey{System: h.System, Object: cl}
				row := out[k]
				if row == nil {
					row = make([]float64, len(p))
					out[k] = row
				}
				for i := range p {
					if math.IsNaN(p[i]) || math.IsNaN(a[i]) {
						continue
					}
					if a[i] < p[i]-0.5 { // on average more than half a path missing in the week
						row[i]++
					}
				}
			}
			return out
		}},
	{ID: "esx_lat", Kind: "esx_cluster", KindLabel: "ESXi cluster", Measure: "VM write latency p95", Unit: "ms",
		MinAbs: 0.3, MinRel: 1.25, Floor: 0.3, Reads: []string{"vm"},
		build: func(d *decayData) map[decayKey][]float64 {
			if !d.hasHostCl {
				return nil
			}
			return d.group("vm", func(l map[string]string) (decayKey, bool) {
				cl := d.vmCl[vmKeyOf(l)]
				return decayKey{System: l["vc"], Object: cl}, cl != ""
			}, "p95", 1)
		}},
}

// DecayRow is one object that got slowly worse.
type DecayRow struct {
	Measure   string // measure id
	Kind      string // array | sg | fe_dir | fe_port | pool | pflex | ontap | switch | esx_cluster
	KindLabel string
	What      string // the measure, in words
	Unit      string
	// System: array, PowerFlex system, ONTAP cluster, fabric or vCenter; Object:
	// the storage group, director, port, pool, switch or cluster ("" for a system row).
	System, Object string
	Points         []*float64 // one per week, oldest first (null: no data that week)
	Then, Now      float64    // 4 weeks ago and this week
	Change         float64    // Now - Then
	Ratio          float64    // Now / max(Then, floor): the rank
	Trend          float64    // least-squares slope per week over the 5 points
	UpWeeks        int        // of the 4 week-to-week steps, how many went up
	Steady         bool       // 3 or 4 of 4 up: a creep, not a step
}

// DecayMeasureInfo is a measure's thresholds, for the page's "How this works".
type DecayMeasureInfo struct {
	ID, Kind, KindLabel, What, Unit string
	MinAbs, MinRel                  float64
	Top                             int
	Checked                         int // objects compared
}

// DecayReport is GET /api/decay.
type DecayReport struct {
	Rows     []DecayRow
	Total    int            // rows after the filters, before paging
	Kinds    map[string]int // rows per kind (all rows)
	Weeks    []time.Time    // end of each weekly window, oldest first
	Measures []DecayMeasureInfo
	Errors   []string
	At       time.Time
	// DefChanged: rows left out because their system's numbers stepped
	// with a new definition at an upgrade inside the 5 weeks (docs/definition-changes.md).
	DefChanged []string `json:",omitempty"`
}

// judgeDecay turns one object's weekly points into a row, or false when it
// did not get worse enough (or has too little history). Pure, for tests.
func judgeDecay(m decayMeasure, k decayKey, p []float64) (DecayRow, bool) {
	if m.Growth { // levels -> weekly growth
		if len(p) < 2 {
			return DecayRow{}, false
		}
		g := make([]float64, len(p)-1)
		for i := range g {
			g[i] = p[i+1] - p[i]
		}
		p = g
	}
	n := len(p)
	if n < 3 || math.IsNaN(p[0]) || math.IsNaN(p[n-1]) {
		return DecayRow{}, false
	}
	have := 0
	for _, v := range p {
		if !math.IsNaN(v) {
			have++
		}
	}
	if have < n-1 { // at most one week missing
		return DecayRow{}, false
	}
	then, now := p[0], p[n-1]
	change := now - then
	ratio := now / math.Max(then, m.Floor)
	if change < m.MinAbs || ratio < m.MinRel {
		return DecayRow{}, false
	}
	// A step counts as up past a tenth of MinAbs: float wobble is not a rise.
	up, last := 0, math.NaN()
	for _, v := range p {
		if math.IsNaN(v) {
			continue
		}
		if !math.IsNaN(last) && v-last > m.MinAbs/10 {
			up++
		}
		last = v
	}
	if up < decayMinUp {
		return DecayRow{}, false
	}
	// Least-squares slope over the weeks with data.
	var sx, sy, sxx, sxy, c float64
	pts := make([]*float64, n)
	for i, v := range p {
		if math.IsNaN(v) {
			continue
		}
		x := float64(i)
		sx, sy, sxx, sxy, c = sx+x, sy+v, sxx+x*x, sxy+x*v, c+1
		r := round3(v)
		pts[i] = &r
	}
	trend := 0.0
	if den := c*sxx - sx*sx; den > 0 {
		trend = (c*sxy - sx*sy) / den
	}
	return DecayRow{Measure: m.ID, Kind: m.Kind, KindLabel: m.KindLabel, What: m.Measure, Unit: m.Unit,
		System: k.System, Object: k.Object, Points: pts, Then: round3(then), Now: round3(now), Change: round3(change),
		Ratio: math.Round(ratio*100) / 100, Trend: round3(trend), UpWeeks: up, Steady: up >= 3}, true
}

// rankDecay judges every object of a measure, worst first, cut to m.Top.
func rankDecay(m decayMeasure, objs map[decayKey][]float64) []DecayRow {
	var out []DecayRow
	for k, p := range objs {
		if r, ok := judgeDecay(m, k, p); ok {
			out = append(out, r)
		}
	}
	sortDecay(out)
	if m.Top > 0 && len(out) > m.Top {
		out = out[:m.Top]
	}
	return out
}

func sortDecay(rows []DecayRow) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Ratio != b.Ratio {
			return a.Ratio > b.Ratio
		}
		if a.Steady != b.Steady {
			return a.Steady
		}
		if a.Measure != b.Measure {
			return a.Measure < b.Measure
		}
		if a.System != b.System {
			return a.System < b.System
		}
		return a.Object < b.Object
	})
}

func (s *Server) decayRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/decay", s.decay)
}

// decay: GET /api/decay?kind=sg,array&q=text&offset=0&limit=50
func (s *Server) decay(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	rep, err := s.decayReport(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	offset, limit := pageParams(r)
	writeJSON(w, filterDecay(rep, r.URL.Query().Get("kind"), r.URL.Query().Get("q"), offset, limit))
}

// filterDecay keeps the rows of the given kinds (comma list; "" all) whose
// system or object holds q, then one page.
func filterDecay(rep *DecayReport, kinds, q string, offset, limit int) DecayReport {
	out := *rep
	want := map[string]bool{}
	for _, k := range strings.Split(kinds, ",") {
		if k = strings.TrimSpace(k); k != "" {
			want[k] = true
		}
	}
	q = strings.ToLower(strings.TrimSpace(q))
	rows := []DecayRow{}
	for _, r := range rep.Rows {
		if len(want) > 0 && !want[r.Kind] {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(r.System+" "+r.Object+" "+r.What), q) {
			continue
		}
		rows = append(rows, r)
	}
	out.Total = len(rows)
	out.Rows = zcut(rows, offset, limit)
	return out
}

// decayReport is the cached report (decayTTL).
func (s *Server) decayReport(ctx context.Context) (*DecayReport, error) {
	return s.decayCache.getTTL("", decayTTL, func() (*DecayReport, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), decayTimeout)
		defer cancel()
		return s.loadDecay(ctx, time.Now())
	})
}

func (s *Server) loadDecay(ctx context.Context, now time.Time) (*DecayReport, error) {
	end := now.Truncate(time.Hour)
	start := end.Add(-(decayWeeks - 1) * decayWeek)
	levelStart := start.Add(-decayWeek)
	d := &decayData{ser: map[string][]Series{}, start: float64(start.Unix()), levelStart: float64(levelStart.Unix())}
	if s.Snaps != nil {
		if ref, err := s.Snaps.Acquire(); err == nil {
			h, v, err := ref.Snap.ClusterOf(ctx)
			ref.Release()
			if err == nil {
				d.hostCl, d.vmCl, d.hasHostCl = h, v, true
			} else {
				d.errs = append(d.errs, "topology: "+err.Error())
			}
		}
	}
	ids := make([]string, 0, len(decayReads))
	for id := range decayReads {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	res := make([][]Series, len(ids))
	errs := make([]error, len(ids))
	fns := make([]func(), len(ids))
	for i, id := range ids {
		fns[i] = func() {
			st := start
			if decayLevelRead(id) {
				st = levelStart
			}
			res[i], errs[i] = s.Metrics.QueryRange(ctx, decayReads[id], st, end, decayWeek)
		}
	}
	parallel(fns...) // at most metricsParallel at a time
	failed := map[string]bool{}
	for i, id := range ids {
		if errs[i] != nil {
			failed[id] = true
			d.errs = append(d.errs, fmt.Sprintf("%s: %v", id, errs[i]))
			continue
		}
		d.ser[id] = res[i]
	}
	if len(failed) == len(ids) {
		return nil, errors.Join(errs...)
	}
	rep := &DecayReport{Rows: []DecayRow{}, Kinds: map[string]int{}, At: now}
	defs := DefChanges(ctx, s.Metrics, now) // definition changes at upgrades (defchange.go)
	for i := range decayWeeks {
		rep.Weeks = append(rep.Weeks, start.Add(time.Duration(i)*decayWeek))
	}
	for _, m := range decayMeasures {
		skip := false
		for _, r := range m.Reads {
			skip = skip || failed[r]
		}
		info := DecayMeasureInfo{ID: m.ID, Kind: m.Kind, KindLabel: m.KindLabel, What: m.Measure, Unit: m.Unit, MinAbs: m.MinAbs, MinRel: m.MinRel, Top: m.Top}
		if !skip {
			objs := m.build(d)
			info.Checked = len(objs)
			for _, r := range rankDecay(m, objs) {
				sys := r.System
				if m.Kind == "switch" {
					sys = r.Object // the switch; System is its fabric
				}
				if mk := decayDefChange(defs, m.ID, sys, levelStart, end); mk != nil {
					rep.DefChanged = append(rep.DefChanged, decayLine(r)+": "+mk.Text)
					continue
				}
				rep.Rows = append(rep.Rows, r)
			}
		}
		rep.Measures = append(rep.Measures, info)
	}
	sortDecay(rep.Rows)
	for _, r := range rep.Rows {
		rep.Kinds[r.Kind]++
	}
	rep.Total = len(rep.Rows)
	rep.Errors = append([]string{}, d.errs...)
	return rep, nil
}

// decayDefChange is the definition change that explains a row's rise, or
// nil: a step at an upgrade inside the weeks compared, in the row's family.
func decayDefChange(defs *defchange.Set, measure, system string, from, to time.Time) *defchange.Marker {
	plat, fam := "", ""
	switch measure {
	case "array_lat", "sg_lat":
		plat, fam = defchange.PlatPowerMax, defchange.FamLatency
	case "array_iops", "sg_iops", "sg_iosize", "fe_dir", "fe_port":
		plat, fam = defchange.PlatPowerMax, defchange.FamWorkload
	case "pflex_lat":
		plat, fam = defchange.PlatPowerFlex, defchange.FamLatency
	case "ontap_lat":
		plat, fam = defchange.PlatONTAP, defchange.FamLatency
	case "pool_growth":
		fam = defchange.FamCapacity // any platform: the row's system is the array, PowerFlex system or cluster
	case "switch_busy", "switch_crc":
		fam = defchange.FamWorkload
	default:
		return nil
	}
	return defs.First(plat, system, fam, from, to)
}

// decayLine is one row in words: "Storage group SG_X (0001): Write latency p95 1.2 -> 2.1 ms (x1.75, up 4 of 4 weeks)".
func decayLine(r DecayRow) string {
	name := r.System
	if r.Object != "" {
		name = r.Object + " (" + r.System + ")"
	}
	return fmt.Sprintf("%s %s: %s %s -> %s %s (x%s, up %d of 4 weeks)", r.KindLabel, name, r.What,
		fmtDecay(r.Then), fmtDecay(r.Now), r.Unit, strconv.FormatFloat(r.Ratio, 'f', -1, 64), r.UpWeeks)
}

func fmtDecay(v float64) string {
	switch a := math.Abs(v); {
	case a >= 100:
		return strconv.FormatFloat(math.Round(v), 'f', -1, 64)
	case a >= 10:
		return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
	}
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

// decayTool is the MCP tool slow_decay.
func (s *Server) decayTool(ctx context.Context, a args) (any, error) {
	v := url.Values{"limit": {strconv.Itoa(a.num("limit", 30, 200))}, "offset": {strconv.Itoa(a.num("offset", 0, 1<<20))}}
	if k := a.str("kind"); k != "" {
		v.Set("kind", k)
	}
	if q := a.str("query"); q != "" {
		v.Set("q", q)
	}
	return s.get(ctx, "/api/decay", v)
}

// decayBriefMax is how many creeping objects the morning brief names.
const decayBriefMax = 2

// decayBrief adds the worst steady creep to the brief's to-do list. It never
// waits: without a report in the cache it starts one in the background and
// adds nothing this time.
func (s *Server) decayBrief(b *Brief) {
	if s.Metrics == nil {
		return
	}
	if !s.decayCache.peek("") {
		go func() {
			defer logx.Recover("decay:brief")
			s.decayReport(context.Background())
		}()
		return
	}
	rep, err := s.decayReport(context.Background())
	if err != nil {
		return
	}
	n := 0
	for _, r := range rep.Rows {
		if !r.Steady || r.Ratio < 1.5 {
			continue
		}
		if n++; n > decayBriefMax {
			break
		}
		b.Todo = append(b.Todo, BriefItem{Text: "Slowly getting worse: " + decayLine(r), Level: "warn", Link: "/decay"})
	}
}
