package api

// "Definition changed" markers (docs/definition-changes.md). A source
// upgrade can change how a number is computed (ONTAP 9.18.1 show-space): the
// chart steps at the upgrade, the workload did not change, and every
// baseline would call it news. SANset finds each upgrade in the version
// series every poll already writes, tests the numbers of that object for a
// step at that moment with IOPS and MB/s steady, and marks the step as not
// real. The baselines (anomaly normals, insights, decay, capacity surge,
// runway, alert-draft replay, fingerprints) ask DefChanges which steps to
// re-baseline from. internal/defchange holds the logic; this file reads.
//
//	GET  /api/defchanges              markers, upgrades, the known-changes table
//	POST /api/defchanges/dismiss      {ID, Note, Undo}: "it was real" (admins)

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/defchange"
)

const (
	defLookback    = 35 * 24 * time.Hour // the oldest upgrade looked for: the 5-week normals reach this far
	defVersionStep = 10 * time.Minute    // version history resolution
	defDataStep    = 5 * time.Minute     // numbers around an upgrade
	defTTL         = 10 * time.Minute
	defMaxUpgrades = 200
)

// defFamily is one number tested for a step at an upgrade, per system.
type defFamily struct {
	Platform, Family, Label, Unit string
	Metric, Agg, SysLabel         string
	Scale                         float64 // in the query (VictoriaMetrics); 1 none
}

var defFamilies = []defFamily{
	{defchange.PlatPowerMax, defchange.FamLatency, "Storage group write response time (average)", "ms", "sanset_powermax_storage_group_write_response_time", "avg", "array", 1},
	{defchange.PlatPowerMax, defchange.FamCapacity, "Pool (SRP) used", "bytes", "sanset_powermax_srp_used_bytes", "sum", "array", 1},
	{defchange.PlatONTAP, defchange.FamLatency, "LUN write latency (average)", "ms", "lun_avg_write_latency", "avg", "cluster", 0.001}, // Harvest: microseconds
	{defchange.PlatONTAP, defchange.FamCapacity, "Aggregate used space", "bytes", "aggr_space_used", "sum", "cluster", 1},
	{defchange.PlatPowerFlex, defchange.FamLatency, "Volume write latency (average)", "ms", "sanset_powerflex_volume_write_latency_ms", "avg", "system", 1},
	{defchange.PlatPowerFlex, defchange.FamCapacity, "Pool used", "bytes", "sanset_powerflex_pool_used_bytes", "sum", "system", 1},
}

// defDriver is one workload number that must stay steady for a step to be
// marked: the sum of Metrics, divided by Div for display.
type defDriver struct {
	Platform, Name, SysLabel string
	Metrics                  []string
	Div                      float64
}

var defDrivers = []defDriver{
	{defchange.PlatPowerMax, "IOPS", "array", []string{"sanset_powermax_storage_group_host_ios"}, 1},
	{defchange.PlatPowerMax, "MB/s", "array", []string{"sanset_powermax_storage_group_host_mbs"}, 1},
	{defchange.PlatONTAP, "IOPS", "cluster", []string{"lun_read_ops", "lun_write_ops"}, 1},
	{defchange.PlatONTAP, "MB/s", "cluster", []string{"lun_read_data", "lun_write_data"}, 1e6},
	{defchange.PlatPowerFlex, "IOPS", "system", []string{"sanset_powerflex_volume_read_iops", "sanset_powerflex_volume_write_iops"}, 1},
	{defchange.PlatPowerFlex, "MB/s", "system", []string{"sanset_powerflex_volume_read_bytes_per_second", "sanset_powerflex_volume_write_bytes_per_second"}, 1e6},
}

// defVersionQueries: the version series (the same the Advisories page reads).
var defVersionQueries = []struct{ query, platform string }{
	{"max by (array, ucode) (last_over_time(sanset_powermax_array_info[20m]))", defchange.PlatPowerMax},
	{"max by (cluster, node, version) (last_over_time(node_labels[20m]))", defchange.PlatONTAP},
	{`max by (source, instance, version) (last_over_time(sanset_source_info{source=~"mds|powerflex"}[20m]))`, ""},
}

