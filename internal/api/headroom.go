package api

// Performance headroom next to space (docs/headroom.md): for each PowerMax
// front-end director and port, ONTAP node and aggregate and PowerFlex pool,
// how busy it is at its busy hour (the 95th percentile of each day), how
// much is left under a limit, the days until a rising trend crosses that
// limit (the robust Theil-Sen line of optics_forecast, Mann-Kendall tested)
// and room for how many more average hosts.
//
// One daily-p95 range read per family over the window (5 reads), built once
// per window and kept 15 minutes; filters, sorting and paging run on it.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// headPFLatMs: a PowerFlex pool's SDS disks are near their limit past this
// write latency (the PowerFlex pages' warning level). PowerFlex reports no
// busy %, so the pool's headroom is latency headroom.
const headPFLatMs = 5.0

// headTTL: the headroom answer is fresh this long (the trend moves daily).
const headTTL = 15 * time.Minute

// headFamily is one kind of headroom row.
type headFamily struct {
	Platform, Kind string
	Query          string    // daily p95, %s = the window ("1d")
	By             [2]string // array label, object label
	Unit           string
	Limit          func() float64
	// PerHost: the busy number grows about linearly with load, so "room for N
	// more average hosts" means something (not for latency).
	PerHost bool
	What    string // for "not read" lines
}

var headFamilies = []headFamily{
	{"powermax", "director", "max by (array, id) (quantile_over_time(0.95, sanset_powermax_fe_director_percent_busy[1d]))", [2]string{"array", "id"}, "%",
		func() float64 { return lim().DirBusyWarn }, true, "PowerMax FE director busy (sanset_powermax_fe_director_percent_busy)"},
	{"powermax", "port", "max by (array, id) (quantile_over_time(0.95, sanset_powermax_fe_port_percent_busy[1d]))", [2]string{"array", "id"}, "%",
		func() float64 { return lim().FEBusyWarn }, true, "PowerMax FE port busy (sanset_powermax_fe_port_percent_busy)"},
	{"ontap", "node", "max by (cluster, node) (quantile_over_time(0.95, (headroom_cpu_current_utilization / headroom_cpu_optimal_point_utilization * 100)[1d:15m]))", [2]string{"cluster", "node"}, "%",
		func() float64 { return headWarn }, true, "ONTAP node headroom (Harvest headroom_cpu_*)"},
	{"ontap", "aggr", "max by (cluster, aggr) (quantile_over_time(0.95, (headroom_aggr_current_utilization / headroom_aggr_optimal_point_utilization * 100)[1d:15m]))", [2]string{"cluster", "aggr"}, "%",
		func() float64 { return headWarn }, false, "ONTAP aggregate headroom (Harvest headroom_aggr_*)"},
	{"powerflex", "pool", "max by (system, pool) (quantile_over_time(0.95, sanset_powerflex_sds_disk_write_latency_ms[1d]))", [2]string{"system", "pool"}, "ms",
		func() float64 { return headPFLatMs }, false, "PowerFlex SDS disk latency (sanset_powerflex_sds_disk_write_latency_ms)"},
}

// HeadroomRow is one director, port, node, aggregate or pool.
type HeadroomRow struct {
	Platform, Kind, Array, Name string
	Unit                        string
	Busy                        float64 // busiest daily p95 of the last 7 days
	Limit                       float64
	Left                        float64   // Limit - Busy (negative: over)
	GrowthPerMonth              *float64  // trend, unit per 30 days; nil: no rising trend
	DaysLeft                    *float64  // until the trend crosses Limit; 0 = over now; nil = not rising
	New                         bool      `json:",omitempty"` // under minTrendDays of history
	Hosts                       int       `json:",omitempty"` // hosts on the array or cluster
	MoreHosts                   *int      `json:",omitempty"` // room for this many more average hosts
	State                       string    // ok | warn | bad
	Daily                       []float64 `json:",omitempty"` // daily p95, oldest first (page rows only)
	hist                        [][2]float64
}

