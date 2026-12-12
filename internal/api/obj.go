package api

// Object pages (docs/objects.md): one page per thing SANset knows (a NetApp
// volume, aggregate or node, a PowerMax SRP, a PowerFlex pool, a datastore...),
// all in one shape so they read alike: what it is and where it sits (Up), a
// verdict in plain words with links, its numbers now / average / peak / normal
// with limits, history charts, its problems, and the objects below it as
// tables (LUNs, VMs, volumes...). Each kind is one builder in its own file
// (obj_<area>.go) that registers itself in objKinds; GET /api/obj/{kind} with
// the kind's own query parameters answers it, and the UI draws every kind with
// one component (web/src/pages/ObjectPage.tsx at /o/{kind}?...).

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

// ObjLink is one other object, as a link.
type ObjLink struct {
	Kind string // what it is, in words: "Aggregate", "Node", "Array"
	Name string
	Href string `json:",omitempty"`
}

// ObjLine is one sentence of the verdict or a problem, with an optional link.
type ObjLine struct {
	Tone     string `json:",omitempty"` // ok, warn, crit, info
	Text     string
	Href     string `json:",omitempty"`
	LinkText string `json:",omitempty"`
}

// ObjVerdict is the page's answer in plain words: is it fine, and if not why.
type ObjVerdict struct {
	Tone  string // ok, warn, crit, unknown
	Title string
	Case  string    `json:",omitempty"` // a diagnosis cause code, when the page names one (OpenShift PV: diagnose_ocp.go)
	Lines []ObjLine `json:",omitempty"`
}

// ObjFact is one property (QoS policy, size, model...).
type ObjFact struct {
	Label string
	Value string
	Href  string `json:",omitempty"`
	Tone  string `json:",omitempty"`
	Title string `json:",omitempty"` // hover text: where the value comes from
}

// ObjMetric is one number with its history: now, average and peak over the
// range, its normal (median of the last 7 days), and a limit when it has one.
type ObjMetric struct {
	Key, Label string
	Unit       string // ms, us, iops, MB/s, %, bytes, count, ratio, /s
	Group      string // the chart it is drawn on (latency, load, busy, errors...)
	Now        *float64
	Avg        *float64
	Peak       *float64
	PeakAt     int64        `json:",omitempty"` // unix seconds of the peak
	Normal     *float64     `json:",omitempty"`
	Limit      *float64     `json:",omitempty"`
	LimitLabel string       `json:",omitempty"` // "QoS max", "line rate"
	Tone       string       `json:",omitempty"` // ok, warn, crit
	Note       string       `json:",omitempty"` // why the tone, or what it means
	Points     [][2]float64 `json:",omitempty"`
	Lower      bool         `json:",omitempty"` // lower is worse (free space, headroom left)
	// Total: a number of the object itself (its IOPS, MB/s, read or write
	// latency weighted by rate), drawn in the page's Totals row above the tabs.
	Total bool `json:",omitempty"`
	// NormalLo and NormalHi: the usual range, the 10th and 90th percentile of
	// the same 7 days the normal is the median of (drawn as a band).
	NormalLo *float64 `json:",omitempty"`
	NormalHi *float64 `json:",omitempty"`
}

// ObjCapacity is a pool's space at a glance (aggregate, SRP, PowerFlex pool):
// used of size, free, growth a day and days to full, with its daily history,
// from the same numbers and trend as the Capacity page (capacity.go).
type ObjCapacity struct {
	Used, Size, Free float64
	Pct              float64      // used as a percent of size
	Subscribed       float64      `json:",omitempty"` // thin devices' full size (PowerMax)
	PerDay           *float64     `json:",omitempty"` // growth, bytes a day (least squares over Window)
	DaysLeft         *float64     `json:",omitempty"` // nil: not growing, or no trend yet (New)
	New              bool         `json:",omitempty"` // under 7 days of history
	Window           string       // the trend window, "90 days"
	Points           [][2]float64 `json:",omitempty"` // [unix day, highest used that day]
	Tone             string       `json:",omitempty"`
	Note             string       `json:",omitempty"`
	Href             string       `json:",omitempty"` // the pool's forecast on the Capacity page
}

// ObjCol is one table column. Unit "" is text; a unit makes the column numeric.
type ObjCol struct {
	Key, Label string
	Unit       string `json:",omitempty"`
	Title      string `json:",omitempty"`
	// Agg is how the totals row folds the column (obj_totals.go): "sum",
	// "max" (latency, percent: the worst row), or "none". Empty: by unit.
	Agg string `json:",omitempty"`
}

// ObjCell is one table cell.
type ObjCell struct {
	Text string   `json:",omitempty"`
	Num  *float64 `json:",omitempty"`
	Href string   `json:",omitempty"`
	Tone string   `json:",omitempty"`
	Hint string   `json:",omitempty"`
}

// ObjRow is one table row.
type ObjRow struct {
	Cells []ObjCell
	Tone  string `json:",omitempty"`
	// Sub are rows nested under this one (a NetApp FC port's LIFs), drawn
	// indented below it; sorting and filtering move them with their row.
	Sub []ObjRow `json:",omitempty"`
}

