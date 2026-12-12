package api

// Weekly and monthly report (docs/report.md, "Week and month"): a manager
// summary of the last 7 or 30 days next to the 7 or 30 days before. Built
// from what SANset already keeps: capacity by owner (the owner rules of the
// Capacity page) with its growth over the period, hours spent slow from
// VictoriaMetrics at hour steps, incidents from the incident store, new
// check findings and the problems change history, source availability from
// sanset_source_last_success_timestamp, and the change history. No source
// is called. GET /api/report?period=week|month (format=md or csv). The whole
// answer is cached per period, hour and snapshot.

import (
	"cmp"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

const (
	periodTTL    = 10 * time.Minute
	periodTop    = 10
	incKeepDays  = 30 // incidents closed longer ago are dropped (docs/incidents.md)
	availGoodPct = 99.0
)

// periodWin is the window of a weekly or monthly report: the Days before To
// (the start of this hour) and the same length before that. Metrics are read
// at hour steps up to To; incidents, findings and changes count up to now.
type periodWin struct {
	Period           string
	Days             int
	From, To         time.Time
	PrevFrom, PrevTo time.Time
}

// parsePeriod reads ?period=. "" or day is the daily report (ok false).
func parsePeriod(v string, now time.Time) (periodWin, bool, error) {
	days := 0
	switch v {
	case "", "day", "daily":
		return periodWin{}, false, nil
	case "week", "weekly", "7d":
		v, days = "week", 7
	case "month", "monthly", "30d":
		v, days = "month", 30
	default:
		return periodWin{}, false, errors.New("period: want day, week or month")
	}
	to := now.Truncate(time.Hour)
	span := time.Duration(days) * 24 * time.Hour
	return periodWin{Period: v, Days: days, From: to.Add(-span), To: to, PrevFrom: to.Add(-2 * span), PrevTo: to.Add(-span)}, true, nil
}

// PeriodReport is the weekly or monthly report. Counts carry the previous
// period in Prev; sections and tables have the daily report's shape, so the
// page, Markdown and CSV render them the same way.
type PeriodReport struct {
	Period           string // week | month
	Days             int
	From, To         time.Time
	PrevFrom, PrevTo time.Time
	At               time.Time
	BuiltAt          string
	Headline         []ReportCount
	Sections         []ReportSection
	SlowMs           float64
}

// srcAvail is one source's availability over a window.
type srcAvail struct {
	Type, Name string
	Pct        float64  // of the samples, fresh
	Prev       *float64 // the previous period, nil: not reporting then
	LongestMin int      // longest stale run, minutes
}

// periodIn is everything the section builders read. A nil part with its
// error set means that loader failed: its section says so.
type periodIn struct {
	win periodWin

	owners     []OwnerCap
	ownerPrev  map[string]*float64 // growth over the previous period, by owner
	runway     map[string]float64  // days left of the fullest pool the owner uses
	runwayPool map[string]string
	pools      []Pool
	capErr     error

	vmH, vmHPrev   map[string]float64 // VM key -> hours slow
	grpH, grpHPrev map[string]float64 // array/sg -> hours slow
	slowErr        error

	incs     []*incidents.Incident
	incOff   bool // incidents are not set up
	incErr   error
	checks   []topology.CheckResult
	finds    []topology.Finding
	counts   func(topology.Finding) bool
	prob     [2][2]int // [this, previous][raised, cleared]
	chkErr   error
	avail    []srcAvail
	avErr    error
	histFrom string         // the start of the change history (the first build)
	kinds    map[string]int // changes per kind, this period
	kPrev    map[string]int
	total    [2]int
	notable  []topology.Change
	chgErr   error
}

// periodReport answers /api/report?period=week|month.
func (s *Server) loadPeriodCached(win periodWin) (*PeriodReport, error) {
	t, err := s.Snaps.Get()
	if err != nil {
		return nil, err
	}
	sha, _ := s.Snaps.Info()
	key := win.Period + "|" + win.To.UTC().Format(time.RFC3339) + "|" + sha
	return s.periodCache.getTTL(key, periodTTL, func() (*PeriodReport, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return s.loadPeriod(ctx, t, win), nil
	})
}

// notableKinds are the changes a manager reads: what people did to the SAN,
// not logins, raised problems or ONTAP events.
var notableKinds = []string{topology.ChangeVersion, topology.ChangeConfig, topology.ChangeZone, "masking", "device", "sg", "datastore", "host", "ucs", "powerflex"}

func (s *Server) loadPeriod(ctx context.Context, t *topology.Snapshot, win periodWin) *PeriodReport {
	in := &periodIn{win: win}
	ign := s.checkIgnores()
	tx, _ := s.triageNow()
	in.counts = func(f topology.Finding) bool { return s.countsFinding(ign, tx, f, time.Now()) }
	rfc := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	bg := func(d time.Duration) (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, d) }
	jobs := []func(){
		func() {
			c, cancel := bg(30 * time.Second)
			defer cancel()
			in.checks, in.chkErr = t.CheckResults(c)
			if in.chkErr == nil {
				in.finds, in.chkErr = t.Findings(c, "")
			}
			for i, w := range [][2]string{{rfc(win.From), ""}, {rfc(win.PrevFrom), rfc(win.PrevTo)}} {
				r, cl, err := problemCounts(c, t, w[0], w[1])
				if err != nil && in.chkErr == nil {
					in.chkErr = err
				}
				in.prob[i] = [2]int{r, cl}
			}
		},
		func() {
			c, cancel := bg(20 * time.Second)
			defer cancel()
			pg, err := t.Changes(c, topology.ChangeQuery{From: rfc(win.From), Kinds: notableKinds}, topology.Page{Limit: 8})
			if err != nil {
				in.chgErr = err
				return
			}
			in.notable, in.kinds, in.histFrom = pg.Rows, pg.Kinds, pg.From
			prev, err := t.Changes(c, topology.ChangeQuery{From: rfc(win.PrevFrom), To: rfc(win.PrevTo)}, topology.Page{Limit: 1})
			if err != nil {
				in.chgErr = err
				return
			}
			in.kPrev = prev.Kinds
			for _, n := range in.kinds {
				in.total[0] += n
			}
			for _, n := range in.kPrev {
				in.total[1] += n
			}
		},
		func() {
			if s.Incidents == nil {
				in.incOff = true
				return
			}
			c, cancel := bg(10 * time.Second)
			defer cancel()
			in.incs, in.incErr = s.IncidentList(c)
		},
	}
	if s.Metrics == nil {
		in.capErr, in.slowErr, in.avErr = errNoMetrics, errNoMetrics, errNoMetrics
	} else {
		jobs = append(jobs,
			func() {
				c, cancel := bg(45 * time.Second)
				defer cancel()
				in.capErr = s.periodCapacity(c, t, in)
			},
			func() {
				c, cancel := bg(60 * time.Second)
				defer cancel()
				in.slowErr = s.periodSlow(c, t, in)
			},
			func() {
				c, cancel := bg(30 * time.Second)
				defer cancel()
				in.avail, in.avErr = s.periodAvail(c, win)
			},
		)
	}
	runLimited(3, jobs...)
	rep := buildPeriod(in, time.Now())
	if win.Period == "month" && s.Metrics != nil { // service level compliance (dell_slo.go)
		rep.Sections = append(rep.Sections, s.sloReportSection(t, win))
	}
	if sum, err := t.Summary(ctx); err == nil {
		rep.BuiltAt = sum.BuiltAt
	}
	return rep
}