// isDefVersionQuery: one of the version history reads (tests count reads).
func isDefVersionQuery(q string) bool {
	return slices.ContainsFunc(defVersionQueries, func(v struct{ query, platform string }) bool { return v.query == q })
}

// DefChangesResp is GET /api/defchanges.
type DefChangesResp struct {
	Markers  []defchange.Marker // newest first
	Upgrades []defchange.Upgrade
	Known    []defchange.Known
	Counts   map[string]int // markers by status
	Active   int            // markers the baselines ignore now
	Window   string         // "2h"
	From     time.Time      // upgrades looked for since
	At       time.Time
	Disabled bool     `json:",omitempty"`
	Errors   []string `json:",omitempty"`
	CanEdit  bool     // may dismiss (admins, the Settings rule)
	Why      string   `json:",omitempty"` // why not
}

// defEntry is the answer for one metrics client (the api's, the collector's;
// each test has its own).
type defEntry struct {
	resp   *DefChangesResp
	set    *defchange.Set
	at     time.Time
	judged map[string]defchange.Marker // finished upgrades (no more reads): key upgrade + family
	load   sync.Mutex
}

var defState struct {
	mu   sync.Mutex
	cfg  config.DefChange
	by   map[*VMClient]*defEntry
	last *defchange.Set // the newest set of any client (defCurrent)
}

// SetDefChange applies api.defchange (config reload, overlay save, collector start).
func SetDefChange(c config.DefChange) {
	defState.mu.Lock()
	defer defState.mu.Unlock()
	if reflect.DeepEqual(defState.cfg, c) {
		return
	}
	old := defState.cfg
	old.Dismissed, old.Known = nil, nil
	nw := c
	nw.Dismissed, nw.Known = nil, nil
	rejudge := !reflect.DeepEqual(old, nw) || !reflect.DeepEqual(defState.cfg.Known, c.Known)
	for _, e := range defState.by {
		if rejudge {
			e.judged = nil // thresholds or known rows changed: judge again
		}
		e.at = time.Time{} // recompute on the next ask
	}
	defState.cfg = c
}

func defConf() config.DefChange {
	defState.mu.Lock()
	defer defState.mu.Unlock()
	return defState.cfg
}

// defCurrent is the newest computed set, without reading anything (nil: none yet).
func defCurrent() *defchange.Set {
	defState.mu.Lock()
	defer defState.mu.Unlock()
	return defState.last
}

// DefChanges is the current set of markers, read again at most every 10
// minutes (finished upgrades are judged once). Never nil.
func DefChanges(ctx context.Context, vc *VMClient, now time.Time) *defchange.Set {
	if vc == nil {
		return defchange.NewSet(nil)
	}
	defLoad(ctx, vc, now)
	defState.mu.Lock()
	defer defState.mu.Unlock()
	if e := defState.by[vc]; e != nil && e.set != nil {
		return e.set
	}
	return defchange.NewSet(nil)
}

func defEntryOf(vc *VMClient) *defEntry {
	defState.mu.Lock()
	defer defState.mu.Unlock()
	if defState.by == nil {
		defState.by = map[*VMClient]*defEntry{}
	}
	e := defState.by[vc]
	if e == nil {
		e = &defEntry{}
		defState.by[vc] = e
	}
	return e
}

func defLoad(ctx context.Context, vc *VMClient, now time.Time) *DefChangesResp {
	if vc == nil {
		return computeDefChanges(ctx, nil, now, defConf(), map[string]defchange.Marker{})
	}
	e := defEntryOf(vc)
	fresh := func() *DefChangesResp {
		defState.mu.Lock()
		defer defState.mu.Unlock()
		if e.resp != nil && !e.at.IsZero() && time.Since(e.at) < defTTL {
			return e.resp
		}
		return nil
	}
	if r := fresh(); r != nil {
		return r
	}
	e.load.Lock()
	defer e.load.Unlock()
	if r := fresh(); r != nil {
		return r
	}
	cfg := defConf()
	defState.mu.Lock()
	judged := e.judged
	if judged == nil {
		judged = map[string]defchange.Marker{}
	}
	defState.mu.Unlock()
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	r := computeDefChanges(lctx, vc, now, cfg, judged)
	set := defchange.NewSet(r.Markers)
	defState.mu.Lock()
	e.resp, e.set, e.at, e.judged = r, set, time.Now(), judged
	defState.last = set
	defState.mu.Unlock()
	return r
}