// ObjTable is a list of related objects (LUNs in a volume, VMs on a datastore...).
type ObjTable struct {
	Key, Title string
	Note       string `json:",omitempty"`
	Cols       []ObjCol
	Rows       []ObjRow
	Total      int    // rows there are (Rows may hold the first ones only)
	Open       bool   // drawn open; others start folded
	More       string `json:",omitempty"` // a link to the full list
	Tab        string `json:",omitempty"` // the page tab it is drawn on (the UI picks one by Key when empty)
	// Totals is the totals row over ALL Total rows, not only the ones in Rows
	// (obj_totals.go): a sum, or the worst value for latency and percent.
	Totals []ObjCell `json:",omitempty"`
}

// ObjPage is one object page.
type ObjPage struct {
	Kind      string
	KindLabel string // "NetApp volume"
	Concept   string `json:",omitempty"` // the shared idea across vendors: Pool, Container, LUN, Controller... (docs/ui-objects.md)
	ConceptOf string `json:",omitempty"` // one line: what that idea means and its name on the other vendors
	Name      string
	Sub       string    `json:",omitempty"` // one line under the name
	Up        []ObjLink `json:",omitempty"` // what it sits in, outermost first
	Verdict   ObjVerdict
	Facts     []ObjFact      `json:",omitempty"`
	Metrics   []ObjMetric    `json:",omitempty"`
	Problems  []ObjLine      `json:",omitempty"`
	Tables    []ObjTable     `json:",omitempty"`
	Actions   []ObjLink      `json:",omitempty"` // other pages about it (impact, LUN list, array tab)
	Notes     []string       `json:",omitempty"` // what SANset cannot see here
	Series    []ObjSeriesSet `json:",omitempty"` // a line per member (obj_members.go)
	Capacity  *ObjCapacity   `json:",omitempty"` // pools: space, growth and days to full
	Range     string
	// Stale: the numbers on this page come from a source past its stale
	// limit (its array's or system's), with the source and age (obj_stale.go).
	Stale *ObjStale `json:",omitempty"`
}

// objBuilder answers one kind. q holds the kind's own parameters (cluster, svm, volume...).
type objBuilder func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error)

var (
	objMu    sync.RWMutex
	objKinds = map[string]objBuilder{}
)

// regObj registers a kind (called from init in each obj_*.go).
func regObj(kind string, b objBuilder) {
	objMu.Lock()
	defer objMu.Unlock()
	objKinds[kind] = b
}

var errObjNotFound = httpErr{code: http.StatusNotFound, err: errors.New("not found")}

func objBad(msg string) error { return httpErr{code: http.StatusBadRequest, err: errors.New(msg)} }

func (s *Server) objRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/obj/{kind}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		objMu.RLock()
		b := objKinds[r.PathValue("kind")]
		objMu.RUnlock()
		if b == nil {
			return nil, errObjNotFound
		}
		q := r.URL.Query()
		rng := rangeParam(q.Get("range"))
		if rng <= 0 || rng > 30*24*time.Hour {
			rng = 6 * time.Hour
		}
		// The snap wrapper gives 10 s; an object page runs a few dozen small queries.
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		// Identical queries are asked once, and answers kept briefly: a page
		// shares a series between its tile, chart and table, a reload or the
		// next page of the same object reads them again, and a normal (7 days
		// ending hours ago) is read once in minutes (metrics.QueryCache).
		ctx = metrics.WithQueryCache(ctx, &s.objQueries)
		ctx = metrics.WithPartsParallel(ctx, 3) // a member chart's long name list, cut in parts
		// at=<unix seconds>: the range ends then, not now (an incident's
		// window, web/src/components/ObjTotals.tsx). Never in the future.
		if at, err := strconv.ParseInt(q.Get("at"), 10, 64); err == nil && at > 0 && at < time.Now().Unix() {
			ctx = withEvalAt(ctx, time.Unix(at, 0))
		} else {
			// One "now" for the whole page: its reads are of the same moment,
			// and the same read asked twice (a tile and a table) is one query.
			ctx = withEvalAt(ctx, time.Now())
		}
		p, err := b(ctx, s, t, q, rng)
		if err != nil {
			return nil, err
		}
		s.objAddMembers(ctx, t, r.PathValue("kind"), q, p, rng)
		objFinishTotals(p)
		if c, ok := objConcepts[r.PathValue("kind")]; ok && p.Concept == "" {
			p.Concept, p.ConceptOf = c[0], c[1]
		}
		if p.Range == "" {
			p.Range = rng.String()
		}
		if p.Verdict.Tone == "" {
			p.Verdict = objVerdictFrom(p)
		}
		if s.Metrics != nil {
			if f, err := s.loadFreshness(); err == nil && f.Error == "" {
				p.markStale(f.objStaleOf(r.PathValue("kind"), q))
			}
		}
		if s.gameBlind {
			blindObj(p) // a detective game day: the numbers, not SANset's reading of them
		}
		return p, nil
	}))
}