// problemCounts counts the problems raised and cleared in a window from the
// change history. A grouped row ("HBA not logged in: 412 cleared: ...")
// counts its number.
func problemCounts(ctx context.Context, t *topology.Snapshot, from, to string) (raised, cleared int, err error) {
	for off := 0; off < 10000; off += 1000 {
		pg, err := t.Changes(ctx, topology.ChangeQuery{From: from, To: to, Kinds: []string{topology.ChangeProblem}}, topology.Page{Limit: 1000, Offset: off})
		if err != nil {
			return raised, cleared, err
		}
		for _, c := range pg.Rows {
			n := groupedCount(c.Detail, c.Action)
			if c.Action == "cleared" {
				cleared += n
			} else {
				raised += n
			}
		}
		if off+1000 >= pg.Total {
			break
		}
	}
	return raised, cleared, nil
}

var reGrouped = regexp.MustCompile(`^[^:]+: ([\d,]+) `)

// groupedCount is the number a grouped problem row stands for, else 1.
func groupedCount(detail, act string) int {
	if m := reGrouped.FindStringSubmatch(detail); m != nil && strings.Contains(detail, " "+act+": ") {
		if n, err := strconv.Atoi(strings.ReplaceAll(m[1], ",", "")); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// periodCapacity: each owner's used space now and its growth over this and
// the previous period (the storage group metric at three points, shared out
// to owners as the Capacity page does), and the runway of the fullest pool
// it uses (the Capacity page's 90-day forecast).
func (s *Server) periodCapacity(ctx context.Context, t *topology.Snapshot, in *periodIn) error {
	hs, err := t.Holdings(ctx)
	if err != nil {
		return err
	}
	span := in.win.To.Sub(in.win.From)
	end := in.win.To
	ser, err := s.Metrics.QueryRange(ctx, "max by (array, id) (last_over_time("+allocMetric+"[2h]))", end.Add(-2*span), end, span)
	if err != nil {
		return err
	}
	cur, prev := map[string][2]*float64{}, map[string][2]*float64{}
	for _, x := range ser {
		var p [3]*float64 // two periods ago, one, now
		for _, pt := range x.Points {
			v := pt[1] * (1 << 30)
			if math.IsNaN(v) {
				continue
			}
			for i, at := range []time.Time{end.Add(-2 * span), end.Add(-span), end} {
				if int64(pt[0]) == at.Unix() {
					p[i] = &v
				}
			}
		}
		k := x.Labels["array"] + "/" + x.Labels["id"]
		if p[2] != nil {
			cur[k] = [2]*float64{p[2], p[1]}
		}
		if p[1] != nil {
			prev[k] = [2]*float64{p[1], p[0]}
		}
	}
	rules := compileOwners(s.owners())
	now := buildBreakdown(hs, rules, cur)
	before := buildBreakdown(hs, rules, prev)
	in.owners = now.owners
	in.ownerPrev = map[string]*float64{}
	for _, o := range before.owners {
		in.ownerPrev[o.Owner] = o.Growth
	}
	capa, err := s.capCache.get("90d", func() (*capacityResp, error) {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		resp := s.loadCapacity(c, "90d", 90, time.Now())
		if len(resp.Errors) == len(capacitySources) {
			return nil, errors.New(strings.Join(resp.Errors, "; "))
		}
		return resp, nil
	})
	if err == nil {
		in.pools = capa.Pools
		in.runway, in.runwayPool = ownerRunway(hs, rules, capa.Pools)
	}
	return nil
}

// ownerRunway is, per owner, the days left of the fullest pool it has
// storage on: a PowerMax array's pools (a storage group's pool is not in the
// inventory, so every pool of the array), a PowerFlex volume's own pool.
func ownerRunway(hs []topology.Holding, rules []ownerRule, pools []Pool) (map[string]float64, map[string]string) {
	type pk struct{ plat, sys string }
	byArr := map[pk][]Pool{}
	for _, p := range pools {
		if p.DaysLeft != nil {
			byArr[pk{p.Platform, p.Array}] = append(byArr[pk{p.Platform, p.Array}], p)
		}
	}
	days, name := map[string]float64{}, map[string]string{}
	seen := map[string]bool{}
	for i := range hs {
		h := &hs[i]
		o, _ := ownerOf(rules, h)
		k := o + "\x00" + h.Platform + "\x00" + h.Array + "\x00" + strings.Join(h.Groups, ",")
		if seen[k] {
			continue
		}
		seen[k] = true
		for _, p := range byArr[pk{h.Platform, h.Array}] {
			if h.Platform == "powerflex" && !slices.Contains(h.Groups, p.Name) {
				continue
			}
			if d, ok := days[o]; !ok || *p.DaysLeft < d {
				days[o], name[o] = *p.DaysLeft, h.Array+" "+p.Name
			}
		}
	}
	return days, name
}

// slowHoursQ counts, per object, the hours of a window whose hourly average
// write latency was at or over the floor (one instant read at the window's
// end; > 0 leaves out the objects never slow).
func slowHoursQ(metric, by string, floor float64, days int) string {
	return fmt.Sprintf("sum by (%s) (sum_over_time((avg_over_time(%s[1h]) >= bool %g)[%dd:1h])) > 0", by, metric, floor, days)
}

func (s *Server) periodSlow(ctx context.Context, t *topology.Snapshot, in *periodIn) error {
	floor := lim().SlowMs
	gkey := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	vq := slowHoursQ("sanset_vm_write_latency_ms", "vc, vm", floor, in.win.Days)
	gq := slowHoursQ("sanset_powermax_storage_group_write_response_time", "array, id", floor, in.win.Days)
	var e [4]error
	parallel(
		func() { in.vmH, e[0] = s.instantAt(ctx, vq, in.win.To, vmKeyOf) },
		func() { in.vmHPrev, e[1] = s.instantAt(ctx, vq, in.win.PrevTo, vmKeyOf) },
		func() { in.grpH, e[2] = s.instantAt(ctx, gq, in.win.To, gkey) },
		func() { in.grpHPrev, e[3] = s.instantAt(ctx, gq, in.win.PrevTo, gkey) },
	)
	vi := s.vmNameIndex(t)
	in.vmH, in.vmHPrev = vi.canon(in.vmH), vi.canon(in.vmHPrev)
	for _, m := range []map[string]float64{in.vmH, in.vmHPrev, in.grpH, in.grpHPrev} {
		for k, v := range m {
			if v <= 0 {
				delete(m, k)
			}
		}
	}
	return errors.Join(e[:]...)
}

// periodAvail reads every source's last success time over both periods
// every 15 minutes and counts the samples
// where its numbers were fresh by the Sources page's limits.
func (s *Server) periodAvail(ctx context.Context, win periodWin) ([]srcAvail, error) {
	// 15 minutes for a month too: 5,760 points per source, and an hourly
	// sample would miss most outages shorter than an hour.
	step := 15 * time.Minute
	ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance) (sanset_source_last_success_timestamp)", win.PrevFrom.Add(step), win.To, step)
	if err != nil {
		return nil, err
	}
	return availOf(ser2pts(ser), win, step), nil
}

type availSeries struct {
	Type, Name string
	Points     [][2]float64
}

func ser2pts(ser []metrics.Series) []availSeries {
	out := make([]availSeries, 0, len(ser))
	for _, x := range ser {
		out = append(out, availSeries{Type: x.Labels["source"], Name: x.Labels["instance"], Points: x.Points})
	}
	return out
}

// availOf is availability per source and period. A sample is fresh when the
// last success is within the type's stale limit (plus one step, the
// sampling). A missing sample after the source's first one counts as stale.
// Pure, for tests.
func availOf(ser []availSeries, win periodWin, step time.Duration) []srcAvail {
	byKey := map[string]*srcAvail{}
	var keys []string
	for _, x := range ser {
		if x.Name == "" || len(x.Points) == 0 {
			continue
		}
		limit := staleLimit(x.Type, 0) + step
		at := map[int64]bool{}
		for _, p := range x.Points {
			at[int64(p[0])] = !math.IsNaN(p[1]) && time.Duration(p[0]-p[1])*time.Second <= limit
		}
		first := int64(x.Points[0][0])
		var pct [2]*float64
		longest := 0
		for i, w := range [][2]time.Time{{win.From, win.To}, {win.PrevFrom, win.PrevTo}} {
			n, ok, run := 0, 0, 0
			for ts := w[0].Add(step); !ts.After(w[1]); ts = ts.Add(step) {
				u := ts.Unix()
				if u < first {
					continue
				}
				n++
				if at[u] {
					ok++
					run = 0
					continue
				}
				run++
				if i == 0 {
					longest = max(longest, run)
				}
			}
			if n > 0 {
				v := 100 * float64(ok) / float64(n)
				pct[i] = &v
			}
		}
		if pct[0] == nil {
			continue
		}
		k := x.Type + "/" + x.Name
		a := &srcAvail{Type: x.Type, Name: x.Name, Pct: *pct[0], Prev: pct[1], LongestMin: longest * int(step.Minutes())}
		if old := byKey[k]; old != nil && old.Pct >= a.Pct {
			continue
		}
		if byKey[k] == nil {
			keys = append(keys, k)
		}
		byKey[k] = a
	}
	out := make([]srcAvail, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	slices.SortFunc(out, func(a, b srcAvail) int {
		return cmp.Or(cmp.Compare(a.Pct, b.Pct), cmp.Compare(a.Type, b.Type), cmp.Compare(a.Name, b.Name))
	})
	return out
}

// buildPeriod turns the loaders' answers into the report. Pure, for tests.
func buildPeriod(in *periodIn, now time.Time) *PeriodReport {
	w := in.win
	r := &PeriodReport{Period: w.Period, Days: w.Days, From: w.From, To: w.To, PrevFrom: w.PrevFrom, PrevTo: w.PrevTo, At: now, SlowMs: lim().SlowMs}
	r.Sections = []ReportSection{
		periodCapacity(in), periodSlowSec(in), periodIncidents(in, now), periodChecks(in), periodSources(in), periodChanges(in),
	}
	for _, sec := range r.Sections {
		for _, c := range sec.Counts {
			if c.head {
				r.Headline = append(r.Headline, c)
			}
		}
	}
	return r
}

func pf(v float64) *float64 { return &v }

func tbytes(b float64) float64 { return math.Round(b/(1<<40)*10) / 10 }

func periodCapacity(in *periodIn) ReportSection {
	sec := ReportSection{ID: "capacity", Title: "Capacity by owner", Link: "/capacity?view=owners"}
	if in.capErr != nil {
		sec.Summary, sec.Note = "Capacity unavailable.", "Capacity: "+errText(in.capErr)
		return sec
	}
	var used, grow, growPrev float64
	var hasGrow, hasPrev bool
	for _, o := range in.owners {
		if o.Used != nil {
			used += *o.Used
		}
		if o.Growth != nil {
			grow, hasGrow = grow+*o.Growth, true
		}
		if p := in.ownerPrev[o.Owner]; p != nil {
			growPrev, hasPrev = growPrev+*p, true
		}
	}
	gc := ReportCount{Label: "Growth", N: tbytes(grow), Unit: "TB", Level: "info", head: true}
	if hasPrev {
		gc.Prev = pf(tbytes(growPrev))
	}
	if !hasGrow {
		gc.Text = "unknown"
	}
	var soon, warn float64
	for _, p := range in.pools {
		if p.DaysLeft != nil && *p.DaysLeft < runwayCrit {
			soon++
		} else if p.DaysLeft != nil && *p.DaysLeft < runwayWarn {
			warn++
		}
	}
	sec.Counts = []ReportCount{
		{Label: "Used", N: tbytes(used), Unit: "TB", Level: "info"}, gc,
		{Label: "Pools full within 30 days", N: soon, Level: level(soon, "crit"), head: true},
		{Label: "Pools full within 90 days", N: warn, Level: level(warn, "warn")},
	}
	rows := slices.Clone(in.owners)
	slices.SortFunc(rows, func(a, b OwnerCap) int {
		ga, gb := ptrOr(a.Growth, math.Inf(-1)), ptrOr(b.Growth, math.Inf(-1))
		return cmp.Or(cmp.Compare(gb, ga), cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Owner, b.Owner))
	})
	tbl := ReportTable{Title: "Owners growing fastest", Cols: []string{"Owner", "Used", "Growth", "Previous", "Runway", "Fullest pool"}, Total: len(rows), Link: "/capacity?view=owners"}
	for _, o := range rows[:min(periodTop, len(rows))] {
		run := "–"
		if d, ok := in.runway[o.Owner]; ok {
			run = fmt.Sprintf("%.0f days", d)
		}
		tbl.Rows = append(tbl.Rows, []string{o.Owner, sizeOr(o.Used), signedSize(o.Growth), signedSize(in.ownerPrev[o.Owner]), run, cmp.Or(in.runwayPool[o.Owner], "–")})
		tbl.Links = append(tbl.Links, "/capacity?view=groups&owner="+urlQ(o.Owner))
	}
	if len(tbl.Rows) > 0 {
		sec.Tables = []ReportTable{tbl}
	}
	sec.Summary = fmt.Sprintf("%s used, %s growth over %d days.", sizeText(used), strings.TrimPrefix(signedSize(pf(grow)), "+"), in.win.Days)
	sec.Note = "Used and growth are PowerMax allocated space shared out to owners (PowerFlex volumes have no used number). Runway: the fullest pool on the owner's arrays, from the 90-day trend."
	return sec
}

func ptrOr(p *float64, d float64) float64 {
	if p == nil {
		return d
	}
	return *p
}

func sizeOr(p *float64) string {
	if p == nil {
		return "–"
	}
	return sizeText(*p)
}

func signedSize(p *float64) string {
	if p == nil {
		return "–"
	}
	if *p < 0 {
		return "-" + sizeText(-*p)
	}
	return "+" + sizeText(*p)
}

func sumMap(m map[string]float64) float64 {
	var s float64
	for _, v := range m {
		s += v
	}
	return s
}

// topKeys are a map's keys, highest value first.
func topKeys(m map[string]float64) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.SortFunc(ks, func(a, b string) int { return cmp.Or(cmp.Compare(m[b], m[a]), cmp.Compare(a, b)) })
	return ks
}