// HeadroomArray sums one array, system or cluster: what limits it first.
type HeadroomArray struct {
	Platform, Array string
	Hosts           int
	MoreHosts       *int     `json:",omitempty"`
	Limiting        string   `json:",omitempty"` // the row that allows the fewest more hosts
	DaysLeft        *float64 `json:",omitempty"` // soonest row to cross its limit
	Soonest         string   `json:",omitempty"`
	Over            int      // rows over their limit now
}

type headroomResp struct {
	Window  string
	Rows    []HeadroomRow
	Total   int
	Kinds   map[string]int // matches per kind before the kind filter
	Arrays  []HeadroomArray
	Limits  map[string]float64 // kind -> limit
	Errors  []string           `json:",omitempty"`
	NotRead []string           `json:",omitempty"` // families with no series at all
	Text    []string           `json:",omitempty"` // one line per array, what runs out first
	all     []HeadroomRow
}

// headWarnDays: a trend that crosses its limit within this many days is a warning.
const headWarnDays = 90

func (s *Server) perfHeadroom(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	q := r.URL.Query()
	win := q.Get("window")
	days := map[string]int{"30d": 30, "90d": 90}
	if days[win] == 0 {
		win = "90d"
	}
	all, err := s.headCache.getTTL(win, headTTL, func() (*headroomResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		resp := s.loadHeadroom(ctx, win, days[win], time.Now())
		if len(resp.all) == 0 && len(resp.Errors) > 0 {
			return nil, errors.New(strings.Join(resp.Errors, "; "))
		}
		return resp, nil
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	p := page(r)
	writeJSON(w, pickHeadroom(all, headFilter{
		Kind: q.Get("kind"), Platform: q.Get("platform"), Array: q.Get("array"), Q: q.Get("q"), State: q.Get("state"),
	}, p.Sort, p.Offset, p.Limit))
}

// loadHeadroom reads every family's daily p95 and builds the rows.
func (s *Server) loadHeadroom(ctx context.Context, win string, days int, now time.Time) *headroomResp {
	day := 24 * time.Hour
	end := now.Truncate(day).Add(day)
	start := end.Add(-time.Duration(days) * day)
	res := make([][]Series, len(headFamilies))
	errs := make([]error, len(headFamilies))
	var loads []func()
	for i, f := range headFamilies {
		loads = append(loads, func() { res[i], errs[i] = s.Metrics.QueryRange(ctx, f.Query, start, end, day) })
	}
	parallel(loads...)
	hosts := s.headHosts()
	resp := &headroomResp{Window: win, Limits: map[string]float64{}}
	for i, f := range headFamilies {
		resp.Limits[f.Kind] = f.Limit()
		if errs[i] != nil {
			resp.Errors = append(resp.Errors, fmt.Sprintf("%s: %v", f.What, errs[i]))
			continue
		}
		if len(res[i]) == 0 {
			resp.NotRead = append(resp.NotRead, "No "+f.What+" yet.")
			continue
		}
		// One row per object (the query's "max by"): a store that answers
		// with one series per SDS or disk made 48 PowerFlex "pools" of 8 (WP8 F107).
		for _, x := range mergeMaxBy(res[i], f.By) {
			hist := make([][2]float64, 0, len(x.Points))
			for _, pt := range x.Points {
				if !math.IsNaN(pt[1]) && !math.IsInf(pt[1], 0) {
					// A point at midnight is the day before it (the [1d] window looks back).
					hist = append(hist, [2]float64{pt[0] - day.Seconds(), pt[1]})
				}
			}
			if len(hist) == 0 {
				continue
			}
			row := HeadroomRow{Platform: f.Platform, Kind: f.Kind, Array: x.Labels[f.By[0]], Name: x.Labels[f.By[1]],
				Unit: f.Unit, Limit: f.Limit(), hist: hist}
			headTrendRow(&row, float64(end.Unix()))
			resp.all = append(resp.all, row)
		}
	}
	headHostsFit(resp.all, hosts)
	for i := range resp.all {
		resp.all[i].State = headState(resp.all[i])
	}
	resp.Arrays = headArrays(resp.all, hosts)
	return resp
}

// headTrendRow sets Busy (the busiest daily p95 of the last 7 days), Left and
// the trend. The trend is the Theil-Sen line (robust to a few odd days); it
// counts only when it rises and the Mann-Kendall test says so (z >= 2).
func headTrendRow(r *HeadroomRow, now float64) {
	n := len(r.hist)
	for _, p := range r.hist[max(0, n-7):] {
		r.Busy = math.Max(r.Busy, p[1])
	}
	r.Busy = round2(r.Busy)
	r.Left = round2(r.Limit - r.Busy)
	if n < minTrendDays {
		r.New = true
		if r.Busy >= r.Limit {
			z := 0.0
			r.DaysLeft = &z
		}
		return
	}
	if r.Busy >= r.Limit {
		z := 0.0
		r.DaysLeft = &z
	}
	xs, ys := make([]float64, n), make([]float64, n)
	for i, p := range r.hist {
		xs[i], ys[i] = (p[0]-now)/86400, p[1]
	}
	// Cheap first look (as fitTrend): the last third must sit above the first.
	third := max(1, n/3)
	if median(ys[n-third:]) <= median(ys[:third]) {
		return
	}
	slope, icpt, z := theilSen(xs, ys)
	if slope <= 0 || z < 2 {
		return
	}
	g := round2(slope * 30)
	r.GrowthPerMonth = &g
	if r.DaysLeft == nil {
		// From the fitted level now, or the busy number if it is higher: a
		// p95 above the line is what the hosts feel.
		level := math.Max(icpt, r.Busy)
		d := math.Max(0, (r.Limit-level)/slope)
		d = math.Round(d)
		r.DaysLeft = &d
	}
}

// headState: bad = over its limit now; warn = a trend crosses it within headWarnDays.
func headState(r HeadroomRow) string {
	switch {
	case r.Busy >= r.Limit:
		return "bad"
	case r.DaysLeft != nil && *r.DaysLeft < headWarnDays:
		return "warn"
	}
	return "ok"
}

// headHosts: hosts per platform and array, from the topology (ArrayInv.Hosts).
func (s *Server) headHosts() map[string]int {
	out := map[string]int{}
	if s.Snaps == nil {
		return out
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return out
	}
	defer ref.Release()
	inv, err := s.arrayInv(ref.Snap)
	if err != nil {
		return out
	}
	for _, a := range inv {
		out[a.Platform+"\x00"+a.Name] = a.Hosts
	}
	return out
}

// headHostsFit works out room for more average hosts. An average host's share
// is the busy total of the kind on that array divided by its hosts; a new host
// spreads over every director (port, node) of the array evenly, so each gets
// share / count. N = what is left / that, rounded down, 0 when over.
func headHostsFit(rows []HeadroomRow, hosts map[string]int) {
	type grp struct {
		sum float64
		n   int
	}
	gs := map[string]*grp{}
	key := func(r HeadroomRow) string { return r.Platform + "\x00" + r.Kind + "\x00" + r.Array }
	perHost := map[string]bool{}
	for _, f := range headFamilies {
		if f.PerHost {
			perHost[f.Platform+"\x00"+f.Kind] = true
		}
	}
	for _, r := range rows {
		if !perHost[r.Platform+"\x00"+r.Kind] {
			continue
		}
		g := gs[key(r)]
		if g == nil {
			g = &grp{}
			gs[key(r)] = g
		}
		g.sum += r.Busy
		g.n++
	}
	for i := range rows {
		r := &rows[i]
		r.Hosts = hosts[r.Platform+"\x00"+r.Array]
		g := gs[key(*r)]
		if g == nil || r.Hosts == 0 || g.sum <= 0 {
			continue
		}
		each := g.sum / float64(r.Hosts) / float64(g.n) // one more average host, on this object
		n := 0
		if r.Left > 0 {
			n = int(math.Floor(r.Left / each))
		}
		r.MoreHosts = &n
	}
}

// headArrays: per array, the fewest more hosts any of its rows allows and the
// soonest row to cross its limit.
func headArrays(rows []HeadroomRow, hosts map[string]int) []HeadroomArray {
	by := map[string]*HeadroomArray{}
	var order []string
	for _, r := range rows {
		k := r.Platform + "\x00" + r.Array
		a := by[k]
		if a == nil {
			a = &HeadroomArray{Platform: r.Platform, Array: r.Array, Hosts: hosts[k]}
			by[k] = a
			order = append(order, k)
		}
		if r.Busy >= r.Limit {
			a.Over++
		}
		if r.MoreHosts != nil && (a.MoreHosts == nil || *r.MoreHosts < *a.MoreHosts) {
			n := *r.MoreHosts
			a.MoreHosts, a.Limiting = &n, headKindWord[r.Kind]+" "+r.Name
		}
		if r.DaysLeft != nil && (a.DaysLeft == nil || *r.DaysLeft < *a.DaysLeft) {
			d := *r.DaysLeft
			a.DaysLeft, a.Soonest = &d, headKindWord[r.Kind]+" "+r.Name
		}
	}
	out := make([]HeadroomArray, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.DaysLeft != nil) != (b.DaysLeft != nil) {
			return a.DaysLeft != nil
		}
		if a.DaysLeft != nil && *a.DaysLeft != *b.DaysLeft {
			return *a.DaysLeft < *b.DaysLeft
		}
		if a.Over != b.Over {
			return a.Over > b.Over
		}
		return a.Platform+a.Array < b.Platform+b.Array
	})
	return out
}