// blindObj takes SANset's own reading off an object page for a detective game
// day (gameday_routes.go): the verdict, the problem sentences and the notes
// that say why a number is bad. Numbers, tones, tables and links stay.
func blindObj(p *ObjPage) {
	tone := p.Verdict.Tone
	if tone != "ok" {
		tone = "unknown"
	}
	p.Verdict = ObjVerdict{Tone: tone, Title: "Detective game: SANset keeps its reading to itself here. The numbers below are real for this game."}
	p.Problems = nil
	for i := range p.Metrics {
		p.Metrics[i].Note = ""
	}
	// A table's "Why it is marked" column ("rebuilding", "headroom past the
	// optimal point") is a reading too: its cells go, the numbers stay.
	for i := range p.Tables {
		tb := &p.Tables[i]
		for c, col := range tb.Cols {
			if col.Key != "why" {
				continue
			}
			var clear func(rows []ObjRow)
			clear = func(rows []ObjRow) {
				for r := range rows {
					if c < len(rows[r].Cells) {
						rows[r].Cells[c].Text, rows[r].Cells[c].Hint = "", ""
					}
					clear(rows[r].Sub)
				}
			}
			clear(tb.Rows)
		}
	}
}

// objGo runs f now, beside the caller, and returns a wait for it: a
// builder starts its slow reads (the metrics tiles, a table's numbers)
// first and reads SQLite and its other numbers meanwhile. A panic in f is
// logged and ends f only.
func objGo(f func()) (wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer logx.Recover("obj:go")
		f()
	}()
	return func() { <-done }
}

// objMetricsGo is objMetrics started now; the returned func waits for it.
func (s *Server) objMetricsGo(ctx context.Context, specs []metricSpec, rng time.Duration) func() []ObjMetric {
	var res []ObjMetric
	wait := objGo(func() { res = s.objMetrics(ctx, specs, rng) })
	return func() []ObjMetric { wait(); return res }
}

// objHref is the UI address of an object page: /o/<kind>?k=v...
func objHref(kind string, kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			v.Set(kv[i], kv[i+1])
		}
	}
	return "/o/" + kind + "?" + v.Encode()
}

// metricSpec is one number to read for a page: Q must answer one series
// (wrap it in sum/max). Scale multiplies every value (µs -> ms: 0.001).
type metricSpec struct {
	Key, Label, Unit, Group string
	Q                       string
	Scale                   float64
	Warn, Bad               float64 // tone at or over these (0: none)
	Limit                   float64 // 0: none
	LimitLabel              string
	Note                    string
	Lower                   bool // lower is worse
	NoNormal                bool
	Keep0                   bool // show it even when the source has no samples (as "no data")
	Max                     bool // several answered series fold by max (a "worst of"), not by sum
	// Of, when set, makes the value Q as a percent of Of, divided here point
	// by point (headroom used = current / optimal point): no arithmetic in
	// the PromQL, so every metrics store (and the demo) answers alike.
	Of string
	// Total: the object's own number, drawn in the Totals row (ObjMetric.Total).
	Total bool
	// NormalOf, when set, is the metric's normal instead of the median of
	// the 7 days before the range: THE normal of a storage object's write
	// latency (normal.go), so the page says the same "× its normal" as the
	// array page and the health score. note says whose normal it is when
	// that is not obvious ("of vol_x, the slowest volume now"); ok false
	// leaves the metric with no normal (too young to have one).
	NormalOf func(ctx context.Context) (v float64, note string, ok bool)
}

// wavgQ is the latency of a set of members weighted by their rate: the sum
// of latency times rate over the sum of rate, one series computed by the
// metrics store (so a pool of 2,000 volumes answers one line, not 2,000).
// lat and rate must answer one series per member with the same labels
// (wrap both in the same "max by (...)"). The demo's fake store knows this
// exact shape (internal/demo/weighted.go).
func wavgQ(lat, rate string) string {
	return "sum(" + lat + " * " + rate + ") / sum(" + rate + ")"
}

// objMetrics reads every spec over rng (history, now, average, peak) and its
// normal (median of the 7 days before the range). Specs the metrics database
// has no samples for are left out unless Keep0, so a page shows only what its
// sources send.
func (s *Server) objMetrics(ctx context.Context, specs []metricSpec, rng time.Duration) []ObjMetric {
	if s.Metrics == nil || len(specs) == 0 {
		return nil
	}
	end := evalAt(ctx)
	step := max(rng/240, time.Minute).Truncate(time.Minute)
	out := make([]ObjMetric, len(specs))
	have := make([]bool, len(specs))
	var fns []func()
	for i, sp := range specs {
		fns = append(fns, func() {
			sc := sp.Scale
			if sc == 0 {
				sc = 1
			}
			m := ObjMetric{Key: sp.Key, Label: sp.Label, Unit: sp.Unit, Group: sp.Group, Note: sp.Note, LimitLabel: sp.LimitLabel, Lower: sp.Lower, Total: sp.Total}
			if sp.Limit > 0 {
				m.Limit = fp(sp.Limit)
			}
			merge := objMerge(sp)
			ser, err := s.objRange(ctx, sp, end.Add(-rng), end, step)
			if err == nil && len(ser) > 0 {
				pts := merge(ser, sc)
				if len(pts) > 0 {
					have[i] = true
					m.Points = pts
					var sum float64
					peak, at := math.Inf(-1), 0.0
					for _, p := range pts {
						sum += p[1]
						if (!sp.Lower && p[1] > peak) || (sp.Lower && (peak == math.Inf(-1) || p[1] < peak)) {
							peak, at = p[1], p[0]
						}
					}
					m.Now = fp(pts[len(pts)-1][1])
					m.Avg = fp(sum / float64(len(pts)))
					m.Peak, m.PeakAt = fp(peak), int64(at)
				}
			}
			if have[i] && !sp.NoNormal && (sp.NormalOf == nil || sp.Total) {
				nend := end.Add(-rng)
				if ns, err := s.objRange(ctx, sp, nend.Add(-7*24*time.Hour), nend, time.Hour); err == nil {
					npts := merge(ns, sc)
					if v := objMedian(npts); v != nil {
						m.Normal = v
						if sp.Total {
							m.NormalLo, m.NormalHi = objQuantile(npts, 0.1), objQuantile(npts, 0.9)
						}
					}
				}
			}
			if have[i] && !sp.NoNormal && sp.NormalOf != nil {
				m.Normal = nil
				if v, note, ok := sp.NormalOf(ctx); ok {
					m.Normal = fp(v)
					if note != "" {
						sp.Note = joinNote(note, sp.Note)
					}
					// The usual range stays the 7 days' one, widened to hold the normal.
					if m.NormalLo != nil && *m.NormalLo > v {
						m.NormalLo = fp(v)
					}
					if m.NormalHi != nil && *m.NormalHi < v {
						m.NormalHi = fp(v)
					}
				} else {
					m.NormalLo, m.NormalHi = nil, nil
				}
			}
			m.Tone, m.Note = metricTone(m, sp)
			out[i] = m
		})
	}
	parallel(fns...)
	var res []ObjMetric
	for i := range out {
		if have[i] || specs[i].Keep0 {
			res = append(res, out[i])
		}
	}
	return res
}