func hrs(v float64) string { return strconv.FormatFloat(v, 'f', 0, 64) }

func periodSlowSec(in *periodIn) ReportSection {
	sec := ReportSection{ID: "slow", Title: "Time spent slow", Link: "/heatmap"}
	if in.slowErr != nil && in.vmH == nil && in.grpH == nil {
		sec.Summary, sec.Note = "Latency history unavailable.", "Slow time: "+errText(in.slowErr)
		return sec
	}
	vmh, gh := sumMap(in.vmH), sumMap(in.grpH)
	sec.Counts = []ReportCount{
		{Label: "VM-hours slow", N: vmh, Prev: pf(sumMap(in.vmHPrev)), Level: level(vmh, "warn"), head: true},
		{Label: "VMs slow for an hour or more", N: float64(len(in.vmH)), Prev: pf(float64(len(in.vmHPrev))), Level: level(float64(len(in.vmH)), "warn")},
		{Label: "Storage group hours slow", N: gh, Prev: pf(sumMap(in.grpHPrev)), Level: level(gh, "warn")},
	}
	if ks := topKeys(in.grpH); len(ks) > 0 {
		t := ReportTable{Title: "Storage groups slow longest", Cols: []string{"Array", "Storage group", "Hours slow", "Previous"}, Total: len(ks), Link: "/heatmap"}
		for _, k := range ks[:min(periodTop, len(ks))] {
			arr, g, _ := strings.Cut(k, "/")
			t.Rows = append(t.Rows, []string{arr, g, hrs(in.grpH[k]), hrs(in.grpHPrev[k])})
		}
		// Per array: its groups' slow hours added up.
		arrH, arrN, arrP := map[string]float64{}, map[string]int{}, map[string]float64{}
		for k, v := range in.grpH {
			a, _, _ := strings.Cut(k, "/")
			arrH[a] += v
			arrN[a]++
		}
		for k, v := range in.grpHPrev {
			a, _, _ := strings.Cut(k, "/")
			arrP[a] += v
		}
		at := ReportTable{Title: "Arrays by slow group-hours", Cols: []string{"Array", "Group-hours slow", "Groups slow", "Previous"}, Total: len(arrH), Link: "/heatmap"}
		for _, a := range topKeys(arrH)[:min(periodTop, len(arrH))] {
			at.Rows = append(at.Rows, []string{a, hrs(arrH[a]), strconv.Itoa(arrN[a]), hrs(arrP[a])})
		}
		sec.Tables = append(sec.Tables, at, t)
	}
	if ks := topKeys(in.vmH); len(ks) > 0 {
		t := ReportTable{Title: "VMs slow longest", Cols: []string{"VM", "vCenter", "Hours slow", "Previous"}, Total: len(ks), Link: "/vms?slow=1"}
		for _, k := range ks[:min(periodTop, len(ks))] {
			vc, name := splitVMKey(k)
			t.Rows = append(t.Rows, []string{name, vc, hrs(in.vmH[k]), hrs(in.vmHPrev[k])})
			t.Links = append(t.Links, vmLink(vc, name))
		}
		sec.Tables = append(sec.Tables, t)
	}
	sec.Summary = summaryOf(sec.Counts, fmt.Sprintf("No VM or storage group averaged %g ms or more for an hour.", lim().SlowMs))
	sec.Note = fmt.Sprintf("An hour is slow when its average write latency is %g ms or more (api.thresholds.slow_ms). PowerMax storage groups and VMs (Aria).", lim().SlowMs)
	if in.slowErr != nil {
		sec.Note += " Part missing: " + in.slowErr.Error()
	}
	return sec
}

