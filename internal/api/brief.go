package api

// Morning brief (docs/brief.md): one short screen for 8 AM. What broke
// overnight and whether it still is, what changed, pools about to fill, new
// failing checks, sources that went quiet, and the top 3 things to do.
// GET /api/brief?hours=12 (1..48), format=md for the AI brain.
//
// It reuses what the pages already load and cache (estate root causes,
// capacity, freshness, check findings, the change history) and adds two
// light range reads: PowerMax storage group latency over the window (for
// start and end times) and each source's last success (for gaps overnight).

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

const (
	briefTTL     = 5 * time.Minute
	briefStep    = 10 * time.Minute
	briefMaxRows = 6
	briefTodo    = 3
)

// BriefItem is one line of the brief.
type BriefItem struct {
	Text  string
	Level string     // crit | warn | ok | info
	Link  string     `json:",omitempty"`
	Start *time.Time `json:",omitempty"` // when it started (nil: unknown)
	End   *time.Time `json:",omitempty"` // when it ended (nil: still open)
	Open  bool       // still broken now
	VMs   int        `json:",omitempty"`
	full  bool       // a runway row for a pool full now, not one filling up
}

// Brief is the morning brief.
type Brief struct {
	Hours    int
	From, To time.Time
	At       time.Time
	Headline string // one answer-first line
	Broke    []BriefItem
	BrokeN   int // root causes open now, all of them (Broke lists the first ones)
	Changes  []BriefItem
	ChangesN int
	Runway   []BriefItem
	Surges   []BriefItem // pools that grew far more than usual in the last 3 hours (surge.go)
	Checks   []BriefItem
	ChecksN  int // new findings in the window
	Stale    []BriefItem
	StaleN   int // stale lines before the cut to briefMaxRows
	// Events are ONTAP EMS storage events raised in the window or still
	// active (Harvest, docs/ems.md), worst first; EventsN counts them all.
	Events  []BriefItem
	EventsN int
	// Expiring: certificates, licences and contracts ending within 30 days
	// (docs/expiry.md). Muted: root causes and findings snoozed or in a
	// maintenance window now (not counted above).
	Expiring  []BriefItem
	ExpiringN int `json:",omitempty"` // before the cut to briefMaxRows
	Muted     int `json:",omitempty"`
	Todo      []BriefItem
	// Logs is what syslog showed in the window (events on: docs/events.md):
	// hosts getting QUEUE FULL, dead paths, port-monitor trips, new log patterns.
	Logs     []BriefItem `json:",omitempty"`
	Notes    []string    `json:",omitempty"` // what could not be read
	NoRunway bool        `json:",omitempty"` // no array configured: no "No pool fills" line
	// RunwayNote: what the runway list cannot see (pools too new for a trend,
	// old numbers, arrays with no pool numbers), said after it.
	RunwayNote string `json:",omitempty"`
}

// span is one stretch of time something was bad.
type span struct {
	Start, End float64 // unix seconds; End is the last bad sample
	Worst      float64
	Open       bool // bad at the last sample
}

// spans finds the bad stretches in points (sorted by time). A gap longer
// than 1.5 steps, or a good sample, ends a stretch. end is the window end:
// a stretch whose last bad sample is within 1.5 steps of it is open.
func spans(points [][2]float64, step, end float64, bad func(v float64) bool) []span {
	var out []span
	var cur *span
	for _, p := range points {
		if p[1] != p[1] || !bad(p[1]) {
			cur = nil
			continue
		}
		if cur != nil && p[0]-cur.End <= 1.5*step {
			cur.End, cur.Worst = p[0], max(cur.Worst, p[1])
			continue
		}
		out = append(out, span{Start: p[0], End: p[0], Worst: p[1]})
		cur = &out[len(out)-1]
	}
	for i := range out {
		out[i].Open = end-out[i].End <= 1.5*step
	}
	return out
}

// briefIn is what buildBrief reads. A nil part means it could not be read.
type briefIn struct {
	from, to time.Time
	est      *Estate
	estErr   error
	groups   map[string][]span // array/sg -> slow stretches
	grpErr   error
	srcGaps  map[string][]span // type/name -> stale stretches
	srcLabel map[string]string // type/name -> "Unisphere unis02"
	fresh    *freshnessResp
	capa     *capacityResp
	capErr   error
	surges   *surgesResp
	checks   []topology.CheckResult
	findings []topology.Finding
	chkErr   error
	changes  *topology.ChangePage
	chgErr   error
	ignored  func(topology.Finding) bool
	ems      []ontap.Event
	emsErr   error
	logs     *events.Set // nil: events off or not read
	logsErr  error
	patterns *patternsResp
	expiring []ExpiryItem
	muted    int // causes left out: snoozed or in maintenance
}