var headKindWord = map[string]string{"director": "director", "port": "port", "node": "node", "aggr": "aggregate", "pool": "pool"}

type headFilter struct{ Kind, Platform, Array, Q, State string }

// pickHeadroom filters, sorts and pages the cached rows (a copy: the answer is shared).
func pickHeadroom(all *headroomResp, f headFilter, sortBy string, offset, limit int) *headroomResp {
	out := &headroomResp{Window: all.Window, Limits: all.Limits, Errors: all.Errors, NotRead: all.NotRead, Kinds: map[string]int{}, Rows: []HeadroomRow{}}
	kinds := map[string]bool{}
	for _, k := range strings.Split(f.Kind, ",") {
		if k = strings.TrimSpace(k); k != "" {
			kinds[k] = true
		}
	}
	words := strings.Fields(strings.ToLower(f.Q))
	arr := strings.ToLower(strings.TrimSpace(f.Array))
	var rows []HeadroomRow
	for _, r := range all.all {
		if f.Platform != "" && r.Platform != f.Platform {
			continue
		}
		ra := strings.ToLower(r.Array)
		if arr != "" && ra != arr && !(r.Platform == "powermax" && len(arr) >= 3 && strings.HasSuffix(ra, arr)) {
			continue
		}
		if f.State != "" && r.State != f.State && !(f.State == "risk" && r.State != "ok") {
			continue
		}
		hay := strings.ToLower(r.Array + " " + r.Name + " " + headKindWord[r.Kind])
		ok := true
		for _, w := range words {
			ok = ok && strings.Contains(hay, w)
		}
		if !ok {
			continue
		}
		out.Kinds[r.Kind]++
		if len(kinds) > 0 && !kinds[r.Kind] {
			continue
		}
		rows = append(rows, r)
	}
	desc := strings.HasPrefix(sortBy, "-")
	key := strings.TrimPrefix(sortBy, "-")
	less := func(a, b HeadroomRow) (bool, bool) { // less, decided
		switch key {
		case "busy":
			return a.Busy/a.Limit < b.Busy/b.Limit, a.Busy/a.Limit != b.Busy/b.Limit
		case "left":
			return a.Left/a.Limit < b.Left/b.Limit, a.Left/a.Limit != b.Left/b.Limit
		case "hosts":
			ha, hb := headHostsKey(a), headHostsKey(b)
			return ha < hb, ha != hb
		case "growth":
			ga, gb := headGrowthKey(a), headGrowthKey(b)
			return ga < gb, ga != gb
		case "name":
			return a.Name < b.Name, a.Name != b.Name
		case "array":
			return a.Array < b.Array, a.Array != b.Array
		case "kind":
			return a.Kind < b.Kind, a.Kind != b.Kind
		}
		// days (default): soonest first, then the least left (as a share of the limit).
		da, db := headDaysKey(a), headDaysKey(b)
		if da != db {
			return da < db, true
		}
		return a.Left/a.Limit < b.Left/b.Limit, a.Left/a.Limit != b.Left/b.Limit
	}
	sort.SliceStable(rows, func(i, j int) bool {
		l, ok := less(rows[i], rows[j])
		if !ok {
			return rows[i].Platform+rows[i].Array+rows[i].Name < rows[j].Platform+rows[j].Array+rows[j].Name
		}
		return l != desc
	})
	out.Total = len(rows)
	if offset < len(rows) {
		out.Rows = append(out.Rows, rows[offset:min(len(rows), offset+limit)]...)
	}
	for i := range out.Rows {
		d := make([]float64, len(out.Rows[i].hist))
		for j, p := range out.Rows[i].hist {
			d[j] = math.Round(p[1]*10) / 10
		}
		out.Rows[i].Daily = d
	}
	// Arrays: those with a row in the filtered set (every page).
	seen := map[string]bool{}
	for _, r := range rows {
		seen[r.Platform+"\x00"+r.Array] = true
	}
	for _, a := range all.Arrays {
		if seen[a.Platform+"\x00"+a.Array] {
			out.Arrays = append(out.Arrays, a)
		}
	}
	out.Text = headroomLines(out, 10)
	return out
}