// defReset drops the cached answers (tests, dismissals).
func defReset() {
	defState.mu.Lock()
	for _, e := range defState.by {
		e.at = time.Time{}
	}
	defState.mu.Unlock()
}

func defKnown(cfg config.DefChange) []defchange.Known {
	out := slices.Clone(defchange.Builtin)
	for _, k := range cfg.Known {
		out = append(out, defchange.Known{Vendor: k.Vendor, Version: k.Version, Family: k.Family, Metric: k.Metric, Note: k.Note, Link: k.Link})
	}
	return out
}

func defStepCfg(cfg config.DefChange) defchange.StepCfg {
	c := defchange.DefaultStep()
	c.Window, c.MinRel, c.DriverTol = cfg.Window(), cfg.MinStep(), cfg.DriverTol()
	return c
}

func computeDefChanges(ctx context.Context, vc *VMClient, now time.Time, cfg config.DefChange, judged map[string]defchange.Marker) *DefChangesResp {
	sc := defStepCfg(cfg)
	out := &DefChangesResp{Markers: []defchange.Marker{}, Upgrades: []defchange.Upgrade{}, Known: defKnown(cfg), Counts: map[string]int{},
		Window: defFmtDur(sc.Window), From: now.Add(-defLookback), At: now, Disabled: cfg.Disabled}
	if cfg.Disabled {
		return out
	}
	if vc == nil {
		out.Errors = append(out.Errors, "metrics store not configured: no version history")
		return out
	}
	// Version history: one range read per platform, 10-minute steps over 5 weeks.
	var ups []defchange.Upgrade
	for _, vq := range defVersionQueries {
		ser, err := vc.QueryRange(ctx, vq.query, now.Add(-defLookback), now, defVersionStep)
		if err != nil {
			out.Errors = append(out.Errors, "version history: "+shortErr(err))
			continue
		}
		by := map[string][]defchange.VersionSeries{}
		for _, x := range ser {
			l := x.Labels
			vs := defchange.VersionSeries{}
			plat := vq.platform
			switch plat {
			case defchange.PlatPowerMax:
				vs.System, vs.Version = l["array"], l["ucode"]
			case defchange.PlatONTAP:
				vs.System, vs.Member, vs.Version = l["cluster"], l["node"], l["version"]
			default:
				plat = l["source"]
				if plat != defchange.PlatMDS && plat != defchange.PlatPowerFlex {
					continue
				}
				vs.System, vs.Version = l["instance"], l["version"]
			}
			for _, p := range x.Points {
				if p[1] > 0 && !math.IsNaN(p[1]) {
					vs.Times = append(vs.Times, p[0])
				}
			}
			if len(vs.Times) > 0 {
				by[plat] = append(by[plat], vs)
			}
		}
		plats := make([]string, 0, len(by))
		for p := range by {
			plats = append(plats, p)
		}
		sort.Strings(plats)
		for _, p := range plats {
			ups = append(ups, defchange.Upgrades(p, by[p])...)
		}
	}
	sort.SliceStable(ups, func(i, j int) bool { return ups[i].At.After(ups[j].At) })
	if len(ups) > defMaxUpgrades {
		out.Errors = append(out.Errors, fmt.Sprintf("%d upgrades in 5 weeks: only the newest %d are checked", len(ups), defMaxUpgrades))
		ups = ups[:defMaxUpgrades]
	}
	out.Upgrades = ups
	known := out.Known
	for _, u := range ups {
		out.Markers = append(out.Markers, judgeUpgrade(ctx, vc, now, u, sc, known, judged, &out.Errors)...)
	}
	dis := map[string]config.DefDismissal{}
	for _, d := range cfg.Dismissed {
		dis[d.ID] = d
	}
	for i := range out.Markers {
		m := &out.Markers[i]
		if d, ok := dis[m.ID]; ok {
			m.Dismissed, m.DismissedBy, m.DismissedAt, m.Note = true, d.By, d.At, d.Note
		}
		out.Counts[m.Status]++
		if m.Dismissed {
			out.Counts["dismissed"]++
		}
		if m.Active() {
			out.Active++
		}
	}
	return out
}