func (s *Server) brief(w http.ResponseWriter, r *http.Request) {
	hours := 12
	if v := r.URL.Query().Get("hours"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 48 {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("hours: want 1 to 48"))
			return
		}
		hours = n
	}
	b, err := s.loadBriefCached(hours)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if f := r.URL.Query().Get("format"); f == "md" || f == "markdown" || f == "text" {
		// text/plain, not text/markdown: Firefox offers text/markdown as a download
		// instead of showing it, and the button opens it in a tab to copy from.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(b.Markdown()))
		return
	}
	writeJSON(w, b)
}

// loadBriefCached keeps the brief 5 minutes per window, snapshot and set of
// stale sources.
func (s *Server) loadBriefCached(hours int) (*Brief, error) {
	t, err := s.Snaps.Get()
	if err != nil {
		return nil, err
	}
	sha, _ := s.Snaps.Info()
	return s.briefCache.getTTL(strconv.Itoa(hours)+"|"+sha+"|"+s.freshSig()+"|"+s.triageSig(time.Now()), briefTTL, func() (*Brief, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return s.loadBrief(ctx, t, hours, time.Now()), nil
	})
}

func (s *Server) loadBrief(ctx context.Context, t *topology.Snapshot, hours int, now time.Time) *Brief {
	from := now.Add(-time.Duration(hours) * time.Hour)
	rules := s.checkIgnores()
	tx, _ := s.triageNow()
	in := &briefIn{from: from, to: now, ignored: func(f topology.Finding) bool { return !s.countsFinding(rules, tx, f, now) }}
	if e, err := s.expiriesCached(); err == nil {
		for _, it := range e.Items {
			if it.Level == "crit" || it.Level == "warn" {
				in.expiring = append(in.expiring, it)
			}
		}
	}
	jobs := []func(){
		func() {
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			in.checks, in.chkErr = t.CheckResults(c)
			if in.chkErr == nil {
				in.findings, in.chkErr = s.findings(t, "")
			}
		},
		func() {
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			in.changes, in.chgErr = t.Changes(c, topology.ChangeQuery{From: from.UTC().Format(time.RFC3339), To: now.UTC().Format(time.RFC3339)},
				topology.Page{Limit: briefMaxRows})
		},
	}
	if s.Metrics == nil {
		in.estErr, in.grpErr, in.capErr = errNoMetrics, errNoMetrics, errNoMetrics
	} else {
		jobs = append(jobs,
			func() { in.est, in.estErr = s.estateFor(t, false) },
			func() {
				in.capa, in.capErr = s.capCache.get("90d", func() (*capacityResp, error) {
					c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					return s.loadCapacity(c, "90d", 90, time.Now()), nil
				})
			},
			func() {
				c, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				in.groups, in.grpErr = s.groupSpans(c, from, now)
			},
			func() { in.surges, _ = s.loadSurges() },
			func() {
				in.ems, in.emsErr = s.loadEMS(time.Duration(hours)*time.Hour, strconv.Itoa(hours)+"h")
			},
			func() {
				in.fresh, _ = s.loadFreshness()
				c, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				in.srcGaps, in.srcLabel = s.sourceGaps(c, in.fresh, from, now)
			},
		)
	}
	if s.Events != nil {
		jobs = append(jobs, func() {
			in.logs, in.logsErr = s.eventSet(time.Duration(hours) * time.Hour)
			if in.logsErr == nil {
				in.patterns, _ = s.loadPatterns()
			}
		})
	}
	runLimited(3, jobs...)
	if in.est != nil { // snoozed and in-maintenance causes do not count (triage.go)
		cp := *in.est
		cp.Causes = nil
		for _, c := range s.markCauses(in.est.Causes, now) {
			if c.Triage.Muted() {
				in.muted++
				if c.Kind != "host" {
					cp.StorageCauses--
				}
				continue
			}
			cp.Causes = append(cp.Causes, c)
		}
		in.est = &cp
	}
	b := buildBrief(in, hours, now)
	if !s.present(t).Storage() {
		b.Runway, b.NoRunway, b.RunwayNote = []BriefItem{}, true, ""
	}
	s.securityBrief(ctx, b, from)
	s.decayBrief(b) // slowly getting worse, when already worked out (decay.go)
	return b
}

