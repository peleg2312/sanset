package api

// Recurring patterns beside the heatmap (docs/heatmap.md): cells that are
// hot at the same hour of the week in at least 3 of the last 4 weeks, such as
// "every day 01:00-04:00" (a backup window) or "every Sunday 02:00-04:00".
// Weeks are counted on the wall clock (seasonBack, as the hour-of-week
// normals of docs/anomaly.md), so a DST change does not shift the hour.
//
// Only rows with a peak in the 7-day heatmap are checked (at most
// patMaxRows), with one hourly range read over 4 weeks per platform and row
// kind. Built at most hourly and warmed; filters run on the cached answer.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	patWeeks   = 4   // weeks looked at
	patNeed    = 3   // weeks a cell must be hot in
	patMaxRows = 300 // rows checked, the most peaky of the 7-day heatmap
	patFloorMs = 1.0 // a cell under this is never hot
	patBusyMax = 0.4 // a row hot in more than this share of its hours is busy, not patterned
	patTTL     = time.Hour
)

// HeatPattern is one recurring hot window of one row.
type HeatPattern struct {
	Platform, Kind, Array, Name string
	When                        string // "every day 01:00-04:00"
	Days                        []int  // weekdays, 0 = Sunday
	From, To                    int    // local hours, To exclusive (24 = midnight)
	Weeks                       int    // of the last patWeeks it happened in (the fewest of its hours)
	PeakMs, NormalMs            float64
	Note                        string `json:",omitempty"` // "likely a backup or batch window"
}

type heatPatternsResp struct {
	Patterns []HeatPattern
	Total    int
	Checked  int // rows read
	Weeks    int // weeks looked at
	// HistoryWeeks: the most weeks of data any checked row has; under patNeed
	// nothing can repeat yet.
	HistoryWeeks int
	Errors       []string `json:",omitempty"`
	all          []HeatPattern
}