// objRange reads a spec's series over start..end: Q, or Q as a percent of Of.
func (s *Server) objRange(ctx context.Context, sp metricSpec, start, end time.Time, step time.Duration) ([]metrics.Series, error) {
	ser, err := s.Metrics.QueryRange(ctx, sp.Q, start, end, step)
	if err != nil || sp.Of == "" || len(ser) == 0 {
		return ser, err
	}
	of, err := s.Metrics.QueryRange(ctx, sp.Of, start, end, step)
	if err != nil {
		return nil, err
	}
	return []metrics.Series{{Points: linePctOf(objMerge(sp)(ser, 1), objMerge(metricSpec{Q: sp.Of})(of, 1))}}, nil
}

// linePctOf is a as a percent of b at the times both have a value (b > 0).
func linePctOf(a, b [][2]float64) [][2]float64 {
	bv := make(map[float64]float64, len(b))
	for _, p := range b {
		bv[p[0]] = p[1]
	}
	out := make([][2]float64, 0, len(a))
	for _, p := range a {
		if d, ok := bv[p[0]]; ok && d > 0 {
			out = append(out, [2]float64{p[0], p[1] / d * 100})
		}
	}
	return out
}

// objMerge is how a metric's answered series fold into one line, the same
// for the range and for its normal: a max(...) answered as several series is
// their max. The normal summed them while the line took the max, so a node's
// busiest FC port read "normal 141%" beside 44% now.
func objMerge(sp metricSpec) func([]metrics.Series, float64) [][2]float64 {
	if sp.Max || strings.HasPrefix(sp.Q, "max(") {
		return func(ser []metrics.Series, sc float64) [][2]float64 {
			if len(ser) == 1 && !sp.Max {
				return mergeSeries(ser, sc)
			}
			return mergeSeriesMax(ser, sc)
		}
	}
	return mergeSeries
}