// groupSpans reads PowerMax storage group write latency over the window (one
// range read, only samples over the floor) and finds when each was slow
// against its stored normal.
func (s *Server) groupSpans(ctx context.Context, from, to time.Time) (map[string][]span, error) {
	var ser []metrics.Series
	var norm map[string]float64
	var e1, e2 error
	parallel(
		func() {
			q := fmt.Sprintf("max by (array, id) (sanset_powermax_storage_group_write_response_time) >= %g", lim().SlowMs)
			ser, e1 = s.Metrics.QueryRange(ctx, q, from, to, briefStep)
		},
		func() { norm, e2 = s.groupNormals(ctx) },
	)
	if e1 != nil {
		return nil, e1
	}
	_ = e2 // no normals: the floor alone, as on Home
	out := map[string][]span{}
	for _, x := range ser {
		k := x.Labels["array"] + "/" + x.Labels["id"]
		n, known := norm[k]
		sp := spans(x.Points, briefStep.Seconds(), float64(to.Unix()), func(v float64) bool { return slowRule(v, n, known) })
		if len(sp) > 0 {
			out[k] = sp
		}
	}
	return out, nil
}

// sourceGaps reads each source's last success over the window and finds when
// it was older than the source's stale limit.
func (s *Server) sourceGaps(ctx context.Context, f *freshnessResp, from, to time.Time) (map[string][]span, map[string]string) {
	limits, labels := map[string]float64{}, map[string]string{}
	if f != nil {
		for _, a := range f.Sources {
			k := a.Type + "/" + a.Name
			limits[k], labels[k] = a.LimitSeconds, srcLabel(a.Label, a.Name)
		}
	}
	ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance) (sanset_source_last_success_timestamp)", from, to, 5*time.Minute)
	if err != nil {
		return nil, labels
	}
	out := map[string][]span{}
	for _, x := range ser {
		k := x.Labels["source"] + "/" + x.Labels["instance"]
		limit := cmp.Or(limits[k], 900)
		ages := make([][2]float64, 0, len(x.Points))
		for _, p := range x.Points {
			if p[1] > 0 {
				ages = append(ages, [2]float64{p[0], p[0] - p[1]})
			}
		}
		if sp := spans(ages, 300, float64(to.Unix()), func(age float64) bool { return age > limit }); len(sp) > 0 {
			out[k] = sp
		}
	}
	return out, labels
}

func unixPtr(sec float64) *time.Time {
	t := time.Unix(int64(sec), 0).UTC()
	return &t
}

func clock(t *time.Time) string {
	if t == nil {
		return "?"
	}
	return t.Local().Format("15:04")
}

// when says a stretch in a few words: "since 02:10 IST" or "02:10–03:40 IST"
// (the site's zone is named once: the brief is read next to tickets and mail
// that may be in UTC).
func (it BriefItem) when() string {
	zone := func(t *time.Time) string { return " " + t.Local().Format("MST") }
	switch {
	case it.Start == nil && it.Open:
		return "open now"
	case it.Open:
		return "since " + clock(it.Start) + zone(it.Start)
	case it.Start == nil:
		if it.End == nil {
			return "until ?"
		}
		return "until " + clock(it.End) + zone(it.End)
	case it.End == nil:
		return clock(it.Start) + zone(it.Start)
	}
	return clock(it.Start) + "–" + clock(it.End) + zone(it.End)
}