// incCause names what an incident was about, from its leading member: an
// active root cause first, else its first signal.
func incCause(in *incidents.Incident) string {
	if len(in.Members) == 0 {
		return "Other"
	}
	lead := in.Members[0]
	for _, m := range in.Members {
		if m.Source == incidents.SrcRootCause {
			lead = m
			break
		}
	}
	k := lead.Key
	switch {
	case strings.HasPrefix(k, "rc:"):
		kind, _, _ := strings.Cut(strings.TrimPrefix(k, "rc:"), ":")
		return cmp.Or(causeWords[kind], "Root cause: "+kind)
	case strings.HasPrefix(k, "off:"):
		return "Latency far off its normal"
	case strings.HasPrefix(k, "check:"):
		id, _, _ := strings.Cut(strings.TrimPrefix(k, "check:"), ":")
		for _, c := range topology.Checks {
			if c.ID == id {
				return "Setup check: " + c.Title
			}
		}
		return "Setup check: " + id
	case strings.HasPrefix(k, "stale:"):
		typ, _, _ := strings.Cut(strings.TrimPrefix(k, "stale:"), "/")
		return "Source stale: " + typ
	case strings.HasPrefix(k, "grafana:"):
		return "Grafana alert: " + cmp.Or(lead.Labels["alertname"], "unnamed")
	}
	return "Other"
}