// mergeSeries folds several answered series into one by time (sum), scaled.
func mergeSeries(ser []metrics.Series, sc float64) [][2]float64 {
	if len(ser) == 1 {
		out := make([][2]float64, 0, len(ser[0].Points))
		for _, p := range ser[0].Points {
			if !math.IsNaN(p[1]) && !math.IsInf(p[1], 0) {
				out = append(out, [2]float64{p[0], p[1] * sc})
			}
		}
		return out
	}
	by := map[float64]float64{}
	for _, x := range ser {
		for _, p := range x.Points {
			if !math.IsNaN(p[1]) && !math.IsInf(p[1], 0) {
				by[p[0]] += p[1] * sc
			}
		}
	}
	out := make([][2]float64, 0, len(by))
	for t, v := range by {
		out = append(out, [2]float64{t, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// mergeSeriesMax folds several answered series into one by time (max), scaled.
func mergeSeriesMax(ser []metrics.Series, sc float64) [][2]float64 {
	by := map[float64]float64{}
	for _, x := range ser {
		for _, p := range x.Points {
			if math.IsNaN(p[1]) || math.IsInf(p[1], 0) {
				continue
			}
			if v, ok := by[p[0]]; !ok || p[1]*sc > v {
				by[p[0]] = p[1] * sc
			}
		}
	}
	out := make([][2]float64, 0, len(by))
	for t, v := range by {
		out = append(out, [2]float64{t, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

func objMedian(pts [][2]float64) *float64 {
	if len(pts) < 3 {
		return nil
	}
	v := make([]float64, len(pts))
	for i, p := range pts {
		v[i] = p[1]
	}
	sort.Float64s(v)
	return fp(v[len(v)/2])
}

// objQuantile is the q-th quantile (0..1) of the values, nil under 3 points.
func objQuantile(pts [][2]float64, q float64) *float64 {
	if len(pts) < 3 {
		return nil
	}
	v := make([]float64, len(pts))
	for i, p := range pts {
		v[i] = p[1]
	}
	sort.Float64s(v)
	return fp(v[min(len(v)-1, int(q*float64(len(v))))])
}

// objCapacityOf is a pool's capacity tile from its Capacity page entry, nil
// when the pool has no size. href is the pool's forecast.
func objCapacityOf(p *Pool) *ObjCapacity {
	if p == nil || p.Total <= 0 {
		return nil
	}
	c := &ObjCapacity{Used: p.Used, Size: p.Total, Free: max(0, p.Total-p.Used), Pct: p.Used / p.Total * 100,
		Subscribed: p.Subscribed, DaysLeft: p.DaysLeft, New: p.New, Window: "90 days", Points: p.History,
		Href: "/capacity?" + url.Values{"view": {"pools"}, "pool": {p.Platform + "/" + p.Array + "/" + p.Name}}.Encode()}
	if !p.New && !p.Stale {
		c.PerDay = fp(p.GrowthPerDay)
	}
	switch {
	case c.Pct >= 90 || (c.DaysLeft != nil && *c.DaysLeft < 30):
		c.Tone = "crit"
	case c.Pct >= 80 || (c.DaysLeft != nil && *c.DaysLeft < 90):
		c.Tone = "warn"
	default:
		c.Tone = "ok"
	}
	c.Note = p.oldNote()
	return c
}

// metricTone: crit/warn by the spec's limits, the limit itself, or far over its normal.
func metricTone(m ObjMetric, sp metricSpec) (string, string) {
	if m.Now == nil {
		return "", sp.Note
	}
	v := *m.Now
	note := sp.Note
	switch {
	case m.Limit != nil && *m.Limit > 0 && v >= 0.95**m.Limit:
		return "crit", joinNote(fmt.Sprintf("at %s of its %s", ratioPct(v / *m.Limit), orStr(sp.LimitLabel, "limit")), note)
	case sp.Lower && sp.Bad > 0 && v <= sp.Bad, !sp.Lower && sp.Bad > 0 && v >= sp.Bad:
		return "crit", note
	case m.Limit != nil && *m.Limit > 0 && v >= 0.8**m.Limit:
		return "warn", joinNote(fmt.Sprintf("at %s of its %s", ratioPct(v / *m.Limit), orStr(sp.LimitLabel, "limit")), note)
	case sp.Lower && sp.Warn > 0 && v <= sp.Warn, !sp.Lower && sp.Warn > 0 && v >= sp.Warn:
		return "warn", note
	}
	if m.Normal != nil && !sp.Lower && (sp.Unit == "ms" || sp.Unit == "us") && *m.Normal > 0 {
		// latency far over its own normal, and not tiny
		floor := 1.0
		if sp.Unit == "us" {
			floor = 1000
		}
		if v >= 3**m.Normal && v >= 2*floor {
			return "warn", joinNote(fmt.Sprintf("%.1f times its normal", v / *m.Normal), note)
		}
	}
	return "ok", note
}

func joinNote(a, b string) string {
	if b == "" {
		return a
	}
	return a + "; " + b
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func ratioPct(r float64) string { return fmt.Sprintf("%.0f%%", r*100) }

// objVerdictFrom is the default verdict: the worst problems and metrics, in words.
func objVerdictFrom(p *ObjPage) ObjVerdict {
	v := ObjVerdict{Tone: "ok"}
	for _, pr := range p.Problems {
		if pr.Tone == "crit" || pr.Tone == "warn" {
			v.Lines = append(v.Lines, pr)
		}
	}
	for _, m := range p.Metrics {
		if m.Tone == "crit" || m.Tone == "warn" {
			v.Lines = append(v.Lines, ObjLine{Tone: m.Tone, Text: fmt.Sprintf("%s is %s%s", m.Label, fmtUnit(*m.Now, m.Unit), noteSuffix(m))})
		}
	}
	sort.SliceStable(v.Lines, func(i, j int) bool { return toneRank(v.Lines[i].Tone) < toneRank(v.Lines[j].Tone) })
	switch {
	case len(v.Lines) == 0 && len(p.Metrics) == 0:
		v.Tone, v.Title = "unknown", "No numbers for it yet: SANset shows what it knows about it below."
	case len(v.Lines) == 0:
		v.Title = "Normal: nothing on it is near a limit or far from its usual."
	default:
		v.Tone = v.Lines[0].Tone
		// One full stop: a line may already end in one (the SLO line).
		text := strings.TrimSuffix(lowerFirst(v.Lines[0].Text), ".") + "."
		if v.Tone == "crit" {
			v.Title = "Not normal: " + text
		} else {
			v.Title = "Worth a look: " + text
		}
	}
	if len(v.Lines) > 6 {
		v.Lines = v.Lines[:6]
	}
	return v
}

func noteSuffix(m ObjMetric) string {
	if m.Note == "" {
		return ""
	}
	return " (" + m.Note + ")"
}

func toneRank(t string) int {
	switch t {
	case "crit":
		return 0
	case "warn":
		return 1
	case "info":
		return 2
	}
	return 3
}

// fmtUnit writes a value with its unit for verdict sentences.
func fmtUnit(v float64, unit string) string {
	switch unit {
	case "ms":
		if v < 10 {
			return fmt.Sprintf("%.1f ms", v)
		}
		return fmt.Sprintf("%.0f ms", v)
	case "us":
		return fmt.Sprintf("%.1f ms", v/1000)
	case "%":
		return fmt.Sprintf("%.0f%%", v)
	case "ratio":
		return fmt.Sprintf("%.0f%%", v*100)
	case "iops":
		return fmt.Sprintf("%s IOPS", humanNum(v))
	case "MB/s":
		return fmt.Sprintf("%.0f MB/s", v)
	case "bytes":
		return objBytes(v)
	}
	return humanNum(v) + " " + unit
}

func humanNum(v float64) string {
	a := math.Abs(v)
	switch {
	case a >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case a >= 1e4:
		return fmt.Sprintf("%.0fk", v/1e3)
	case a >= 1e3:
		return fmt.Sprintf("%.1fk", v/1e3)
	case a >= 10 || v == math.Trunc(v):
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.1f", v)
}

func objBytes(v float64) string {
	u := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	i := 0
	for v >= 1024 && i < len(u)-1 {
		v /= 1024
		i++
	}
	if v >= 100 || i == 0 {
		return fmt.Sprintf("%.0f %s", v, u[i])
	}
	return fmt.Sprintf("%.1f %s", v, u[i])
}

// Cell helpers.
func cText(s string) ObjCell { return ObjCell{Text: s} }

// cLink is a name that opens its page. An empty name is no link: its page
// would answer 400 ("cluster and aggr are needed"), so the cell says
// "not reported" on hover and the UI shows "–".
func cLink(s, href string) ObjCell {
	if strings.TrimSpace(s) == "" {
		return ObjCell{Hint: "not reported"}
	}
	return ObjCell{Text: s, Href: href}
}

func cNum(v float64) ObjCell                  { return ObjCell{Num: fp(v)} }
func cNumTone(v float64, tone string) ObjCell { return ObjCell{Num: fp(v), Tone: tone} }

// cOpt is a number cell, empty when the value is missing.
func cOpt(m map[string]float64, k string) ObjCell {
	if v, ok := m[k]; ok {
		return cNum(v)
	}
	return ObjCell{}
}

// rowStr/rowInt read a Rows() value.
func rowStr(r map[string]any, k string) string {
	switch v := r[k].(type) {
	case string:
		return v
	case nil:
		return ""
	case int64:
		return fmt.Sprint(v)
	case float64:
		return fmt.Sprint(v)
	}
	return fmt.Sprint(r[k])
}

func rowInt(r map[string]any, k string) int64 {
	switch v := r[k].(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	}
	return 0
}

func rowFloat(r map[string]any, k string) float64 {
	switch v := r[k].(type) {
	case int64:
		return float64(v)
	case float64:
		return v
	}
	return 0
}

// promQ quotes a label value for a selector.
func promQ(v string) string { return fmt.Sprintf("%q", v) }

// objTop sorts rows by the numeric column at idx (descending) and keeps n.
func objTop(rows []ObjRow, idx, n int) []ObjRow {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].Cells[idx].Num, rows[j].Cells[idx].Num
		switch {
		case a == nil:
			return false
		case b == nil:
			return true
		}
		return *a > *b
	})
	if n > 0 && len(rows) > n {
		return rows[:n]
	}
	return rows
}

// objVM is a VM using some devices: how (datastore name or "RDM").
type objVM struct {
	VC, Name, Host, Via string
}

// vmsOnDevices lists the VMs that use any of the devices (NAAs): through a
// datastore on them (any extent) or as an RDM. One row per VM, its ways joined.
func vmsOnDevices(ctx context.Context, t *topology.Snapshot, naas []string) ([]objVM, error) {
	if len(naas) == 0 {
		return nil, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(naas)), ",")
	args := make([]any, 0, 2*len(naas))
	for _, n := range naas {
		args = append(args, n)
	}
	for _, n := range naas {
		args = append(args, n)
	}
	rows, err := t.Rows(ctx, `
SELECT c.name AS vc, v.name AS vm, v.host_name AS host, d.name AS via
  FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id
  JOIN vm_datastores vd ON vd.ds_id = d.id JOIN vms v ON v.id = vd.vm_id JOIN vcenters c ON c.id = v.vc_id
 WHERE dd.naa IN (`+ph+`)
UNION
SELECT c.name, v.name, v.host_name, 'RDM'
  FROM luns l JOIN vm_rdms r ON r.lun_id = l.id JOIN vms v ON v.id = r.vm_id JOIN vcenters c ON c.id = v.vc_id
 WHERE l.naa IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	by := map[string]*objVM{}
	var order []string
	for _, r := range rows {
		k := rowStr(r, "vc") + "/" + rowStr(r, "vm")
		if x, ok := by[k]; ok {
			if !strings.Contains(", "+x.Via+", ", ", "+rowStr(r, "via")+", ") {
				x.Via += ", " + rowStr(r, "via")
			}
			continue
		}
		by[k] = &objVM{VC: rowStr(r, "vc"), Name: rowStr(r, "vm"), Host: rowStr(r, "host"), Via: rowStr(r, "via")}
		order = append(order, k)
	}
	out := make([]objVM, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	return out, nil
}

// objVMStats reads each VM's IOPS, MB/s and latency now (15-minute average) from Aria/vCenter.
// Keyed vc/name. At most 600 VMs are asked for (the busiest of a bigger set cannot be known
// without reading all, so a bigger set reads the whole vCenter's VMs filtered here).
func (s *Server) objVMStats(ctx context.Context, vms []objVM) map[string]map[string]float64 {
	out := map[string]map[string]float64{}
	if s.Metrics == nil || len(vms) == 0 {
		return out
	}
	want := map[string]bool{}
	vcs := map[string]bool{}
	names := map[string]bool{}
	for _, v := range vms {
		want[v.VC+"/"+v.Name] = true
		vcs[v.VC] = true
		names[v.Name] = true
	}
	sel := "{vc=~" + metricRE(keysOf(vcs))
	if len(names) <= 600 {
		sel += ",vm=~" + metricRE(keysOf(names))
	}
	sel += "}"
	key := func(l map[string]string) string { return l["vc"] + "/" + l["vm"] }
	type q struct{ k, expr string }
	qs := []q{
		{"wiops", "max by (vc, vm) (avg_over_time(sanset_vm_write_iops" + sel + "[15m]))"},
		{"riops", "max by (vc, vm) (avg_over_time(sanset_vm_read_iops" + sel + "[15m]))"},
		{"wkbps", "max by (vc, vm) (avg_over_time(sanset_vm_write_kbps" + sel + "[15m]))"},
		{"rkbps", "max by (vc, vm) (avg_over_time(sanset_vm_read_kbps" + sel + "[15m]))"},
		{"wlat", "max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms" + sel + "[15m]))"},
		{"rlat", "max by (vc, vm) (avg_over_time(sanset_vm_read_latency_ms" + sel + "[15m]))"},
		{"wiops_n", "max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_iops" + sel + "[7d]))"},
		{"riops_n", "max by (vc, vm) (quantile_over_time(0.5, sanset_vm_read_iops" + sel + "[7d]))"},
	}
	res := make([]map[string]float64, len(qs))
	var fns []func()
	for i, x := range qs {
		fns = append(fns, func() { res[i], _ = s.instant(ctx, x.expr, key) })
	}
	parallel(fns...)
	for i, x := range qs {
		for k, v := range res[i] {
			if !want[k] {
				continue
			}
			if out[k] == nil {
				out[k] = map[string]float64{}
			}
			out[k][x.k] = v
		}
	}
	return out
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// vmHref is a VM page's address.
func vmHref(vc, name string) string { return "/vms/" + url.PathEscape(vc) + "/" + url.PathEscape(name) }

// hostHref is an ESXi host page's address.
func hostHref(vc, name string) string {
	return "/hosts/" + url.PathEscape(vc) + "/" + url.PathEscape(name)
}

// objTopVMs is the "who uses it, busiest first" table: every VM on the
// devices with its IOPS and MB/s now against its own normal, so the VM
// that drives a busy volume, datastore or aggregate is one click away.
func (s *Server) objTopVMs(ctx context.Context, vms []objVM, note string) ObjTable {
	tb := s.objVMTable(ctx, vms, note)
	objTotals(&tb)
	tb.Rows = objTop(tb.Rows, 3, 200)
	return tb
}

// objVMTable is objTopVMs before ranking: one row per VM, in the order of vms.
// IOPS and MB/s are each VM's whole load (all its disks): left out of the
// totals row, as they do not add up to the object's own numbers.
func (s *Server) objVMTable(ctx context.Context, vms []objVM, note string) ObjTable {
	st := s.objVMStats(ctx, vms)
	tb := ObjTable{Key: "vms", Title: "VMs on it, busiest first", Total: len(vms), Open: true,
		Note: orStr(note, "IOPS and MB/s are each VM's whole load (Aria or vCenter, 15-minute average); a VM with disks elsewhere too counts all of them."),
		Cols: []ObjCol{{Key: "vm", Label: "VM"}, {Key: "via", Label: "Uses it through"}, {Key: "host", Label: "ESXi host"},
			{Key: "iops", Label: "VM IOPS (all its disks)", Unit: "iops", Agg: "none", Title: "The VM's whole load, all its disks: not its share of this object"},
			{Key: "x", Label: "vs its normal", Unit: "x", Title: "IOPS now divided by its median of the last 7 days"},
			{Key: "mbps", Label: "VM MB/s (all its disks)", Unit: "MB/s", Agg: "none"}, {Key: "lat", Label: "Write latency", Unit: "ms"}}}
	for _, v := range vms {
		m := st[v.VC+"/"+v.Name]
		row := ObjRow{Cells: []ObjCell{cLink(v.Name, vmHref(v.VC, v.Name)), viaCell(v), cLink(v.Host, hostHref(v.VC, v.Host))}}
		if m == nil {
			row.Cells = append(row.Cells, ObjCell{}, ObjCell{}, ObjCell{}, ObjCell{})
		} else {
			io := m["wiops"] + m["riops"]
			nrm := m["wiops_n"] + m["riops_n"]
			x := ObjCell{}
			if nrm >= 1 {
				r := io / nrm
				x = cNum(r)
				if r >= 3 && io-nrm >= 500 {
					x.Tone, row.Tone = "crit", "crit"
					x.Hint = fmt.Sprintf("%s IOPS now, normally %s", humanNum(io), humanNum(nrm))
				} else if r >= 2 && io-nrm >= 200 {
					x.Tone = "warn"
				}
			}
			lat := cNum(m["wlat"])
			if m["wlat"] >= 20 {
				lat.Tone = "crit"
			} else if m["wlat"] >= 5 {
				lat.Tone = "warn"
			}
			row.Cells = append(row.Cells, cNum(io), x, cNum((m["wkbps"]+m["rkbps"])/1024), lat)
		}
		tb.Rows = append(tb.Rows, row)
	}
	return tb
}

// viaCell is how a VM uses the devices: one datastore opens its page; "RDM"
// and several datastores ("DS_A, DS_B") stay text.
func viaCell(v objVM) ObjCell {
	if v.Via == "" || v.Via == "RDM" || strings.Contains(v.Via, ", ") {
		return cText(v.Via)
	}
	return cLink(v.Via, dsHref(v.VC, v.Via))
}

// objDropCol takes column key out of a table (the datastore page's own name in every row).
func objDropCol(tb *ObjTable, key string) {
	i := slices.IndexFunc(tb.Cols, func(c ObjCol) bool { return c.Key == key })
	if i < 0 {
		return
	}
	tb.Cols = slices.Delete(tb.Cols, i, i+1)
	for r := range tb.Rows {
		if i < len(tb.Rows[r].Cells) {
			tb.Rows[r].Cells = slices.Delete(tb.Rows[r].Cells, i, i+1)
		}
	}
}

// objConcepts puts every vendor's object under the idea it shares with the
// other vendors (docs/ui-objects.md), so a NetApp aggregate, a PowerMax SRP and
// a PowerFlex storage pool read as the same thing: kind -> concept, meaning.
var objConcepts = map[string][2]string{
	"netapp-aggr":   {"Pool", "Where capacity and disk work come from. NetApp: aggregate. PowerMax: SRP. PowerFlex: storage pool."},
	"pmax-srp":      {"Pool", "Where capacity and disk work come from. NetApp: aggregate. PowerMax: SRP. PowerFlex: storage pool."},
	"pflex-pool":    {"Pool", "Where capacity and disk work come from. NetApp: aggregate. PowerMax: SRP. PowerFlex: storage pool."},
	"netapp-volume": {"Container", "Holds LUNs and carries their QoS or I/O limit. NetApp: volume (FlexVol). PowerMax: storage group. VAST: view."},
	"pmax-sg":       {"Container", "Holds LUNs and carries their QoS or I/O limit. NetApp: volume (FlexVol). PowerMax: storage group. VAST: view."},
	"vast-view":     {"Container", "Holds LUNs and carries their QoS or I/O limit. NetApp: volume (FlexVol). PowerMax: storage group. VAST: view."},
	"pflex-volume":  {"LUN", "The disk a host sees, from the array's side. NetApp: LUN. PowerMax: device. PowerFlex: volume. VAST: block volume."},
	"vast-volume":   {"LUN", "The disk a host sees, from the array's side. NetApp: LUN. PowerMax: device. PowerFlex: volume. VAST: block volume."},
	"netapp-node":   {"Controller", "The box that runs the I/O. NetApp: node. PowerMax: director. PowerFlex: storage server (SDS)."},
	"pmax-director": {"Controller", "The box that runs the I/O. NetApp: node. PowerMax: director. PowerFlex: storage server (SDS)."},
	"pflex-sds":     {"Controller", "The box that runs the I/O. NetApp: node. PowerMax: director. PowerFlex: storage server (SDS)."},
	"pmax-port":     {"Array port", "Where hosts reach the array. NetApp: FC LIF. PowerMax: front-end port. PowerFlex: none (IP to each SDS)."},
	"netapp-svm":    {"Tenant", "A slice of one array with its own LUNs and ports. NetApp: SVM. PowerFlex: protection domain is the nearest. PowerMax: none."},
	"pflex-pd":      {"Tenant", "A slice of one array with its own pools and servers. PowerFlex: protection domain. NetApp: SVM is the nearest."},
	"pflex-system":  {"Array", "One storage system. Every array has a page under Arrays too."},
	"vast-cluster":  {"Array", "One storage system. Every array has a page under Arrays too."},
	"netapp-lif":    {"Array port", "Where hosts reach the array. NetApp: FC LIF. PowerMax: front-end port. PowerFlex: none (IP to each SDS)."},
	"netapp-igroup": {"Host connection", "Which hosts may see which LUNs. NetApp: initiator group (with LUN maps). PowerMax: initiator group (with masking views). PowerFlex: SDC."},
	"pmax-ig":       {"Host connection", "Which hosts may see which LUNs. NetApp: initiator group (with LUN maps). PowerMax: initiator group (with masking views). PowerFlex: SDC."},
	"pmax-mview":    {"Host connection", "Ties a storage group to hosts over chosen ports. PowerMax: masking view (storage group, port group, initiator group). NetApp: LUN map."},
	"pflex-sdc":     {"Host connection", "How one host reaches the array. PowerFlex: SDC. FC arrays: the host's HBAs and zones."},
	"datastore":     {"Datastore", "Where VMware keeps VM disks: one or more LUNs, or NFS."},
	"vcenter":       {"vCenter", "One vCenter and everything it runs."},
	"vm-cluster":    {"ESXi cluster", "A vSphere cluster: its hosts, VMs and storage."},
	"mds-zone":      {"Zone", "Which host ports may talk to which array ports in a fabric."},
	"ocp-pvc":       {"OpenShift volume", "A claim (PVC) and the LUN or array volume behind it."},
}
