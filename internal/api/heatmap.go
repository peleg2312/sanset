package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// heatSource is one platform's rows on the heatmap.
type heatSource struct {
	Platform string
	Latency  string   // PromQL selector, write latency in ms
	Scale    float64  // multiply latency by this to get ms
	IOPS     string   // selector of the IOPS series (summed per row)
	By       []string // row labels; the last is the row name
	// BaseKind is the stored baseline's kind (sg, pflex) whose system and id
	// match this source's rows; "" computes the 28-day median.
	BaseKind string
	// Kind of row: "" groups and volumes (the default view), "pool" (SRP,
	// PowerFlex pool, aggregate) or "port" (PowerMax front-end port).
	Kind string
	// Post is appended to the latency and baseline queries (" / 1000": µs to ms
	// in PromQL, where Scale stays 1).
	Post string
}

func (src heatSource) key(l map[string]string) string {
	parts := make([]string, len(src.By))
	for i, b := range src.By {
		parts[i] = l[b]
	}
	return strings.Join(parts, "\x00")
}

// iopsQuery sums a row's IOPS series. A PowerMax group has one series per
// Unisphere that reports its array: an array two Unisphere servers both
// manage would count twice, so those are folded (max) before the sum.
func (src heatSource) iopsQuery(by, win string) string {
	in := fmt.Sprintf("avg_over_time(%s[%s])", src.IOPS, win)
	if src.Platform == "powermax" {
		in = fmt.Sprintf("max by (%s) (%s)", by, in)
	}
	return fmt.Sprintf("sum by (%s) (%s)", by, in)
}

// heatSources: PowerMax storage groups (Unisphere), ONTAP volumes (Harvest
// RestPerf, latency in microseconds) and PowerFlex volumes.
var heatSources = []heatSource{
	{"powermax", `sanset_powermax_storage_group_write_response_time`, 1, `sanset_powermax_storage_group_host_ios`, []string{"array", "id"}, "sg", "", ""},
	{"ontap", `volume_write_latency`, 0.001, `volume_total_ops`, []string{"cluster", "svm", "volume"}, "", "", ""}, // stored ONTAP normals are per LUN
	// NetApp LUNs too (Gilad: LUNs and volumes): Harvest RestPerf Lun, in
	// microseconds; rows "svm/volume/lun" (platform ontap_lun).
	{"ontap_lun", `lun_avg_write_latency`, 0.001, `lun_total_ops`, []string{"cluster", "svm", "volume", "lun"}, "", "", ""},
	{"powerflex", `sanset_powerflex_volume_write_latency_ms`, 1, `{__name__=~"sanset_powerflex_volume_(read|write)_iops"}`, []string{"system", "volume"}, "pflex", "", ""},
	{"vast", `sanset_vast_volume_write_latency_ms`, 1, `{__name__=~"sanset_vast_volume_(read|write)_iops"}`, []string{"cluster", "volume"}, "vast", "", ""},
	// Pools and front-end ports (the mockup's other row types; ?kind=pool|port).
	// SRP response time (Unisphere SRP category), the worst SDS disk of a
	// PowerFlex pool (PowerFlex reports no pool latency), an aggregate's
	// latency from Harvest's HeadroomAggr template (µs), FE port response time.
	{"powermax", `sanset_powermax_srp_response_time`, 1, `sanset_powermax_srp_host_ios`, []string{"array", "id"}, "", "pool", ""},
	{"powerflex", `sanset_powerflex_sds_disk_write_latency_ms`, 1, `{__name__=~"sanset_powerflex_pool_(read|write)_iops"}`, []string{"system", "pool"}, "", "pool", ""},
	{"ontap", `headroom_aggr_current_latency`, 1, `headroom_aggr_current_ops`, []string{"cluster", "aggr"}, "", "pool", " / 1000"},
	{"powermax", `sanset_powermax_fe_port_response_time`, 1, `sanset_powermax_fe_port_host_ios`, []string{"array", "id"}, "", "port", ""},
}

// heatRanges: time range -> cell size.
var heatRanges = map[string][2]time.Duration{
	"24h": {24 * time.Hour, 30 * time.Minute},
	"7d":  {7 * 24 * time.Hour, 4 * time.Hour},
	"30d": {30 * 24 * time.Hour, 24 * time.Hour},
}