var causeWords = map[string]string{
	"director": "Busy FE directors", "writepend": "Write pending", "srdf": "SRDF/S slows writes", "array": "Array slow",
	"group": "Storage group slow", "pool": "PowerFlex pool", "aggr": "ONTAP aggregate", "fabric": "Fabric (slow drain, busy port)",
	"fi": "Fabric interconnect", "host": "Host side",
}

func periodIncidents(in *periodIn, now time.Time) ReportSection {
	sec := ReportSection{ID: "incidents", Title: "Incidents", Link: "/incidents"}
	switch {
	case in.incOff:
		sec.Summary = "Incidents are not set up on this SANset."
		return sec
	case in.incErr != nil:
		sec.Summary, sec.Note = "Incidents unavailable.", "Incidents: "+errText(in.incErr)
		return sec
	}
	w := in.win
	inWin := func(t time.Time, a, b time.Time) bool { return !t.Before(a) && t.Before(b) }
	var opened, closed, openNow, pOpened, pClosed float64
	type agg struct {
		n, prev int
		longest time.Duration
	}
	by := map[string]*agg{}
	var mine []*incidents.Incident
	for _, x := range in.incs {
		cause := incCause(x)
		a := by[cause]
		if a == nil {
			a = &agg{}
			by[cause] = a
		}
		if x.Open() {
			openNow++
		}
		if !x.Start.Before(w.From) { // up to now: the current hour too
			opened++
			a.n++
			mine = append(mine, x)
			end := now
			if x.End != nil {
				end = *x.End
			}
			a.longest = max(a.longest, end.Sub(x.Start))
		}
		if x.End != nil && !x.End.Before(w.From) {
			closed++
		}
		if inWin(x.Start, w.PrevFrom, w.PrevTo) {
			pOpened++
			a.prev++
		}
		if x.End != nil && inWin(*x.End, w.PrevFrom, w.PrevTo) {
			pClosed++
		}
	}
	// Closed incidents are kept 30 days: a month's previous period is partial.
	partial := now.Sub(w.PrevFrom) > incKeepDays*24*time.Hour
	prev := func(v float64) *float64 {
		if partial {
			return nil
		}
		return pf(v)
	}
	sec.Counts = []ReportCount{
		{Label: "Incidents opened", N: opened, Prev: prev(pOpened), Level: level(opened, "warn"), head: true},
		{Label: "Incidents closed", N: closed, Prev: prev(pClosed), Level: "info"},
		{Label: "Incidents open now", N: openNow, Level: level(openNow, "warn")},
	}
	var causes []string
	for c, a := range by {
		if a.n > 0 || a.prev > 0 {
			causes = append(causes, c)
		}
	}
	slices.SortFunc(causes, func(a, b string) int {
		return cmp.Or(cmp.Compare(by[b].n, by[a].n), cmp.Compare(by[b].prev, by[a].prev), cmp.Compare(a, b))
	})
	if len(causes) > 0 {
		t := ReportTable{Title: "Top causes", Cols: []string{"Cause", "Incidents", "Previous", "Longest"}, Total: len(causes), Link: "/incidents"}
		for _, c := range causes[:min(periodTop, len(causes))] {
			p := strconv.Itoa(by[c].prev)
			if partial {
				p = "–"
			}
			t.Rows = append(t.Rows, []string{c, strconv.Itoa(by[c].n), p, durText(by[c].longest)})
		}
		sec.Tables = append(sec.Tables, t)
	}
	if len(mine) > 0 {
		slices.SortFunc(mine, func(a, b *incidents.Incident) int { return cmp.Or(b.Start.Compare(a.Start), cmp.Compare(a.ID, b.ID)) })
		t := ReportTable{Title: "Incidents opened", Cols: []string{"Incident", "Title", "Started", "Lasted"}, Total: len(mine), Link: "/incidents"}
		for _, x := range mine[:min(periodTop, len(mine))] {
			end, lasted := now, ""
			if x.End != nil {
				end = *x.End
			} else {
				lasted = "open, "
			}
			t.Rows = append(t.Rows, []string{x.ID, x.Name(), siteStamp(x.Start.Format(time.RFC3339)), lasted + durText(end.Sub(x.Start))})
			t.Links = append(t.Links, "/incidents/"+x.ID)
		}
		sec.Tables = append(sec.Tables, t)
	}
	sec.Summary = summaryOf(sec.Counts, "No incident in the period.")
	if partial {
		sec.Note = "Closed incidents are kept 30 days: no comparison with the previous month."
	}
	return sec
}