func buildBrief(in *briefIn, hours int, now time.Time) *Brief {
	b := &Brief{Hours: hours, From: in.from.UTC(), To: in.to.UTC(), At: now.UTC(),
		Broke: []BriefItem{}, Changes: []BriefItem{}, Runway: []BriefItem{}, Surges: []BriefItem{}, Checks: []BriefItem{}, Stale: []BriefItem{}, Todo: []BriefItem{}}
	b.Broke = briefBroke(in, &b.Notes)
	b.Changes, b.ChangesN = briefChanges(in, hours, &b.Notes)
	b.Runway = briefRunway(in, &b.Notes)
	if in.capa != nil {
		b.RunwayNote = strings.Join(capacityCaveats(in.capa), " ")
	}
	b.Surges = briefSurges(in)
	b.Checks, b.ChecksN = briefChecks(in, &b.Notes)
	b.Stale, b.StaleN = briefStaleN(in)
	b.Events, b.EventsN = briefEvents(in)
	b.Logs = briefLogs(in, &b.Notes)
	b.Expiring = []BriefItem{}
	for _, it := range in.expiring {
		b.Expiring = append(b.Expiring, BriefItem{Text: expiryText(it), Level: it.Level, Link: "/sources#expiries", Open: true})
	}
	// Forty switches and arrays ending in one month are not forty lines: the
	// first few, then one line with the rest (the headline counts them all).
	b.ExpiringN = len(b.Expiring)
	if len(b.Expiring) > briefMaxRows {
		more := len(b.Expiring) - briefMaxRows + 1
		b.Expiring = append(b.Expiring[:briefMaxRows-1], BriefItem{Text: fmt.Sprintf("and %d more on the Sources page", more), Level: "info", Link: "/sources#expiries", Open: true})
	}
	b.Muted = in.muted
	b.Todo = briefTodoList(b)
	open, fixed := 0, 0
	for _, it := range b.Broke {
		if it.Open {
			open++
		} else {
			fixed++
		}
	}
	// Broke is cut to a few lines; the headline counts every open root cause
	// (the estate sends the biggest only, and counts them all).
	open = max(open, openCauses(in.est))
	b.BrokeN = open
	var parts []string
	switch {
	case open == 0 && fixed == 0:
		parts = append(parts, "Quiet night: nothing broke.")
	case open == 0:
		parts = append(parts, briefN(fixed, "problem", "problems")+" overnight, all fixed now.")
	case fixed == 0:
		parts = append(parts, briefN(open, "root cause", "root causes")+" open now.") // root causes, not Home's rows (docs/counts.md)
	default:
		parts = append(parts, fmt.Sprintf("%s open now, %d fixed overnight.", briefN(open, "root cause", "root causes"), fixed))
	}
	parts = append(parts, runwayHeadline(b.Runway)...)
	if n := len(b.Surges); n > 0 {
		parts = append(parts, briefN(n, "pool", "pools")+" grew suddenly.")
	}
	if b.ChecksN > 0 {
		parts = append(parts, briefN(b.ChecksN, "new finding", "new findings")+".")
	}
	if n := countOpen(slices.DeleteFunc(slices.Clone(b.Stale), func(x BriefItem) bool { return x.Level != "crit" })); n > 0 {
		parts = append(parts, briefN(n, "source", "sources")+" stale now.")
	}
	if n := b.ExpiringN; n > 0 {
		parts = append(parts, briefN(n, "certificate or contract", "certificates or contracts")+" ending within 30 days.")
	}
	if b.Muted > 0 {
		parts = append(parts, briefN(b.Muted, "problem", "problems")+" in maintenance or snoozed.")
	}
	b.Headline = strings.Join(parts, " ")
	return b
}

func briefN(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return commas(float64(n)) + " " + many
}

// srcLabel names a source for people ("Unisphere unis02"). The topology
// build reports as a kuparashit source named after its export folder: it is
// "vCenter exports topology build", not a path (the UI's srcName).
func srcLabel(label, name string) string {
	if strings.Contains(name, "/") {
		name = "topology build"
	}
	return strings.TrimSpace(label + " " + name)
}

// openCauses counts the root causes open now that are not the host side,
// before the estate's cut.
func openCauses(e *Estate) int {
	if e == nil {
		return 0
	}
	n := 0
	for _, c := range e.Causes {
		if c.Kind != "host" {
			n++
		}
	}
	return max(n, e.StorageCauses)
}

// causeLink is the page a root cause opens, as on Home: the slow VMs it
// explains when it has any, else the page that shows it.
func causeLink(c Cause) string {
	if c.Count > 0 && c.Key != "" {
		return "/vms?slow=1&cause=" + url.QueryEscape(c.Key)
	}
	switch c.Kind {
	case "director":
		return "/neighbours"
	case "array", "writepend":
		return "/luns?slow=1&array=" + url.QueryEscape(c.Array)
	case "srdf":
		return "/replication"
	case "pool":
		return "/heatmap?platform=powerflex&array=" + url.QueryEscape(c.Array)
	case "aggr":
		// The object page: the volume when it is the only slow one, else the aggregate.
		if v := naLoneVolume(c); v != "" {
			svm, _, _ := strings.Cut(c.Members[0], "/")
			return objHref("netapp-volume", "cluster", c.Array, "svm", svm, "volume", v)
		}
		if c.Group != "" {
			return objHref("netapp-aggr", "cluster", c.Array, "aggr", c.Group)
		}
		return "/heatmap?platform=ontap&array=" + url.QueryEscape(c.Array)
	case "fabric":
		return "/congestion"
	case "group":
		return objHref("pmax-sg", "array", c.Array, "sg", c.Group)
	}
	return "/#problems"
}

// briefDetailMax cuts a change's detail (it can list hundreds of names).
const briefDetailMax = 90

func clipWords(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n])
	if i := strings.LastIndexAny(cut, " ,;"); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:") + "…"
}

func countOpen(xs []BriefItem) int {
	n := 0
	for _, x := range xs {
		if x.Open {
			n++
		}
	}
	return n
}