// HeatRow is one storage group, volume or pool.
type HeatRow struct {
	Platform, Array, Name string
	Kind                  string     `json:",omitempty"` // "" group or volume, pool, port; wp mode: array, group
	Latency               []*float64 // ms per cell, nil = no sample
	IOPS                  []*float64
	Baseline              *float64 // 4-week median write latency, ms
	Worst                 float64  // highest latency cell (or ratio to baseline when sorted that way)
	// BaselineMissing: sorted by baseline, this row has no baseline yet, so
	// Worst is its highest latency (ms), not a ratio. Such rows come last.
	BaselineMissing bool `json:",omitempty"`
}

type heatmapResp struct {
	Range  string
	Cell   string
	Cells  []int64 // cell start, unix seconds
	Rows   []HeatRow
	Total  int // rows with data after filters
	Errors []string
	// BaselineMissing counts rows (after filters) with no baseline when sorted
	// by baseline: they cannot be called within normal or off normal.
	BaselineMissing int
	// RatioFloorMs: "times normal" divides by at least this, as the sort
	// does, so a 0.05 ms idle normal cannot paint 0.4 ms dark red.
	RatioFloorMs float64
	// OffNow: rows (after filters, every page) whose last cell is at least
	// heatOffMs and twice their baseline: the headline's "N far off normal".
	// SlowNoNormal: rows with no baseline yet whose last cell is at least
	// heatOffMs. Counted over every row, not only the page shown.
	OffNow, SlowNoNormal int
	// Silent: rows (every page) that had numbers earlier in the window and none
	// in the last two cells (source stopped): "all within normal" is not known for them.
	Silent int
	// Mode "wp": cells are PowerMax write pending in % (Unit), not latency.
	Mode  string   `json:",omitempty"`
	Unit  string   `json:",omitempty"`
	Notes []string `json:",omitempty"`
}

// heatOffMs: a cell under this is never "far off normal" (the page's rule).
const heatOffMs = 5

func (s *Server) heatmap(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	q := r.URL.Query()
	rng := q.Get("range")
	if _, ok := heatRanges[rng]; !ok {
		rng = "24h"
	}
	platform := q.Get("platform")
	by := q.Get("sort") // latency | baseline
	if by != "baseline" {
		by = "latency"
	}
	minIOPS, _ := strconv.ParseFloat(q.Get("min_iops"), 64)
	array := strings.TrimSpace(q.Get("array"))
	p := page(r)
	if q.Get("limit") == "" {
		p.Limit = 15
	}
	if q.Get("mode") == "wp" {
		s.heatmapWP(w, rng, array, p.Offset, p.Limit)
		return
	}
	kind := q.Get("kind") // "" groups and volumes, pool, port, all
	// One answer per range, every platform: a platform filter reads it too.
	// Long ranges change one cell at a time, so they stay fresh longer.
	all, err := s.heatAll(rng)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if kind != "all" {
		all = &heatmapResp{Range: all.Range, Cell: all.Cell, Cells: all.Cells, Errors: all.Errors, Rows: heatKind(all.Rows, kind)}
	}
	if platform != "" {
		all = &heatmapResp{Range: all.Range, Cell: all.Cell, Cells: all.Cells, Errors: all.Errors, Rows: heatPlatform(all.Rows, platform)}
	}
	if array != "" {
		all = &heatmapResp{Range: all.Range, Cell: all.Cell, Cells: all.Cells, Errors: all.Errors, Rows: heatArray(all.Rows, array)}
	}
	writeJSON(w, pickRows(all, by, minIOPS, p.Offset, p.Limit))
}

// heatAll is the cached answer of one range: every platform and row kind.
func (s *Server) heatAll(rng string) (*heatmapResp, error) {
	return s.heatCache.getTTL(rng, heatTTL[rng], func() (*heatmapResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		resp := s.loadHeatmap(ctx, rng, "", time.Now())
		if len(resp.Rows) == 0 && len(resp.Errors) > 0 {
			return nil, errors.New(strings.Join(resp.Errors, "; "))
		}
		return resp, nil
	})
}

// heatTTL: how long a range's answer is fresh (the 24-hour one uses cacheTTL).
var heatTTL = map[string]time.Duration{"24h": cacheTTL, "7d": 15 * time.Minute, "30d": time.Hour}