func durText(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%.0f days", d.Hours()/24)
	case d >= 2*time.Hour:
		return fmt.Sprintf("%.0f h", d.Hours())
	}
	return fmt.Sprintf("%d min", max(0, int(d.Minutes())))
}

func periodChecks(in *periodIn) ReportSection {
	sec := ReportSection{ID: "checks", Title: "SAN health checks", Link: "/checks"}
	if in.chkErr != nil && in.finds == nil {
		sec.Summary, sec.Note = "Check findings unavailable.", "Checks: "+errText(in.chkErr)
		return sec
	}
	w := in.win
	type agg struct{ cur, prev, open int }
	by := map[string]*agg{}
	var cur, prev, open float64
	for _, f := range in.finds {
		if in.counts != nil && !in.counts(f) {
			continue
		}
		a := by[f.Check]
		if a == nil {
			a = &agg{}
			by[f.Check] = a
		}
		a.open++
		open++
		at, err := time.Parse(time.RFC3339, f.FirstSeen)
		if err != nil {
			continue
		}
		// Findings of the first build are the estate as found, not new.
		if hf, err := time.Parse(time.RFC3339, in.histFrom); err == nil && at.Sub(hf) < time.Hour {
			continue
		}
		switch {
		case !at.Before(w.From):
			a.cur++
			cur++
		case !at.Before(w.PrevFrom) && at.Before(w.PrevTo):
			a.prev++
			prev++
		}
	}
	raised, cleared := float64(in.prob[0][0]), float64(in.prob[0][1])
	sec.Counts = []ReportCount{
		{Label: "Check findings new", N: cur, Prev: pf(prev), Level: level(cur, "warn"), head: true},
		{Label: "Check findings open now", N: open, Level: level(open, "warn")},
		{Label: "Problems raised", N: raised, Prev: pf(float64(in.prob[1][0])), Level: level(raised, "warn")},
		{Label: "Problems fixed", N: cleared, Prev: pf(float64(in.prob[1][1])), Level: "info"},
	}
	title := map[string]topology.Check{}
	for _, c := range topology.Checks {
		title[c.ID] = c
	}
	var ids []string
	for id, a := range by {
		if a.cur > 0 || a.prev > 0 {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(by[b].cur, by[a].cur), cmp.Compare(by[b].open, by[a].open), cmp.Compare(a, b))
	})
	if len(ids) > 0 {
		t := ReportTable{Title: "New findings by check", Cols: []string{"Severity", "Check", "New", "Previous", "Open now"}, Total: len(ids), Link: "/checks"}
		for _, id := range ids[:min(periodTop, len(ids))] {
			c := title[id]
			t.Rows = append(t.Rows, []string{cmp.Or(c.Severity, "info"), cmp.Or(c.Title, id), strconv.Itoa(by[id].cur), strconv.Itoa(by[id].prev), strconv.Itoa(by[id].open)})
			t.Links = append(t.Links, "/checks?open="+urlQ(id))
		}
		sec.Tables = append(sec.Tables, t)
	}
	sec.Summary = summaryOf(sec.Counts, "No new check finding.")
	sec.Note = "New: first seen in the period and still open (ignored, snoozed and in-maintenance findings left out). Raised and fixed: problems SANset flags, from the change history."
	return sec
}