func defFmtDur(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dm", int(d.Minutes()))
}

// judgeUpgrade marks the families of one upgrade. A finished upgrade (the
// window after it has passed) is judged once and kept in judged.
func judgeUpgrade(ctx context.Context, vc *VMClient, now time.Time, u defchange.Upgrade, sc defchange.StepCfg, known []defchange.Known,
	judged map[string]defchange.Marker, errs *[]string) []defchange.Marker {
	var fams []defFamily
	for _, f := range defFamilies {
		if f.Platform == u.Platform {
			fams = append(fams, f)
		}
	}
	// A known row for a family SANset does not measure here: expected only.
	for _, k := range known {
		if !strings.EqualFold(k.Vendor, u.Platform) || !defchange.Crosses(u.From, u.To, k.Version) {
			continue
		}
		if !slices.ContainsFunc(fams, func(f defFamily) bool { return f.Family == k.Family }) {
			fams = append(fams, defFamily{Platform: u.Platform, Family: k.Family, Label: k.Metric})
		}
	}
	if len(fams) == 0 {
		return nil
	}
	end := u.At.Add(sc.Window + sc.Gap)
	done := !now.Before(end)
	var drivers []defchange.Driver
	readDrivers := func() {
		if drivers != nil {
			return
		}
		drivers = []defchange.Driver{}
		for _, d := range defDrivers {
			if d.Platform != u.Platform {
				continue
			}
			var sum [][2]float64
			for _, m := range d.Metrics {
				pts, err := defRead(ctx, vc, fmt.Sprintf("sum by (%s) (%s{%s=%q})", d.SysLabel, m, d.SysLabel, u.System), "sum", u.At, sc)
				if err != nil {
					*errs = append(*errs, fmt.Sprintf("%s %s: %s", u.System, d.Name, shortErr(err)))
					done = false
				}
				sum = addPoints(sum, pts)
			}
			if len(sum) == 0 {
				continue
			}
			for i := range sum {
				sum[i][1] /= d.Div
			}
			st, steady := defchange.Steady(sum, u.At, sc)
			if !st.Enough {
				continue
			}
			drivers = append(drivers, defchange.Driver{Name: d.Name, Before: roundTo(st.Before), After: roundTo(st.After), Steady: steady})
		}
	}
	var out []defchange.Marker
	for _, f := range fams {
		id := defchange.MarkerID(u.Platform, u.System, f.Family, u.From, u.To)
		key := fmt.Sprintf("%s|%d", id, u.At.Unix())
		if m, ok := judged[key]; ok {
			out = append(out, m)
			continue
		}
		m := defchange.Marker{ID: id, Platform: u.Platform, Component: u.Component(), System: u.System, Family: f.Family,
			Metric: f.Label, Unit: f.Unit, From: u.From, To: u.To, At: u.At}
		kn := defchange.KnownFor(known, u, f.Family)
		if !done {
			defchange.Judge(&m, defchange.Step{}, nil, kn)
			if m.Status == "" {
				m.Status = defchange.Waiting
				m.Why = fmt.Sprintf("upgraded %s ago: judged once %s of numbers after it are in", fmtAgo(now.Sub(u.At)), defFmtDur(sc.Window))
			}
			out = append(out, m)
			continue
		}
		var num defchange.Step
		if f.Metric != "" {
			q := fmt.Sprintf("%s by (%s) (%s{%s=%q})", f.Agg, f.SysLabel, f.Metric, f.SysLabel, u.System)
			if f.Scale != 1 && f.Scale != 0 {
				q = fmt.Sprintf("(%s) * %g", q, f.Scale)
			}
			pts, err := defRead(ctx, vc, q, f.Agg, u.At, sc)
			if err != nil {
				*errs = append(*errs, fmt.Sprintf("%s %s: %s", u.System, f.Label, shortErr(err)))
				continue
			}
			num = defchange.DetectStep(pts, u.At, sc)
			if num.Step {
				readDrivers()
			}
		}
		defchange.Judge(&m, num, drivers, kn)
		if m.Status == "" {
			if done {
				judged[key] = m // no step, nothing known: remembered, not listed
			}
			continue
		}
		if done {
			judged[key] = m
		}
		out = append(out, m)
	}
	return out
}