// heatKind keeps one kind of row ("" groups and volumes, "pool", "port"). It copies.
func heatKind(rows []HeatRow, kind string) []HeatRow {
	out := []HeatRow{}
	for _, r := range rows {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// heatPlatform keeps one platform's rows. It copies: the cached answer is shared.
func heatPlatform(rows []HeatRow, platform string) []HeatRow {
	out := []HeatRow{}
	for _, r := range rows {
		if r.Platform == platform {
			out = append(out, r)
		}
	}
	return out
}

// heatArray keeps the rows of one array: a PowerMax serial (full, or its
// last digits as the UI shows them, "0786" for 000120000786), an ONTAP
// cluster or a PowerFlex system name. Case is ignored. It copies: the
// cached answer is shared.
func heatArray(rows []HeatRow, array string) []HeatRow {
	a := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(array), "…"))
	out := []HeatRow{}
	for _, r := range rows {
		ra := strings.ToLower(r.Array)
		if ra == a || (r.Platform == "powermax" && len(a) >= 3 && strings.HasSuffix(ra, a)) {
			out = append(out, r)
		}
	}
	return out
}

// pickRows hides cells under minIOPS, scores, sorts worst first and pages.
// Sorted by baseline, rows without a baseline (a fresh install has none for
// four weeks) are kept and go after every row with a ratio, by latency.
// It copies: the cached answer is shared.
func pickRows(all *heatmapResp, by string, minIOPS float64, offset, limit int) *heatmapResp {
	out := &heatmapResp{Range: all.Range, Cell: all.Cell, Cells: all.Cells, Errors: all.Errors, Rows: []HeatRow{}, RatioFloorMs: ratioFloorMs,
		Mode: all.Mode, Unit: all.Unit, Notes: all.Notes}
	var rows []HeatRow
	for _, r := range all.Rows {
		c := r
		c.Latency = make([]*float64, len(r.Latency))
		hasBase := r.Baseline != nil && *r.Baseline > 0
		worst, ratio := 0.0, 0.0
		for i, v := range r.Latency {
			if v == nil || (minIOPS > 0 && (r.IOPS[i] == nil || *r.IOPS[i] < minIOPS)) {
				continue
			}
			c.Latency[i] = v
			worst = math.Max(worst, *v)
			if by == "baseline" && hasBase {
				score := normRatio(*v, *r.Baseline)
				// What is off normal now outranks a routine peak earlier in the window:
				// the last two cells count ten times.
				if i >= len(r.Latency)-2 && score >= 2 {
					score *= 10
				}
				ratio = math.Max(ratio, score)
			}
		}
		if worst == 0 {
			continue
		}
		if heatSilent(r.Latency, r.IOPS) {
			out.Silent++
		}
		if last := c.Latency[len(c.Latency)-1]; last != nil && *last >= heatOffMs {
			if !hasBase {
				out.SlowNoNormal++
			} else if *last >= 2**r.Baseline {
				out.OffNow++
			}
		}
		c.Worst = worst
		if by == "baseline" {
			if hasBase {
				c.Worst = ratio
			} else {
				c.BaselineMissing = true
				out.BaselineMissing++
			}
		}
		rows = append(rows, c)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].BaselineMissing != rows[j].BaselineMissing {
			return !rows[i].BaselineMissing
		}
		return rows[i].Worst > rows[j].Worst
	})
	out.Total = len(rows)
	if offset < len(rows) {
		out.Rows = rows[offset:min(len(rows), offset+limit)]
	}
	return out
}

// heatSilent: some cell has a number and the last two have none. An object
// whose IOPS series still answers in the last two cells (0 included) is idle,
// not silent: Unisphere sends no response time and Harvest drops latency
// samples when there is no I/O.
func heatSilent(lat, iops []*float64) bool {
	n := len(lat)
	if n < 3 || lat[n-1] != nil || lat[n-2] != nil {
		return false
	}
	if m := len(iops); m == n && (iops[m-1] != nil || iops[m-2] != nil) {
		return false
	}
	for _, v := range lat[:n-2] {
		if v != nil {
			return true
		}
	}
	return false
}