func availText(v float64) string {
	if v >= 99.95 && v < 100 {
		return "99.9%"
	}
	return strconv.FormatFloat(math.Floor(v*10)/10, 'f', 1, 64) + "%"
}

func periodSources(in *periodIn) ReportSection {
	sec := ReportSection{ID: "sources", Title: "Sources availability", Link: "/sources"}
	if in.avErr != nil {
		sec.Summary, sec.Note = "Source history unavailable.", "Sources: "+errText(in.avErr)
		return sec
	}
	if len(in.avail) == 0 {
		sec.Summary = "No source reported in the period."
		return sec
	}
	var sum, psum float64
	var pn int
	var under, punder float64
	for _, a := range in.avail {
		sum += a.Pct
		if a.Pct < availGoodPct {
			under++
		}
		if a.Prev != nil {
			psum += *a.Prev
			pn++
			if *a.Prev < availGoodPct {
				punder++
			}
		}
	}
	avg := sum / float64(len(in.avail))
	c := ReportCount{Label: "Source availability", N: math.Floor(avg*10) / 10, Text: availText(avg), Level: "ok", head: true}
	switch {
	case avg < 95:
		c.Level = "crit"
	case avg < availGoodPct:
		c.Level = "warn"
	}
	uc := ReportCount{Label: "Sources under 99%", N: under, Level: level(under, "warn")}
	if pn > 0 {
		p := psum / float64(pn)
		c.Prev, c.PrevText = pf(math.Floor(p*10)/10), availText(p)
		uc.Prev = pf(punder)
	}
	sec.Counts = []ReportCount{c, uc}
	t := ReportTable{Title: "Least available sources", Cols: []string{"Source", "Type", "Available", "Previous", "Longest gap"}, Total: len(in.avail), Link: "/sources"}
	for _, a := range in.avail[:min(periodTop, len(in.avail))] {
		p := "–"
		if a.Prev != nil {
			p = availText(*a.Prev)
		}
		gap := "–"
		if a.LongestMin > 0 {
			gap = durText(time.Duration(a.LongestMin) * time.Minute)
		}
		t.Rows = append(t.Rows, []string{a.Name, a.Type, availText(a.Pct), p, gap})
	}
	sec.Tables = []ReportTable{t}
	sec.Summary = fmt.Sprintf("%s average over %d sources.", availText(avg), len(in.avail))
	sec.Note = "Available: the share of 15-minute samples where the source's numbers were within its stale limit (api.stale_after)."
	return sec
}

func periodChanges(in *periodIn) ReportSection {
	sec := ReportSection{ID: "changes", Title: "What changed", Link: "/history"}
	if in.chgErr != nil {
		sec.Summary, sec.Note = "Change history unavailable.", "Changes: "+errText(in.chgErr)
		return sec
	}
	sec.Counts = []ReportCount{{Label: "Changes", N: float64(in.total[0]), Prev: pf(float64(in.total[1])), Level: "info", head: true}}
	var kinds []string
	for k := range in.kinds {
		kinds = append(kinds, k)
	}
	for k := range in.kPrev {
		if _, ok := in.kinds[k]; !ok {
			kinds = append(kinds, k)
		}
	}
	slices.SortFunc(kinds, func(a, b string) int {
		return cmp.Or(cmp.Compare(in.kinds[b], in.kinds[a]), cmp.Compare(in.kPrev[b], in.kPrev[a]), cmp.Compare(a, b))
	})
	if len(kinds) > 0 {
		t := ReportTable{Title: "Changes by kind", Cols: []string{"Kind", "This period", "Previous"}, Total: len(kinds), Link: "/history"}
		for _, k := range kinds[:min(periodTop, len(kinds))] {
			t.Rows = append(t.Rows, []string{k, strconv.Itoa(in.kinds[k]), strconv.Itoa(in.kPrev[k])})
		}
		sec.Tables = append(sec.Tables, t)
	}
	if len(in.notable) > 0 {
		t := ReportTable{Title: "Latest changes made to the SAN", Cols: []string{"When", "Kind", "Object", "Detail"}, Total: in.notableTotal(), Link: "/history?kind=" + strings.Join(notableKinds, ",")}
		for _, c := range in.notable {
			t.Rows = append(t.Rows, []string{siteStamp(c.At), c.Kind, c.Object, c.Detail})
		}
		sec.Tables = append(sec.Tables, t)
	}
	if in.total[0] == 0 {
		sec.Summary = "No change recorded in the period."
	} else {
		sec.Summary = fmt.Sprintf("%d changes recorded.", in.total[0])
	}
	return sec
}