func fmtAgo(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%.1f h", d.Hours())
}

func roundTo(v float64) float64 {
	if math.Abs(v) >= 100 {
		return math.Round(v)
	}
	return math.Round(v*100) / 100
}

// defRead reads one number around an upgrade at 5-minute steps. Several
// series (a store that does not aggregate) are folded with agg.
func defRead(ctx context.Context, vc *VMClient, q, agg string, at time.Time, sc defchange.StepCfg) ([][2]float64, error) {
	span := sc.Window + sc.Gap + defDataStep
	start, end := at.Add(-span).Truncate(defDataStep), at.Add(span)
	ser, err := vc.QueryRange(ctx, q, start, end, defDataStep)
	if err != nil {
		return nil, err
	}
	sum, cnt := map[float64]float64{}, map[float64]float64{}
	for _, x := range ser {
		for _, p := range x.Points {
			if math.IsNaN(p[1]) {
				continue
			}
			sum[p[0]] += p[1]
			cnt[p[0]]++
		}
	}
	out := make([][2]float64, 0, len(sum))
	for t, v := range sum {
		if agg == "avg" {
			v /= cnt[t]
		}
		out = append(out, [2]float64{t, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out, nil
}

// addPoints adds b to a by time (a time missing on one side keeps the other's value).
func addPoints(a, b [][2]float64) [][2]float64 {
	if len(a) == 0 {
		return b
	}
	m := map[float64]float64{}
	for _, p := range a {
		m[p[0]] = p[1]
	}
	for _, p := range b {
		m[p[0]] += p[1]
	}
	out := make([][2]float64, 0, len(m))
	for t, v := range m {
		out = append(out, [2]float64{t, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// ---- what the baselines ask ----

// defKindPlatform: a latency family kind (insights, anomaly) -> platform.
var defKindPlatform = map[string]string{"sg": defchange.PlatPowerMax, "pflex": defchange.PlatPowerFlex, "ontap": defchange.PlatONTAP}

// defRebase is what a number of kind/system from a window ending at
// before must be multiplied by to compare with now (ok), or drop when
// the old number cannot be translated (an expected change with no measured
// step): leave it out.
func defRebase(set *defchange.Set, kind, system string, before, now time.Time) (factor float64, drop bool) {
	plat := defKindPlatform[kind]
	if plat == "" || set == nil {
		return 1, false
	}
	f, ok := set.Factor(plat, system, defchange.FamLatency, before, now)
	return f, !ok
}

// defRebaseMedian puts a 4-week median of kind/system on today's
// definition. With a step in the last 2 weeks most of the window is the old
// level: times the step (left out, drop, when the step was not measured).
// Older steps: the median is already the new level.
func defRebaseMedian(set *defchange.Set, kind, system string, v float64, now time.Time) (float64, bool) {
	plat := defKindPlatform[kind]
	if plat == "" || set == nil {
		return v, false
	}
	if set.First(plat, system, defchange.FamLatency, now.Add(-14*24*time.Hour), now) == nil {
		return v, false
	}
	f, ok := set.Factor(plat, system, defchange.FamLatency, now.Add(-28*24*time.Hour), now)
	if !ok {
		return v, true
	}
	return v * f, false
}

// DefChangeMark is a marker as charts and rows show it.
type DefChangeMark struct {
	At   time.Time
	Text string
	ID   string
}

func defMark(m *defchange.Marker) *DefChangeMark {
	return &DefChangeMark{At: m.At, Text: m.Text, ID: m.ID}
}

// defForecast is forecast, re-baselined: with a used-space step from a new
// definition inside the history, the trend is fitted on the days after it
// only (fewer than minTrendDays: no trend yet), so the step is not growth.
func defForecast(set *defchange.Set, p *Pool) {
	if len(p.History) == 0 || set == nil {
		forecast(p)
		return
	}
	first := time.Unix(int64(p.History[0][0]), 0)
	last := time.Unix(int64(p.History[len(p.History)-1][0]), 0).Add(24 * time.Hour)
	m := set.Last(p.Platform, p.Array, defchange.FamCapacity, first, last)
	if m == nil {
		forecast(p)
		return
	}
	q := *p
	q.History = nil
	for _, h := range p.History {
		if h[0] >= float64(m.At.Unix()) { // a day that starts after the change: all new definition
			q.History = append(q.History, h)
		}
	}
	forecast(&q)
	p.GrowthPerDay, p.DaysLeft, p.DaysLow, p.DaysHigh, p.New = q.GrowthPerDay, q.DaysLeft, q.DaysLow, q.DaysHigh, q.New
	p.DefChange = defMark(m)
}

var reDefMetric = regexp.MustCompile(`[a-zA-Z_][a-zA-Z0-9_]*`)

// defForQuery: the markers and the platform, family and system label of the
// first metric in a query that has them ("" family: none, the replay is plain).
func defForQuery(ctx context.Context, vc *VMClient, q string) (set *defchange.Set, plat, fam, label string) {
	for _, n := range reDefMetric.FindAllString(q, -1) {
		if p, f, l := defchange.MetricFamily(n); f != "" {
			set = DefChanges(ctx, vc, time.Now())
			if set.Len() == 0 {
				return set, "", "", ""
			}
			return set, p, f, l
		}
	}
	return nil, "", "", ""
}

// ---- HTTP ----

func (s *Server) defchanges(w http.ResponseWriter, r *http.Request) {
	res := defLoad(r.Context(), s.Metrics, time.Now())
	out := *res
	q := r.URL.Query()
	plat, sys, st := q.Get("platform"), q.Get("system"), q.Get("status")
	all := q.Get("all") == "1"
	out.CanEdit, out.Why = false, "the Settings store is off in this build"
	if s.Settings != nil {
		out.CanEdit, out.Why, _ = s.canEditSettings(r)
	}
	out.Markers = []defchange.Marker{}
	for _, m := range res.Markers {
		switch {
		case plat != "" && m.Platform != plat, sys != "" && m.System != sys:
			continue
		case st == "dismissed" && !m.Dismissed:
			continue
		case st != "" && st != "dismissed" && m.Status != st:
			continue
		case st == "" && !all && m.Status != defchange.Marked && m.Status != defchange.Expected:
			continue
		}
		out.Markers = append(out.Markers, m)
	}
	writeJSON(w, &out)
}

type defDismissReq struct {
	ID   string
	Note string
	Undo bool
}

// defDismiss serves POST /api/defchanges/dismiss: an admin says a marked step
// was real (Undo: marks it again). Kept in the Settings overlay.
func (s *Server) defDismiss(w http.ResponseWriter, r *http.Request) {
	sc := s.Settings
	if sc == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings store is off in this build"))
		return
	}
	can, why, user := s.canEditSettings(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	var in defDismissReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil || in.ID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("send {ID, Note, Undo}"))
		return
	}
	res := defLoad(r.Context(), s.Metrics, time.Now())
	if !slices.ContainsFunc(res.Markers, func(m defchange.Marker) bool { return m.ID == in.ID }) {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no marker %q", in.ID))
		return
	}
	note := strings.TrimSpace(in.Note)
	note = note[:min(len(note), 300)]
	now := time.Now().UTC().Truncate(time.Second)
	sc.mu.Lock()
	defer sc.mu.Unlock()
	for try := 0; ; try++ {
		base, ov, ver, err := s.readSettings(r.Context())
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		before, err := config.Effective(ov.Apply(base))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		ds := slices.DeleteFunc(slices.Clone(before.API.DefChange.Dismissed), func(d config.DefDismissal) bool { return d.ID == in.ID })
		what := "Definition change marked again: " + in.ID
		if !in.Undo {
			ds = append(ds, config.DefDismissal{ID: in.ID, By: user, At: now.Format(time.RFC3339), Note: note})
			what = "Definition change dismissed (it was real): " + in.ID
		}
		if n := len(ds); n > config.MaxDefDismissals {
			ds = ds[n-config.MaxDefDismissals:]
		}
		if note != "" {
			what += ": " + note
		}
		ov.DefChangeDismissed = &ds
		ov.History = append(ov.History, config.Change{At: now, User: user, What: what})
		if n := len(ov.History); n > config.MaxHistory {
			ov.History = ov.History[n-config.MaxHistory:]
		}
		if err := config.CheckOverlay(base, ov); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		eff, err := config.Effective(ov.Apply(base))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		data, err := config.MarshalOverlay(ov)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if len(data) > config.MaxOverlayBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, config.ErrOverlayTooBig)
			return
		}
		_, err = sc.Store.Write(r.Context(), data, ver)
		if errors.Is(err, ErrSettingsConflict) && try < 3 {
			continue
		}
		if err != nil {
			writeErr(w, http.StatusBadGateway, fmt.Errorf("could not save: %w", err))
			return
		}
		slog.Info("settings changed", "user", user, "section", "defchange_dismissed", "what", what, "where", sc.Store.Where())
		if sc.Apply != nil {
			sc.Apply(eff)
		}
		SetDefChange(eff.API.DefChange)
		defReset()
		s.defchanges(w, r)
		return
	}
}

// defchangesTool is the MCP tool definition_changes.
func (s *Server) defchangesTool(ctx context.Context, a args) (any, error) {
	res := defLoad(ctx, s.Metrics, time.Now())
	type row struct {
		ID, Status, Component, System, Family, Metric, From, To, At, Why, Text string
		Before, After, ChangePct                                               float64            `json:",omitempty"`
		Drivers                                                                []defchange.Driver `json:",omitempty"`
		Known                                                                  string             `json:",omitempty"`
		Dismissed                                                              bool               `json:",omitempty"`
	}
	var rows []row
	for _, m := range res.Markers {
		if p := a.str("platform"); p != "" && !strings.EqualFold(m.Platform, p) {
			continue
		}
		if sy := a.str("system"); sy != "" && !strings.EqualFold(m.System, sy) {
			continue
		}
		if st := a.str("status"); st != "" && m.Status != st {
			continue
		}
		x := row{ID: m.ID, Status: m.Status, Component: m.Component, System: m.System, Family: m.Family, Metric: m.Metric, From: m.From, To: m.To,
			At: m.At.Format(time.RFC3339), Why: m.Why, Text: m.Text, Before: m.Before, After: m.After, ChangePct: m.ChangePct, Drivers: m.Drivers, Dismissed: m.Dismissed}
		if m.Known != nil {
			x.Known = m.Known.Note + " " + m.Known.Link
		}
		rows = append(rows, x)
	}
	return map[string]any{"markers": rows, "upgrades": len(res.Upgrades), "active": res.Active, "window": res.Window, "errors": res.Errors,
		"note": "marked: the number stepped at the upgrade while IOPS and MB/s stayed steady (not real); expected: a known change for that upgrade; real: the workload changed too (not marked). Active markers are ignored by the anomaly, insights, decay, surge, runway and alert-draft baselines."}, nil
}