// loadHeatmap reads every platform side by side (one platform= filter
// reads the same cached answer). Stored baselines (the collector's
// 4-week medians) stand in for the 28-day median where they exist: that
// query was most of a cold heatmap's 1.5-2 s at full scale.
func (s *Server) loadHeatmap(ctx context.Context, rng, platform string, now time.Time) *heatmapResp {
	span, cell := heatRanges[rng][0], heatRanges[rng][1]
	end := now.Truncate(cell)
	start := end.Add(-span + cell)
	resp := &heatmapResp{Range: rng, Cell: cell.String()}
	for t := start; !t.After(end); t = t.Add(cell) {
		resp.Cells = append(resp.Cells, t.Unix())
	}
	idx := map[int64]int{}
	for i, t := range resp.Cells {
		idx[t] = i
	}
	win := strconv.Itoa(int(cell.Seconds())) + "s"
	stored, _ := s.storedNormals(ctx) // kind\x00system\x00id; none yet: computed below
	type part struct {
		lat, iops, base []Series
		norms           map[string]float64 // stored baselines keyed like heatRows' rows
		errs            [3]error
	}
	parts := make([]part, len(heatSources))
	var loads []func()
	for i, src := range heatSources {
		if platform != "" && src.Platform != platform {
			continue
		}
		by := strings.Join(src.By, ", ")
		p := &parts[i]
		if src.BaseKind != "" {
			for k, v := range stored {
				if kind, rest, _ := strings.Cut(k, "\x00"); kind == src.BaseKind {
					if p.norms == nil {
						p.norms = map[string]float64{}
					}
					p.norms[rest] = v
				}
			}
		}
		// A cell at t covers [t, t+cell): the query evaluates at its end.
		loads = append(loads,
			func() {
				p.lat, p.errs[0] = s.Metrics.QueryRange(ctx, fmt.Sprintf("max by (%s) (max_over_time(%s[%s]))%s", by, src.Latency, win, src.Post), start.Add(cell), end.Add(cell), cell)
			},
			func() {
				p.iops, p.errs[1] = s.Metrics.QueryRange(ctx, src.iopsQuery(by, win), start.Add(cell), end.Add(cell), cell)
			})
		if p.norms == nil {
			loads = append(loads, func() {
				p.base, p.errs[2] = s.Metrics.QueryRange(ctx, "("+norm28(fmt.Sprintf("max by (%s) (quantile_over_time(0.5, %s[28d]))", by, src.Latency))+")"+src.Post, end, end, time.Hour)
			})
		}
	}
	parallel(loads...)
	for i, src := range heatSources {
		if platform != "" && src.Platform != platform {
			continue
		}
		p := &parts[i]
		if err := errors.Join(p.errs[:]...); err != nil {
			resp.Errors = append(resp.Errors, fmt.Sprintf("%s: %v", strings.TrimSpace(src.Platform+" "+src.Kind), err))
			continue
		}
		rows := heatRows(src, src.key, p.lat, p.iops, p.base, idx, len(resp.Cells), cell)
		if p.norms != nil {
			for j := range rows {
				if v, ok := p.norms[rows[j].Array+"\x00"+rows[j].Name]; ok {
					v := v
					rows[j].Baseline = &v
				}
			}
		}
		resp.Rows = append(resp.Rows, rows...)
	}
	return resp
}

func heatRows(src heatSource, key func(map[string]string) string, lat, iops, base []Series, idx map[int64]int, n int, cell time.Duration) []HeatRow {
	rows := map[string]*HeatRow{}
	var order []string
	get := func(l map[string]string) *HeatRow {
		k := key(l)
		if r, ok := rows[k]; ok {
			return r
		}
		names := make([]string, 0, len(src.By)-1)
		for _, b := range src.By[1 : len(src.By)-1] {
			names = append(names, l[b])
		}
		names = append(names, l[src.By[len(src.By)-1]])
		r := &HeatRow{Platform: src.Platform, Kind: src.Kind, Array: l[src.By[0]], Name: strings.Join(names, "/"), Latency: make([]*float64, n), IOPS: make([]*float64, n)}
		rows[k] = r
		order = append(order, k)
		return r
	}
	put := func(dst []*float64, pts [][2]float64, scale float64) {
		for _, p := range pts {
			if i, ok := idx[int64(p[0])-int64(cell.Seconds())]; ok {
				v := p[1] * scale
				dst[i] = &v
			}
		}
	}
	for _, s := range lat {
		put(get(s.Labels).Latency, s.Points, src.Scale)
	}
	for _, s := range iops {
		if r, ok := rows[key(s.Labels)]; ok {
			put(r.IOPS, s.Points, 1)
		}
	}
	for _, s := range base {
		if r, ok := rows[key(s.Labels)]; ok && len(s.Points) > 0 {
			v := s.Points[len(s.Points)-1][1] * src.Scale
			r.Baseline = &v
		}
	}
	out := make([]HeatRow, 0, len(order))
	for _, k := range order {
		out = append(out, *rows[k])
	}
	return out
}