// briefBroke: root causes open now (with their start from the group
// history), then storage groups that were slow in the window and are fine now.
func briefBroke(in *briefIn, notes *[]string) []BriefItem {
	out := []BriefItem{}         // never null in JSON: the UI slices it
	covered := map[string]bool{} // array/sg under an open cause
	if in.est == nil {
		*notes = append(*notes, "Root causes now: "+errText(in.estErr))
	} else {
		for _, c := range in.est.Causes {
			if c.Kind == "host" {
				continue
			}
			it := BriefItem{Text: causeText(c), Level: "crit", Link: causeLink(c), Open: true, VMs: max(c.VMsOn, c.Count)}
			if c.Count > 0 {
				it.Text += ", " + briefN(c.Count, "VM", "VMs") + " slow"
			}
			it.Text += triageSuffix(c.Triage)
			var groups []string
			switch c.Kind {
			case "group":
				groups = []string{c.Array + "/" + c.Group}
			case "director", "array", "writepend", "srdf":
				for _, g := range c.Members {
					groups = append(groups, c.Array+"/"+g)
				}
			}
			for _, g := range groups {
				covered[g] = true
				for _, sp := range in.groups[g] {
					if sp.Open && (it.Start == nil || sp.Start < float64(it.Start.Unix())) {
						it.Start = unixPtr(sp.Start)
					}
				}
			}
			out = append(out, it)
		}
	}
	if in.groups == nil && in.grpErr != nil {
		*notes = append(*notes, "Storage group history: "+in.grpErr.Error())
	}
	// Fixed overnight: by array; three or more groups on one array are one line.
	byArr := map[string][]string{}
	for k, sps := range in.groups {
		if covered[k] {
			continue
		}
		for _, sp := range sps {
			if !sp.Open {
				arr, _, _ := strings.Cut(k, "/")
				byArr[arr] = append(byArr[arr], k)
				break
			}
		}
	}
	for _, arr := range slices.Sorted(mapKeys(byArr)) {
		ks := byArr[arr]
		slices.Sort(ks)
		emit := func(text string, keys []string) {
			it := BriefItem{Text: text, Level: "warn", Link: "/heatmap"}
			var first, last, worst float64
			for _, k := range keys {
				for _, sp := range in.groups[k] {
					if sp.Open {
						continue
					}
					if first == 0 || sp.Start < first {
						first = sp.Start
					}
					last, worst = max(last, sp.End), max(worst, sp.Worst)
				}
			}
			it.Start, it.End = unixPtr(first), unixPtr(last+briefStep.Seconds())
			it.Text += fmt.Sprintf(", worst %.1f ms", worst)
			out = append(out, it)
		}
		if len(ks) >= loneGroupsArray {
			emit(fmt.Sprintf("%d storage groups slow on PowerMax %s", len(ks), arr), ks)
			continue
		}
		for _, k := range ks {
			_, g, _ := strings.Cut(k, "/")
			emit("storage group "+g+" on "+arrayName(arr)+" slow", []string{k})
		}
	}
	// Open first (most VMs first, as Home), then fixed ones by start.
	slices.SortStableFunc(out, func(a, b BriefItem) int {
		if a.Open != b.Open {
			if a.Open {
				return -1
			}
			return 1
		}
		if a.Open {
			return cmp.Compare(b.VMs, a.VMs)
		}
		return cmp.Compare(timeOr(a.Start), timeOr(b.Start))
	})
	return out[:min(len(out), briefMaxRows*2)]
}