func (s *Server) heatPatterns(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	all, err := s.heatPatCache.getTTL("all", patTTL, func() (*heatPatternsResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return s.loadHeatPatterns(ctx, time.Now())
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	q := r.URL.Query()
	lim := intParam(r, "limit", 20, 500)
	kind, kindSet := q.Get("kind"), q.Has("kind")
	out := &heatPatternsResp{Checked: all.Checked, Weeks: all.Weeks, HistoryWeeks: all.HistoryWeeks, Errors: all.Errors, Patterns: []HeatPattern{}}
	var keep []HeatPattern
	for _, p := range all.all {
		if (q.Get("platform") != "" && p.Platform != q.Get("platform")) || (kindSet && kind != "all" && p.Kind != kind) {
			continue
		}
		if a := q.Get("array"); a != "" && len(heatArray([]HeatRow{{Platform: p.Platform, Array: p.Array}}, a)) == 0 {
			continue
		}
		keep = append(keep, p)
	}
	out.Total = len(keep)
	out.Patterns = append(out.Patterns, keep[:min(len(keep), lim)]...)
	writeJSON(w, out)
}

// loadHeatPatterns picks the peaky rows of the 7-day heatmap and reads their
// hourly highs over the last 4 weeks.
func (s *Server) loadHeatPatterns(ctx context.Context, now time.Time) (*heatPatternsResp, error) {
	week, err := s.heatAll("7d")
	if err != nil {
		return nil, err
	}
	cands := patCandidates(week.Rows, patMaxRows)
	resp := &heatPatternsResp{Weeks: patWeeks, Checked: len(cands), Errors: week.Errors}
	// Whole local hours (a zone off by a half hour still gets 02:00-03:00 cells).
	lt := now.In(time.Local)
	end := time.Date(lt.Year(), lt.Month(), lt.Day(), lt.Hour(), 0, 0, 0, time.Local)
	start := end.Add(-seasonBack(now, patWeeks, 7*24*time.Hour) + time.Hour)
	type job struct {
		src  heatSource
		rows map[string]HeatRow
		res  []Series
		err  error
	}
	var jobs []*job
	for _, src := range heatSources {
		rows := map[string]HeatRow{}
		for _, r := range cands {
			if r.Platform == src.Platform && r.Kind == src.Kind {
				if l, ok := heatLabels(src, r); ok {
					rows[src.key(l)] = r
				}
			}
		}
		if len(rows) > 0 {
			jobs = append(jobs, &job{src: src, rows: rows})
		}
	}
	var loads []func()
	for _, j := range jobs {
		loads = append(loads, func() {
			q := fmt.Sprintf("max by (%s) (max_over_time(%s[1h]))%s", strings.Join(j.src.By, ", "), patSelector(j.src, j.rows), j.src.Post)
			j.res, j.err = s.Metrics.QueryRange(ctx, q, start, end, time.Hour)
		})
	}
	parallel(loads...)
	for _, j := range jobs {
		if j.err != nil {
			resp.Errors = append(resp.Errors, fmt.Sprintf("%s: %v", strings.TrimSpace(j.src.Platform+" "+j.src.Kind), j.err))
			continue
		}
		for _, x := range j.res {
			row, ok := j.rows[j.src.key(x.Labels)]
			if !ok {
				continue
			}
			pts := make([][2]float64, 0, len(x.Points))
			for _, p := range x.Points {
				// A point at t is the hour before it.
				pts = append(pts, [2]float64{p[0] - 3600, p[1] * j.src.Scale})
			}
			wins, normal, weeks := recurring(pts, now, patFloorMs)
			resp.HistoryWeeks = max(resp.HistoryWeeks, weeks)
			for _, w := range wins {
				resp.all = append(resp.all, HeatPattern{Platform: row.Platform, Kind: row.Kind, Array: row.Array, Name: row.Name,
					When: patWhen(w.days, w.from, w.to), Days: w.days, From: w.from, To: w.to, Weeks: w.weeks,
					PeakMs: round2(w.peak), NormalMs: round2(normal), Note: patNote(w.days, w.from, w.to)})
			}
		}
	}
	sort.SliceStable(resp.all, func(i, j int) bool {
		a, b := resp.all[i], resp.all[j]
		if a.Weeks != b.Weeks {
			return a.Weeks > b.Weeks
		}
		ra, rb := normRatio(a.PeakMs, a.NormalMs), normRatio(b.PeakMs, b.NormalMs)
		if ra != rb {
			return ra > rb
		}
		return a.Array+a.Name < b.Array+b.Name
	})
	resp.Total = len(resp.all)
	return resp, nil
}

// patCandidates: rows whose cells went at least twice their usual (the
// median of their cells, floored) and over patFloorMs, earlier in the week
// and back again. Rows hot in several separate runs come first (a daily job
// shows up 7 times in the 7-day heatmap, an incident once), then the
// peakiest. A row hot only in its last cells is an incident now, not a candidate.
func patCandidates(rows []HeatRow, n int) []HeatRow {
	type c struct {
		r     HeatRow
		runs  int
		score float64
	}
	var cs []c
	for _, r := range rows {
		var vals []float64
		peak := 0.0
		for _, v := range r.Latency {
			if v != nil {
				vals = append(vals, *v)
				peak = math.Max(peak, *v)
			}
		}
		if len(vals) < 3 || peak < patFloorMs {
			continue
		}
		med := median(vals)
		thr := math.Max(2*math.Max(med, ratioFloorMs), patFloorMs)
		runs, in := 0, false
		for i, v := range r.Latency {
			hot := v != nil && *v >= thr
			if hot && !in && i < len(r.Latency)-1 {
				runs++
			}
			in = hot
		}
		if runs > 0 {
			cs = append(cs, c{r, runs, normRatio(peak, med)})
		}
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if a, b := min(cs[i].runs, 7), min(cs[j].runs, 7); a != b {
			return a > b
		}
		return cs[i].score > cs[j].score
	})
	out := make([]HeatRow, 0, min(n, len(cs)))
	for _, x := range cs[:min(n, len(cs))] {
		out = append(out, x.r)
	}
	return out
}

// heatLabels turns a row back into its source labels (Name joins the middle
// labels with "/").
func heatLabels(src heatSource, r HeatRow) (map[string]string, bool) {
	parts := strings.SplitN(r.Name, "/", len(src.By)-1)
	if len(parts) != len(src.By)-1 {
		return nil, false
	}
	l := map[string]string{src.By[0]: r.Array}
	for i, b := range src.By[1:] {
		l[b] = parts[i]
	}
	return l, true
}

// patSelector limits the source's metric to the rows asked: one regex per
// label (a few extra series may match; they are dropped by key).
func patSelector(src heatSource, rows map[string]HeatRow) string {
	vals := make([]map[string]bool, len(src.By))
	for i := range vals {
		vals[i] = map[string]bool{}
	}
	for _, r := range rows {
		l, _ := heatLabels(src, r)
		for i, b := range src.By {
			vals[i][l[b]] = true
		}
	}
	var ms []string
	for i, b := range src.By {
		var vs []string
		for v := range vals[i] {
			vs = append(vs, regexp.QuoteMeta(v))
		}
		sort.Strings(vs)
		ms = append(ms, b+"=~"+strconv.Quote(strings.Join(vs, "|")))
	}
	return src.Latency + "{" + strings.Join(ms, ",") + "}"
}

// patWin is one recurring window: the same hours on some weekdays.
type patWin struct {
	days     []int
	from, to int
	weeks    int
	peak     float64
}

// recurring finds the hours of the week that were hot in at least patNeed of
// the last patWeeks weeks. pts are (hour start, value). Hot = at least twice
// the row's median (floored at ratioFloorMs) and at least floor. A row hot in
// most of its hours is busy, not patterned: nothing is returned for it.
// weeks is how many of the weeks had any data.
func recurring(pts [][2]float64, now time.Time, floor float64) (wins []patWin, normal float64, weeks int) {
	vals := make([]float64, 0, len(pts))
	for _, p := range pts {
		if !math.IsNaN(p[1]) {
			vals = append(vals, p[1])
		}
	}
	if len(vals) == 0 {
		return nil, 0, 0
	}
	normal = median(vals)
	thr := math.Max(2*math.Max(normal, ratioFloorMs), floor)
	var bound [patWeeks + 1]int64
	for k := range bound {
		bound[k] = now.Add(-seasonBack(now, k, 7*24*time.Hour)).Unix()
	}
	var hot, has [7 * 24]uint8
	var peak [7 * 24]float64
	var weekHas uint8
	nHot, nAll := 0, 0
	for _, p := range pts {
		if math.IsNaN(p[1]) {
			continue
		}
		t := int64(p[0])
		k := 0
		for w := 1; w <= patWeeks; w++ {
			if t >= bound[w] && t < bound[w-1] {
				k = w
				break
			}
		}
		if k == 0 {
			continue
		}
		lt := time.Unix(t, 0).In(time.Local)
		slot := int(lt.Weekday())*24 + lt.Hour()
		bit := uint8(1) << (k - 1)
		has[slot] |= bit
		weekHas |= bit
		nAll++
		if p[1] >= thr {
			hot[slot] |= bit
			peak[slot] = math.Max(peak[slot], p[1])
			nHot++
		}
	}
	weeks = bits.OnesCount8(weekHas)
	if weeks < patNeed || nAll == 0 || float64(nHot) > patBusyMax*float64(nAll) {
		return nil, normal, weeks
	}
	type span struct{ from, to int }
	group := map[span]*patWin{}
	var order []span
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; {
			if bits.OnesCount8(hot[d*24+h]) < patNeed {
				h++
				continue
			}
			from := h
			wk, pk := patWeeks, 0.0
			for h < 24 && bits.OnesCount8(hot[d*24+h]) >= patNeed {
				wk = min(wk, bits.OnesCount8(hot[d*24+h]))
				pk = math.Max(pk, peak[d*24+h])
				h++
			}
			if from == 0 && h == 24 {
				continue // hot all day: busy that day, not a window
			}
			sp := span{from, h}
			g := group[sp]
			if g == nil {
				g = &patWin{from: from, to: h, weeks: wk}
				group[sp] = g
				order = append(order, sp)
			}
			g.days = append(g.days, d)
			g.weeks = min(g.weeks, wk)
			g.peak = math.Max(g.peak, pk)
		}
	}
	for _, sp := range order {
		wins = append(wins, *group[sp])
	}
	return wins, normal, weeks
}

var dayNames = [7]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}

// patWhen: "every day 01:00-04:00", "weekdays 08:00-09:00", "every Sunday 02:00-04:00".
func patWhen(days []int, from, to int) string {
	hours := fmt.Sprintf("%02d:00-%02d:00", from, to)
	set := map[int]bool{}
	for _, d := range days {
		set[d] = true
	}
	switch {
	case len(set) == 7:
		return "every day " + hours
	case len(set) == 5 && !set[0] && !set[6]:
		return "weekdays " + hours
	case len(set) == 2 && set[0] && set[6]:
		return "weekends " + hours
	}
	var names []string
	for _, d := range days {
		names = append(names, dayNames[d])
	}
	if len(names) > 1 {
		return "every " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " " + hours
	}
	return "every " + names[0] + " " + hours
}

// patNote guesses what a window is, only where the guess is usual.
func patNote(days []int, from, to int) string {
	switch {
	case from >= 20 || to <= 7:
		return "likely a backup or batch window"
	case from >= 7 && to <= 10 && len(days) >= 5:
		return "likely the morning start (logins, boot storms)"
	}
	return ""
}