func (in *periodIn) notableTotal() int {
	n := 0
	for _, k := range notableKinds {
		n += in.kinds[k]
	}
	return max(n, len(in.notable))
}

func urlQ(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "%", "%25"), "&", "%26") }

// prevText is a count's previous-period value as text ("" = none).
func prevText(c ReportCount) string {
	if c.PrevText != "" {
		return c.PrevText
	}
	if c.Prev == nil {
		return ""
	}
	p := c
	p.N, p.Text = *c.Prev, ""
	return countText(p)
}

func (r *PeriodReport) title() string {
	w := "weekly"
	if r.Period == "month" {
		w = "monthly"
	}
	return fmt.Sprintf("SANset %s report, %s to %s", w, r.From.Local().Format(time.DateOnly), r.To.Local().Format(time.DateOnly))
}

// Markdown is the report as Markdown, for a mail job or the AI brain.
func (r *PeriodReport) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", r.title())
	fmt.Fprintf(&b, "The %d days to %s, compared with the %d days before (%s to %s).",
		r.Days, r.To.Local().Format("2006-01-02 15:04 MST"), r.Days, r.PrevFrom.Local().Format(time.DateOnly), r.PrevTo.Local().Format(time.DateOnly))
	if r.BuiltAt != "" {
		fmt.Fprintf(&b, " Topology built %s.", siteStamp(r.BuiltAt))
	}
	b.WriteString("\n\n## Headline\n\n")
	for _, c := range r.Headline {
		fmt.Fprintf(&b, "- %s: %s%s\n", c.Label, countText(c), prevPart(c))
	}
	for _, s := range r.Sections {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", s.Title, s.Summary)
		var cs []string
		for _, c := range s.Counts {
			cs = append(cs, fmt.Sprintf("%s %s%s", c.Label, countText(c), prevPart(c)))
		}
		if len(cs) > 0 {
			fmt.Fprintf(&b, "\n%s\n", strings.Join(cs, " · "))
		}
		for _, t := range s.Tables {
			fmt.Fprintf(&b, "\n**%s** (%d of %d, all on %s)\n\n", t.Title, len(t.Rows), t.Total, t.Link)
			fmt.Fprintf(&b, "| %s |\n|%s\n", strings.Join(t.Cols, " | "), strings.Repeat(" --- |", len(t.Cols)))
			for _, row := range t.Rows {
				cells := make([]string, len(row))
				for i, c := range row {
					cells[i] = mdCell(c)
				}
				fmt.Fprintf(&b, "| %s |\n", strings.Join(cells, " | "))
			}
		}
		if s.Note != "" {
			fmt.Fprintf(&b, "\n_%s_\n", s.Note)
		}
	}
	return b.String()
}

func prevPart(c ReportCount) string {
	if p := prevText(c); p != "" {
		return " (previous " + p + ")"
	}
	return ""
}

// CSV is the report as one CSV file: the counts first (section, measure,
// this period, previous, unit), then each table under a line naming it.
func (r *PeriodReport) CSV() string {
	var b strings.Builder
	w := csv.NewWriter(&b)
	w.Write([]string{r.title()})
	w.Write([]string{"From", r.From.Format(time.RFC3339), "To", r.To.Format(time.RFC3339), "Previous from", r.PrevFrom.Format(time.RFC3339)})
	w.Write(nil)
	w.Write([]string{"Section", "Measure", "This period", "Previous", "Unit"})
	num := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	for _, s := range r.Sections {
		for _, c := range s.Counts {
			cur, prev := num(c.N), ""
			if c.Text == "unknown" || c.Text == "–" {
				cur = ""
			}
			if c.Prev != nil {
				prev = num(*c.Prev)
			}
			unit := c.Unit
			if strings.HasSuffix(c.Text, "%") {
				unit = "%"
			}
			w.Write([]string{s.Title, c.Label, cur, prev, unit})
		}
	}
	for _, s := range r.Sections {
		for _, t := range s.Tables {
			w.Write(nil)
			w.Write([]string{s.Title + ": " + t.Title})
			w.Write(t.Cols)
			for _, row := range t.Rows {
				w.Write(row)
			}
		}
	}
	w.Flush()
	return b.String()
}

// periodReport answers /api/report?period=week|month[&format=md|csv].
func (s *Server) periodReport(w http.ResponseWriter, r *http.Request, win periodWin, err error) {
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	rep, err := s.loadPeriodCached(win)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	switch r.URL.Query().Get("format") {
	case "md", "markdown", "text":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(rep.Markdown()))
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="sanset-%s-report-%s.csv"`, rep.Period, rep.To.Local().Format(time.DateOnly)))
		w.Write([]byte(rep.CSV()))
	default:
		writeJSON(w, rep)
	}
}
