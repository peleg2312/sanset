package api

// Write-pending colouring for the heatmap (?mode=wp, docs/heatmap.md):
// PowerMax only. A storage group's cell is its write-pending slots against
// its own limit (Unisphere StorageGroup WPCount / MaxWPThreshold, the deep
// fields the collector already stores); the array row is the share of cache
// held by writes not yet destaged (Array PercentCacheWP). Near the limit
// PowerMax delays host writes, which the latency view shows only after.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// heatWPName is the array row's name in write-pending mode.
const heatWPName = "Cache, whole array"

func (s *Server) heatmapWP(w http.ResponseWriter, rng, array string, offset, limit int) {
	all, err := s.heatCache.getTTL(rng+"/wp", heatTTL[rng], func() (*heatmapResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		resp := s.loadHeatWP(ctx, rng, time.Now())
		if len(resp.Rows) == 0 && len(resp.Errors) > 0 {
			return nil, errors.New(strings.Join(resp.Errors, "; "))
		}
		return resp, nil
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if array != "" {
		c := *all
		c.Rows = heatArray(all.Rows, array)
		all = &c
	}
	// No IOPS filter in this mode: write pending matters most when I/O is high anyway.
	writeJSON(w, pickRows(all, "latency", 0, offset, limit))
}

// loadHeatWP reads write pending per cell: the array's % of cache, and each
// group's slots against its own limit where Unisphere sends both.
func (s *Server) loadHeatWP(ctx context.Context, rng string, now time.Time) *heatmapResp {
	span, cell := heatRanges[rng][0], heatRanges[rng][1]
	end := now.Truncate(cell)
	start := end.Add(-span + cell)
	resp := &heatmapResp{Range: rng, Cell: cell.String(), Mode: "wp", Unit: "%"}
	for t := start; !t.After(end); t = t.Add(cell) {
		resp.Cells = append(resp.Cells, t.Unix())
	}
	idx := map[int64]int{}
	for i, t := range resp.Cells {
		idx[t] = i
	}
	win := strconv.Itoa(int(cell.Seconds())) + "s"
	var arr, cnt, thr []Series
	var errs [3]error
	parallel(
		func() {
			arr, errs[0] = s.Metrics.QueryRange(ctx, fmt.Sprintf("max by (array) (max_over_time(sanset_powermax_array_percent_cache_wp[%s]))", win), start.Add(cell), end.Add(cell), cell)
		},
		func() {
			cnt, errs[1] = s.Metrics.QueryRange(ctx, fmt.Sprintf("max by (array, id) (max_over_time(sanset_powermax_storage_group_wp_count[%s]))", win), start.Add(cell), end.Add(cell), cell)
		},
		func() {
			// The limit changes only with the array's cache: the highest over the window.
			thr, errs[2] = s.Metrics.QueryRange(ctx, fmt.Sprintf("max by (array, id) (max_over_time(sanset_powermax_storage_group_max_wp_threshold[%ds]))", int(span.Seconds())), end.Add(cell), end.Add(cell), time.Hour)
		})
	if errs[0] != nil {
		resp.Errors = append(resp.Errors, "PowerMax array write pending: "+errs[0].Error())
	}
	if err := errors.Join(errs[1], errs[2]); err != nil {
		resp.Errors = append(resp.Errors, "PowerMax group write pending: "+err.Error())
	}
	n := len(resp.Cells)
	put := func(r *HeatRow, pts [][2]float64, f func(float64) (float64, bool)) {
		for _, p := range pts {
			if i, ok := idx[int64(p[0])-int64(cell.Seconds())]; ok {
				if v, ok := f(p[1]); ok {
					v = round2(v)
					r.Latency[i] = &v
				}
			}
		}
	}
	newRow := func(kind, array, name string) HeatRow {
		return HeatRow{Platform: "powermax", Kind: kind, Array: array, Name: name, Latency: make([]*float64, n), IOPS: make([]*float64, n)}
	}
	for _, x := range arr {
		r := newRow("array", x.Labels["array"], heatWPName)
		put(&r, x.Points, func(v float64) (float64, bool) { return v, true })
		resp.Rows = append(resp.Rows, r)
	}
	lim := map[string]float64{}
	for _, x := range thr {
		if v, ok := lastPoint(x); ok && v > 0 {
			lim[x.Labels["array"]+"\x00"+x.Labels["id"]] = v
		}
	}
	noLimit := 0
	for _, x := range cnt {
		l := lim[x.Labels["array"]+"\x00"+x.Labels["id"]]
		if l <= 0 {
			noLimit++
			continue
		}
		r := newRow("group", x.Labels["array"], x.Labels["id"])
		put(&r, x.Points, func(v float64) (float64, bool) { return 100 * v / l, true })
		resp.Rows = append(resp.Rows, r)
	}
	resp.Notes = heatWPNotes(len(arr), len(cnt), noLimit)
	return resp
}

// heatWPNotes says what the write-pending view could not show and why.
func heatWPNotes(arrays, groups, noLimit int) []string {
	var out []string
	if arrays == 0 {
		out = append(out, "No array write pending yet (Unisphere Array PercentCacheWP, sanset_powermax_array_percent_cache_wp).")
	}
	switch {
	case groups == 0:
		out = append(out, "Storage groups: Unisphere sent no WPCount (StorageGroup, sanset_powermax_storage_group_wp_count), so only the whole-array cache is shown.")
	case noLimit == groups:
		out = append(out, "Storage groups: Unisphere sent no MaxWPThreshold (only in the full StorageGroup answer), so their share of their limit is not known; only the whole-array cache is shown.")
	case noLimit > 0:
		out = append(out, fmt.Sprintf("%d storage groups have no MaxWPThreshold and are left out.", noLimit))
	}
	return out
}