func headDaysKey(r HeadroomRow) float64 {
	if r.DaysLeft == nil {
		return math.Inf(1)
	}
	return *r.DaysLeft
}

func headHostsKey(r HeadroomRow) float64 {
	if r.MoreHosts == nil {
		return math.Inf(1)
	}
	return float64(*r.MoreHosts)
}

func headGrowthKey(r HeadroomRow) float64 {
	if r.GrowthPerMonth == nil {
		return 0
	}
	return *r.GrowthPerMonth / r.Limit
}

// headroomLines: short text for the MCP tool and the brief: the arrays whose
// performance runs out first.
func headroomLines(h *headroomResp, n int) []string {
	var out []string
	for _, a := range h.Arrays {
		if len(out) >= n {
			break
		}
		var parts []string
		if a.Over > 0 {
			parts = append(parts, fmt.Sprintf("%d over the limit now", a.Over))
		}
		if a.DaysLeft != nil && *a.DaysLeft > 0 {
			parts = append(parts, fmt.Sprintf("%s reaches its limit in about %.0f days", a.Soonest, *a.DaysLeft))
		}
		if a.MoreHosts != nil {
			parts = append(parts, fmt.Sprintf("room for about %d more average hosts (%s limits)", *a.MoreHosts, a.Limiting))
		}
		if len(parts) == 0 {
			continue
		}
		out = append(out, fmt.Sprintf("%s %s: %s.", arrayPlatLabel[a.Platform], a.Array, strings.Join(parts, "; ")))
	}
	return out
}

// mergeMaxBy folds series with the same values of the by labels into one,
// keeping the largest value at each time, as "max by (by...)" does.
func mergeMaxBy(ser []metrics.Series, by [2]string) []metrics.Series {
	idx := map[[2]string]int{}
	var out []metrics.Series
	for _, x := range ser {
		k := [2]string{x.Labels[by[0]], x.Labels[by[1]]}
		i, ok := idx[k]
		if !ok {
			idx[k] = len(out)
			out = append(out, metrics.Series{Labels: map[string]string{by[0]: k[0], by[1]: k[1]}, Points: slices.Clone(x.Points)})
			continue
		}
		at := map[float64]int{}
		for j, p := range out[i].Points {
			at[p[0]] = j
		}
		for _, p := range x.Points {
			if j, ok := at[p[0]]; ok {
				if math.IsNaN(out[i].Points[j][1]) || p[1] > out[i].Points[j][1] {
					out[i].Points[j][1] = p[1]
				}
			} else {
				out[i].Points = append(out[i].Points, p)
			}
		}
		slices.SortFunc(out[i].Points, func(a, b [2]float64) int { return cmp.Compare(a[0], b[0]) })
	}
	return out
}