func timeOr(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.Unix()
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func briefChanges(in *briefIn, hours int, notes *[]string) ([]BriefItem, int) {
	out := []BriefItem{}
	if in.changes == nil {
		*notes = append(*notes, "Changes: "+errText(in.chgErr))
		return out, 0
	}
	for _, c := range in.changes.Rows {
		it := BriefItem{Text: strings.TrimSpace(c.Kind + " " + c.Action + ": " + c.Object), Level: "info", Link: fmt.Sprintf("/history?since=%dh", hours)}
		// The detail often repeats the object and lists every name: keep its start.
		if d := strings.TrimPrefix(c.Detail, c.Object+": "); d != "" && d != c.Object {
			it.Text += " (" + clipWords(d, briefDetailMax) + ")"
		}
		if at, err := time.Parse(time.RFC3339, c.At); err == nil {
			it.Start = &at
			it.End = &at
		}
		out = append(out, it)
	}
	return out, in.changes.Total
}

// briefEvents: ONTAP EMS events raised in the window or still active,
// active and severe first. Notices that are not about a LUN, volume or port
// are left out (they are on the What changed page).
func briefEvents(in *briefIn) ([]BriefItem, int) {
	out := []BriefItem{}
	for _, e := range in.ems {
		if e.At.Before(in.from) && !e.Active {
			continue
		}
		severe := ontap.SevAtLeast(e.Severity, "error")
		if !severe && e.Category != "lun" && e.Category != "space" && e.Category != "port" && e.Category != "ransomware" {
			continue
		}
		it := BriefItem{Text: e.Text(), Level: "info", Open: e.Active, Link: "/history?kind=ems"}
		switch {
		case e.Active && emsStrong(e, in.to):
			it.Level = "crit"
		case severe:
			it.Level = "warn"
		}
		if len(e.NAAs) > 0 {
			it.Link = "/luns/" + e.NAAs[0]
		}
		at := e.At
		it.Start = &at
		if !e.Cleared.IsZero() {
			c := e.Cleared
			it.End = &c
		}
		out = append(out, it)
	}
	rank := map[string]int{"crit": 0, "warn": 1, "info": 2}
	slices.SortStableFunc(out, func(a, b BriefItem) int { return cmp.Compare(rank[a.Level], rank[b.Level]) })
	return out[:min(len(out), briefMaxRows)], len(out)
}

// runwayHeadline: "2 pools full now." apart from "1 pool full within 30
// days.", so a pool that is full today is not dated "within 30 days" (and a
// fresh install, with no trend, does not claim a forecast it has not made).
func runwayHeadline(rows []BriefItem) []string {
	var full, soon int
	for _, it := range rows {
		if it.full || strings.Contains(it.Text, " is full (") {
			full++
		} else {
			soon++
		}
	}
	var out []string
	if full > 0 {
		out = append(out, briefN(full, "pool", "pools")+" full now.")
	}
	if soon > 0 {
		out = append(out, briefN(soon, "pool", "pools")+fmt.Sprintf(" full within %.0f days.", runwayCrit))
	}
	return out
}

func briefRunway(in *briefIn, notes *[]string) []BriefItem {
	out := []BriefItem{}
	if in.capa == nil {
		*notes = append(*notes, "Capacity: "+errText(in.capErr))
		return out
	}
	// Full now first (95% or more, as Home's "pools full"): a full pool does not
	// grow, so it has no days left and the list said "No pool fills within 30 days".
	for _, p := range in.capa.Pools {
		if p.Total > 0 && p.Used/p.Total >= poolFullCrit {
			out = append(out, BriefItem{Text: fmt.Sprintf("%s %s pool %s is full (%.0f%% used)%s", cmp.Or(platformLabel[p.Platform], p.Platform), p.Array, p.Name, 100*p.Used/p.Total, oldTail(p)),
				Level: "crit", Link: "/capacity?pool=" + url.QueryEscape(p.Platform+"/"+p.Array+"/"+p.Name), Open: true, full: true})
		}
	}
	for _, p := range in.capa.Pools { // sorted by days left
		if p.DaysLeft == nil || *p.DaysLeft >= runwayCrit || p.Total > 0 && p.Used/p.Total >= poolFullCrit {
			continue
		}
		out = append(out, BriefItem{Text: fmt.Sprintf("%s %s pool %s full in %.0f days (%.0f%% used)%s", cmp.Or(platformLabel[p.Platform], p.Platform), p.Array, p.Name, *p.DaysLeft, 100*p.Used/max(p.Total, 1), oldTail(p)),
			Level: level(1, "crit"), Link: "/capacity", Open: true})
	}
	return out[:min(len(out), briefMaxRows)]
}

// briefSurges: pools growing far faster than usual now (the last 3 hours).
func briefSurges(in *briefIn) []BriefItem {
	out := []BriefItem{}
	if in.surges == nil {
		return out
	}
	for _, x := range in.surges.Surges {
		out = append(out, BriefItem{Text: fmt.Sprintf("%s %s pool %s: %s", platformLabel[x.Platform], x.Array, x.Pool, x.Text),
			Level: "warn", Link: "/capacity", Open: true})
	}
	return out[:min(len(out), briefMaxRows)]
}

// briefChecks: findings first seen in the window, one line per check, worst first.
func briefChecks(in *briefIn, notes *[]string) ([]BriefItem, int) {
	out := []BriefItem{}
	if in.chkErr != nil {
		*notes = append(*notes, "Checks: "+in.chkErr.Error())
		return out, 0
	}
	byID := map[string]topology.CheckResult{}
	for _, c := range in.checks {
		byID[c.ID] = c
	}
	type agg struct {
		n     int
		first time.Time
		obj   string
	}
	per := map[string]*agg{}
	total := 0
	for _, f := range in.findings {
		at, err := time.Parse(time.RFC3339, f.FirstSeen)
		if err != nil || at.Before(in.from) || at.After(in.to.Add(time.Second)) || in.ignored != nil && in.ignored(f) {
			continue
		}
		total++
		a := per[f.Check]
		if a == nil {
			a = &agg{first: at, obj: f.Object}
			per[f.Check] = a
		}
		a.n++
		if at.Before(a.first) {
			a.first = at
		}
	}
	rank := map[string]int{"crit": 0, "warn": 1, "info": 2}
	for id, a := range per {
		c := byID[id]
		text := cmp.Or(c.Title, id)
		if a.n == 1 {
			text += ": " + a.obj
		} else {
			text += fmt.Sprintf(": %d new", a.n)
		}
		first := a.first
		out = append(out, BriefItem{Text: text, Level: cmp.Or(c.Severity, "warn"), Link: "/checks?open=" + url.QueryEscape(id), Start: &first, Open: true, VMs: a.n})
	}
	slices.SortFunc(out, func(x, y BriefItem) int {
		return cmp.Or(cmp.Compare(rank[x.Level], rank[y.Level]), cmp.Compare(y.VMs, x.VMs), cmp.Compare(x.Text, y.Text))
	})
	for i := range out {
		out[i].VMs = 0
	}
	return out[:min(len(out), briefMaxRows)], total
}

// briefStale: sources stale now, and those stale for a while in the window.
func briefStale(in *briefIn) []BriefItem {
	out, _ := briefStaleN(in)
	return out
}

// briefStaleN is briefStale and how many lines there are before the cut.
// Sources with no pull recorded yet come after the stale ones, and three or
// more fold into one line (a fresh install, or no vmagent scraping the
// collector: 45 lines of "has not reported yet", 6 shown, no count).
func briefStaleN(in *briefIn) ([]BriefItem, int) {
	out := []BriefItem{}
	var notYet []BriefItem
	seen := map[string]bool{}
	if in.fresh != nil {
		for _, a := range in.fresh.Sources {
			k := a.Type + "/" + a.Name
			if !a.Stale && a.LastSuccess == nil { // no pull recorded yet: not "answered"
				seen[k] = true
				notYet = append(notYet, BriefItem{Text: srcLabel(a.Label, a.Name) + " has not reported yet", Level: "warn", Link: "/sources", Open: true})
				continue
			}
			if !a.Stale {
				continue
			}
			seen[k] = true
			it := BriefItem{Text: srcLabel(a.Label, a.Name) + " stale", Level: "crit", Link: "/sources", Open: true}
			if a.LastSuccess == nil {
				it.Text = srcLabel(a.Label, a.Name) + " has never answered"
			}
			if a.LastSuccess != nil {
				it.Start = unixPtr(float64(*a.LastSuccess))
			}
			out = append(out, it)
		}
	}
	if len(notYet) >= 3 {
		notYet = []BriefItem{{Text: briefN(len(notYet), "source has", "sources have") + " not reported yet", Level: "warn", Link: "/sources?status=unknown", Open: true}}
	}
	out = append(out, notYet...)
	for _, k := range slices.Sorted(mapKeys(in.srcGaps)) {
		if seen[k] {
			continue
		}
		// One line per source: a flaky one with twelve short gaps is not twelve lines.
		var n int
		var first, last float64
		for _, sp := range in.srcGaps[k] {
			if sp.Open {
				continue // freshness says it is fine now (lag counted there)
			}
			if n == 0 || sp.Start < first {
				first = sp.Start
			}
			last = max(last, sp.End)
			n++
		}
		if n == 0 {
			continue
		}
		label := cmp.Or(in.srcLabel[k], strings.ReplaceAll(k, "/", " "))
		text := label + " was stale"
		if n > 1 {
			text += fmt.Sprintf(" %d times", n)
		}
		// the gap began when the last success was; it ended at the first good sample
		out = append(out, BriefItem{Text: text, Level: "warn", Link: "/sources", Start: unixPtr(first), End: unixPtr(last + 300)})
	}
	return out[:min(len(out), briefMaxRows)], len(out)
}

// briefTodoList: the top 3 things to do today, most urgent first.
func briefTodoList(b *Brief) []BriefItem {
	out := []BriefItem{} // never null in JSON: the UI slices it
	add := func(it BriefItem) {
		if len(out) < briefTodo {
			out = append(out, it)
		}
	}
	for _, it := range b.Broke {
		if it.Open {
			add(BriefItem{Text: "Fix " + it.Text + ".", Level: "crit", Link: it.Link})
		}
	}
	for _, it := range b.Stale {
		if it.Open && it.Level == "crit" { // not "has not reported yet": that is a new source starting
			add(BriefItem{Text: "Get " + strings.TrimSuffix(it.Text, " stale") + " answering again (no numbers " + it.when() + ").", Level: "crit", Link: it.Link})
		}
	}
	for _, it := range b.Runway {
		add(BriefItem{Text: "Add space or move load: " + it.Text + ".", Level: "crit", Link: it.Link})
	}
	for _, it := range b.Events {
		if it.Level == "crit" {
			add(BriefItem{Text: "Check ONTAP: " + it.Text + ".", Level: "crit", Link: it.Link})
		}
	}
	for _, it := range b.Surges {
		add(BriefItem{Text: "Ask who is writing: " + it.Text + ".", Level: "warn", Link: it.Link})
	}
	for _, it := range b.Expiring {
		if it.Level == "crit" {
			add(BriefItem{Text: "Renew: " + it.Text + ".", Level: "crit", Link: it.Link})
		}
	}
	for _, it := range b.Checks {
		if it.Level == "crit" {
			add(BriefItem{Text: "Look at " + it.Text + ".", Level: "warn", Link: it.Link})
		}
	}
	for _, it := range b.Broke {
		if !it.Open {
			add(BriefItem{Text: "Find out why " + it.Text + " (" + it.when() + ").", Level: "warn", Link: it.Link})
		}
	}
	for _, it := range b.Checks {
		if it.Level != "crit" {
			add(BriefItem{Text: "Look at " + it.Text + ".", Level: "warn", Link: it.Link})
		}
	}
	if len(out) == 0 {
		out = append(out, BriefItem{Text: "Nothing urgent. Check the daily report.", Level: "ok", Link: "/report"})
	}
	return out
}

// Markdown is the brief for the AI brain: answer first, few words.
func (b *Brief) Markdown() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Since yesterday (last %d h, %s–%s)\n\n%s\n", b.Hours, b.From.Local().Format("Jan 2 15:04"), b.To.Local().Format("15:04 MST"), b.Headline)
	sec := func(title string, items []BriefItem, empty string, withTime bool) {
		fmt.Fprintf(&sb, "\n## %s\n", title)
		if len(items) == 0 {
			sb.WriteString(empty + "\n")
			return
		}
		for _, it := range items {
			line := "- " + mdLine(it.Text)
			if withTime {
				line += " — " + it.when()
				if it.Open && it.Start != nil {
					line += ", still open"
				} else if !it.Open {
					line += ", fixed"
				}
			}
			sb.WriteString(line + "\n")
		}
	}
	sec("To do today", b.Todo, "Nothing urgent.", false)
	sec("What broke", b.Broke, "Nothing broke.", true)
	sec("Stale sources", b.Stale, "Every source answered.", true)
	if !b.NoRunway {
		sec(fmt.Sprintf("Full within %.0f days", runwayCrit), b.Runway, "No pool fills within 30 days.", false)
		if b.RunwayNote != "" {
			sb.WriteString(b.RunwayNote + "\n")
		}
	}
	if len(b.Surges) > 0 {
		sec("Sudden growth (3 h)", b.Surges, "", false)
	}
	sec(fmt.Sprintf("New check findings (%d)", b.ChecksN), b.Checks, "No new findings.", false)
	sec("Ending within 30 days", b.Expiring, "Nothing ends within 30 days.", false)
	if b.Muted > 0 {
		fmt.Fprintf(&sb, "\n%s in maintenance or snoozed (not counted).\n", briefN(b.Muted, "problem", "problems"))
	}
	chg := make([]BriefItem, len(b.Changes))
	for i, c := range b.Changes {
		chg[i] = c
		chg[i].Text = clock(c.Start) + " " + c.Text
	}
	sec(fmt.Sprintf("What changed (%d)", b.ChangesN), chg, "No changes.", false)
	if b.EventsN > 0 {
		ev := make([]BriefItem, len(b.Events))
		for i, e := range b.Events {
			ev[i] = e
			ev[i].Text = clock(e.Start) + " " + e.Text
		}
		sec(fmt.Sprintf("ONTAP events (%d)", b.EventsN), ev, "", false)
	}
	if len(b.Logs) > 0 {
		sec("From the logs", b.Logs, "", false)
	}
	if len(b.Notes) > 0 {
		sb.WriteString("\nNot read: " + mdLine(strings.Join(b.Notes, "; ")) + "\n")
	}
	return sb.String()
}

// mdLine makes an object name safe in one Markdown line: a name with a
// line break (or a pipe, which a table cell would split on) must not break
// the list item or read as a new one.
func mdLine(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\u2028", " ", "\u2029", " ", "|", "\\|").Replace(s)
	return s
}

// triageSuffix says who is on an item: " (acknowledged by ana, assigned to storage team)".
func triageSuffix(st *TriageState) string {
	if st == nil {
		return ""
	}
	var parts []string
	if st.Ack {
		parts = append(parts, "acknowledged by "+st.AckBy)
	}
	if st.Assignee != "" {
		parts = append(parts, "assigned to "+st.Assignee)
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}
