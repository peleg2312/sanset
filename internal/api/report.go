package api

// Daily health and capacity report (docs/report.md): one printable page for a
// day, built from the same loaders and caches the pages use (no HTTP round
// trip, no extra source call). GET /api/report?date=YYYY-MM-DD (today by
// default) answers JSON; format=md answers Markdown for the AI brain or for a
// mail job someone else runs. SANset itself sends nothing anywhere.
//
// Today covers the last 24 hours. A past day covers that calendar day where
// the history allows it (slow storage over the day from VictoriaMetrics, check
// findings first seen that day, changes recorded that day); sections that only
// exist as "now" (fabric, replication, capacity, idle storage, source
// freshness) say "only today".

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/topology"
)

const (
	reportTTL      = 10 * time.Minute
	reportTop      = 5
	reportBackDays = 90 // how far back a past day may be asked for
	runwayCrit     = 30.0
	runwayWarn     = 90.0
)

// ReportCount is one number in a section, with how bad it is.
type ReportCount struct {
	Label string
	N     float64
	Unit  string `json:",omitempty"` // "" = a count; "TB", "GB"
	Text  string `json:",omitempty"` // shown instead of N: "500+", "unknown"
	Level string // crit | warn | ok | info | unknown (the source is down)
	// Prev: the previous period's number (weekly and monthly report), PrevText shown instead.
	Prev     *float64 `json:",omitempty"`
	PrevText string   `json:",omitempty"`
	head     bool     // also shown in the headline
}

// ReportTable is the top rows of one list, with the page that has them all.
type ReportTable struct {
	Title string
	Cols  []string
	Rows  [][]string
	Links []string `json:",omitempty"` // per row, "" = none
	// ObjectLinks: per row, the page of the row's object (the Object cell of
	// Setup checks), next to Links (the check). "" = none.
	ObjectLinks []string `json:",omitempty"`
	Total       int      // rows in the full list
	Link        string   // the page with the full list
}

// ReportSection is one short part of the report.
type ReportSection struct {
	ID, Title string
	Link      string
	Summary   string // one line for people
	Counts    []ReportCount
	Tables    []ReportTable
	Note      string // what is missing or approximate
	OnlyToday bool   // no history for a past day
}

// Report is the whole report for one day.
type Report struct {
	Date       string // YYYY-MM-DD, local time
	Today      bool
	From, To   time.Time // the window the report covers
	At         time.Time // when it was built
	BuiltAt    string    // topology snapshot build time
	Fresh      int       // sources with fresh numbers
	Stale      []string  // sources whose numbers are old ("Unisphere unis04")
	Unreported []string  `json:",omitempty"` // sources with no pull recorded yet (never "fresh")
	FreshNote  string    `json:",omitempty"`
	Problems   int       // headline lines that are crit or warn (kinds of problem, not objects)
	Headline   []ReportCount
	Sections   []ReportSection
	SlowMs     float64
	SlowRatio  float64
	RunwayWarn float64
}

// reportDay is the window a report covers.
type reportDay struct {
	Date     string
	From, To time.Time
	Today    bool
	Zone     string // the browser's time zone for a past day ("" = the server's)
	Site     string // the picked site ("" = the whole estate)
}

// parseReportDay reads ?date=; empty or today is the last 24 hours. date is a
// calendar day in now's location; a past day is that day's midnight to the
// next midnight there (23 or 25 hours on a DST change).
func parseReportDay(v string, now time.Time) (reportDay, error) {
	today := now.Format(time.DateOnly)
	if v == "" || v == today {
		return reportDay{Date: today, From: now.Add(-24 * time.Hour), To: now, Today: true}, nil
	}
	d, err := time.ParseInLocation(time.DateOnly, v, now.Location())
	if err != nil {
		return reportDay{}, errors.New("date: want YYYY-MM-DD")
	}
	if d.After(now) {
		return reportDay{}, errors.New("date: in the future")
	}
	if now.Sub(d) > reportBackDays*24*time.Hour {
		return reportDay{}, fmt.Errorf("date: only the last %d days", reportBackDays)
	}
	day := reportDay{Date: v, From: d, To: d.AddDate(0, 0, 1)}
	if now.Location() != time.Local {
		day.Zone = now.Location().String()
	}
	return day, nil
}

// report answers /api/report?date=&format=md.
func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	// period=week|month: the weekly or monthly report (report_period.go).
	if win, ok, err := parsePeriod(r.URL.Query().Get("period"), time.Now()); err != nil || ok {
		s.periodReport(w, r, win, err)
		return
	}
	day, err := parseReportDay(r.URL.Query().Get("date"), time.Now().In(reportZone(r.URL.Query().Get("tz"))))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if site, serr := s.reportSite(w, r); serr != nil {
		writeErr(w, http.StatusBadRequest, serr)
		return
	} else {
		day.Site = site
	}
	rep, err := s.loadReportCached(day)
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
		w.Write([]byte(rep.Markdown()))
		return
	}
	writeJSON(w, rep)
}

// loadReportCached keeps each day's report 10 minutes per snapshot and per
// set of stale sources: a source that stops or comes back rebuilds it at once.
func (s *Server) loadReportCached(day reportDay) (*Report, error) {
	t, err := s.Snaps.Get()
	if err != nil {
		return nil, err
	}
	sha, _ := s.Snaps.Info()
	state := ""
	if day.Today && s.Metrics != nil {
		if e, err := s.estateFor(t, false); err == nil {
			state = estateState(e)
		}
	}
	return s.reportCache.getTTL(day.Date+"|"+day.Zone+"|"+day.Site+"|"+sha+"|"+s.freshSig()+"|"+state, reportTTL, func() (*Report, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return s.loadReport(ctx, t, sha, day), nil
	})
}

// estateState is the coarse state of today's estate in the report's cache key: calm or busy storage, and how
// which array platforms have no latency yet. A report built in the first quiet minutes after a start (arrays not
// in yet) said "0 storage groups slow" for 10 minutes while Home showed 15 arrays slow. Only the turn from calm
// to busy (or arrays coming in) rebuilds it, not every change in the number of causes.
func estateState(e *Estate) string {
	if e == nil {
		return ""
	}
	busy := "calm"
	if e.StorageCauses > 0 || len(e.Causes) > 0 {
		busy = "busy"
	}
	return busy + "/" + strings.Join(e.ArraysNotIn, ",")
}

// reportIn is everything the section builders read. A nil part with its
// error set means that loader failed; the section says so and the rest stands.
type reportIn struct {
	day reportDay
	pr  *Present // the site's source kinds (nil: all, for tests that build reportIn by hand)

	fresh    *freshnessResp
	freshErr error

	est    *Estate
	estErr error
	peaks  *slowPeaks
	peakEr error

	cong     *congestionResp
	congErr  error
	optics   *opticsResp
	optErr   error
	sh       *switchHealthResp
	shErr    error
	fab      *FabricHealth
	fabErr   error
	checks   []topology.CheckResult
	findings []topology.Finding
	ignores  []config.CheckIgnore
	counts   func(topology.Finding) bool // not ignored, snoozed or in maintenance (nil: ignores only)
	chkErr   error
	prot     *protResp
	protErr  error
	repl     *replSet
	replErr  error
	capa     *capacityResp
	capErr   error
	idle     *idleSet
	idleErr  error
	changes  *topology.ChangePage
	chgErr   error
}

var errNoMetrics = errors.New("metrics store not configured")

// loadReport calls the loaders directly, a few at a time (each runs its own
// parallel VictoriaMetrics reads), through the caches the pages fill.
func (s *Server) loadReport(ctx context.Context, t *topology.Snapshot, sha string, day reportDay) *Report {
	pr := s.present(t)
	in := &reportIn{day: day, ignores: s.checkIgnores(), pr: &pr}
	tx, _ := s.triageNow()
	in.counts = func(f topology.Finding) bool { return s.countsFinding(in.ignores, tx, f, time.Now()) }
	bg := func(d time.Duration) (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, d) }
	var jobs []func()
	jobs = append(jobs,
		func() {
			c, cancel := bg(20 * time.Second)
			defer cancel()
			in.checks, in.chkErr = t.CheckResults(c)
			if in.chkErr == nil {
				in.findings, in.chkErr = t.Findings(c, "")
			}
		},
		func() {
			c, cancel := bg(20 * time.Second)
			defer cancel()
			q := topology.ChangeQuery{From: day.From.UTC().Format(time.RFC3339), To: day.To.UTC().Format(time.RFC3339)}
			if day.Site == "" {
				in.changes, in.chgErr = t.Changes(c, q, topology.Page{Limit: reportTop})
				return
			}
			// A site counts its own changes: read the window (a page is 1000 at most), cut, count again.
			for off := 0; off < reportSiteChanges; off += 1000 {
				pg, err := t.Changes(c, q, topology.Page{Limit: 1000, Offset: off})
				if err != nil {
					in.changes, in.chgErr = nil, err
					return
				}
				if in.changes == nil {
					in.changes = pg
				} else {
					in.changes.Rows = append(in.changes.Rows, pg.Rows...)
				}
				if off+1000 >= pg.Total {
					break
				}
			}
		},
	)
	if s.Metrics == nil {
		in.estErr, in.peakEr, in.congErr, in.optErr, in.shErr, in.replErr, in.capErr, in.idleErr, in.freshErr =
			errNoMetrics, errNoMetrics, errNoMetrics, errNoMetrics, errNoMetrics, errNoMetrics, errNoMetrics, errNoMetrics, errNoMetrics
	} else {
		jobs = append(jobs, func() {
			c, cancel := bg(45 * time.Second)
			defer cancel()
			in.peaks, in.peakEr = s.loadSlowPeaks(c, t, day.To)
		})
	}
	if s.Metrics != nil && day.Today {
		jobs = append(jobs,
			func() { in.fresh, in.freshErr = s.loadFreshness() },
			func() {
				in.est, in.estErr = s.estateFor(t, false)
			},
			func() {
				in.cong, in.congErr = s.congCache.get(sha, func() (*congestionResp, error) {
					c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					return s.loadCongestion(c, t)
				})
			},
			func() {
				in.optics, in.optErr = s.opticsCache.get(sha, func() (*opticsResp, error) {
					c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					return s.loadOptics(c, t)
				})
			},
			func() {
				in.sh, in.shErr = s.shCache.get(sha, func() (*switchHealthResp, error) {
					c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					return s.loadSwitchHealth(c, t)
				})
			},
			func() {
				in.repl, in.replErr = s.replCache.get("", func() (*replSet, error) {
					c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					return s.loadReplication(c)
				})
			},
			func() {
				in.prot, in.protErr = s.protectionFor(t)
			},
			func() {
				in.capa, in.capErr = s.capCache.get("90d", func() (*capacityResp, error) {
					c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					resp := s.loadCapacity(c, "90d", 90, time.Now())
					if len(resp.Errors) == len(capacitySources) {
						return nil, errors.New(strings.Join(resp.Errors, "; "))
					}
					return resp, nil
				})
			},
			func() {
				in.idle, in.idleErr = s.idleCache.getTTL(sha, idleTTL, func() (*idleSet, error) {
					c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
					defer cancel()
					return s.loadIdle(c, t)
				})
			},
		)
	}
	if day.Today {
		// The fabric page answers without metrics too (logins, zoning, link state from the topology).
		jobs = append(jobs, func() {
			in.fab, in.fabErr = s.fabCache.get(sha, func() (*FabricHealth, error) {
				c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				return s.loadFabric(c, t)
			})
		})
	}
	runLimited(3, jobs...)
	if day.Site != "" {
		var f *freshnessResp
		if in.fresh != nil {
			f = in.fresh.atSite(day.Site, nameSitesCtx(ctx, t))
		}
		reportAtSite(ctx, t, in, day.Site, f)
	}
	rep := buildReport(in, time.Now())
	if sum, err := t.Summary(ctx); err == nil {
		rep.BuiltAt = sum.BuiltAt
	}
	return rep
}

// runLimited runs fns, at most n at a time.
func runLimited(n int, fns ...func()) {
	sem := make(chan struct{}, n)
	done := make(chan struct{}, len(fns))
	for _, f := range fns {
		sem <- struct{}{}
		go func() {
			defer logx.Recover("report:342")
			defer func() { <-sem; done <- struct{}{} }()
			f()
		}()
	}
	for range fns {
		<-done
	}
}

// slowPeak is one storage group or VM by its worst 15 minutes in the window.
type slowPeak struct {
	Key          string // array/sg, or the VM key (vc/name)
	Peak, Normal float64
	HasNormal    bool
}

type slowPeaks struct {
	Groups, VMs []slowPeak                    // slow at some point in the window, worst first
	VMInfo      map[string]topology.VMStorage // the top VMs, by VM key (vc/name)
	Capped      bool
	Errors      []string
}

// loadSlowPeaks reads the worst 15 minutes of every storage group and VM in
// the 24 hours before end, and their 4-week normal, as of end.
func (s *Server) loadSlowPeaks(ctx context.Context, t *topology.Snapshot, end time.Time) (*slowPeaks, error) {
	gkey := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	var gPk, gNorm, vPk map[string]float64
	var e [3]error
	// The last 24 hours read the collector's stored normals (one cheap read,
	// the ones Home uses); an older day computes them as of its end.
	recent := time.Since(end) < time.Hour
	parallel(
		func() {
			gPk, e[0] = s.instantAt(ctx, "max by (array, id) (max_over_time(avg_over_time(sanset_powermax_storage_group_write_response_time[15m])[24h:15m]))", end, gkey)
		},
		func() {
			if recent {
				gNorm, e[1] = s.groupNormals(ctx)
				return
			}
			gNorm, e[1] = s.instantAt(ctx, norm28("max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time[28d]))"), end, gkey)
		},
		func() {
			vPk, e[2] = s.instantAt(ctx, "max by (vc, vm) (max_over_time(avg_over_time(sanset_vm_write_latency_ms[15m])[24h:15m]))", end, vmKeyOf)
		},
	)
	if e[0] != nil && e[2] != nil {
		return nil, e[0]
	}
	out := &slowPeaks{VMInfo: map[string]topology.VMStorage{}}
	for i, err := range e {
		if err != nil {
			out.Errors = append(out.Errors, []string{"storage group peaks", "storage group normal", "VM peaks"}[i]+": "+err.Error())
		}
	}
	out.Groups = pickSlow(gPk, gNorm, lim().SlowMs, lim().SlowRatio)
	vi := s.vmNameIndex(t)
	vPk = vi.canon(vPk) // keys vc/name
	// VMs over the floor, worst first; their normal for the first 500 (as the estate does).
	var cand []string
	for vm, v := range vPk {
		if v >= lim().SlowMs {
			cand = append(cand, vm)
		}
	}
	sort.Slice(cand, func(i, j int) bool {
		return vPk[cand[i]] > vPk[cand[j]] || vPk[cand[i]] == vPk[cand[j]] && cand[i] < cand[j]
	})
	vNorm := map[string]float64{}
	need := cand // VMs whose normal is read live
	if recent && len(cand) > 0 {
		if st, err := s.stored(); err == nil && len(st.vmW) > 0 {
			all := st.vmW // the cached stored set: no second baseline query
			for _, vm := range cand {
				if v, ok := all[vm]; ok {
					vNorm[vm] = v
				}
			}
			need = nil // VMs without a stored normal are new: the limit alone, as on Home
		}
	}
	// Live normals are dear: only for the 500 worst (the count then reads "500+").
	if len(need) > 500 {
		need, cand, out.Capped = need[:500], cand[:500], true
	}
	if len(need) > 0 {
		live, err := s.instantAt(ctx, norm28("max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_latency_ms"+vi.sel(need)+"[28d]))"), end, vmKeyOf)
		if err != nil {
			out.Errors = append(out.Errors, "VM normal: "+err.Error())
		}
		for k, v := range vi.pick(live, need) {
			vNorm[k] = v
		}
	}
	sub := map[string]float64{}
	for _, vm := range cand {
		sub[vm] = vPk[vm]
	}
	out.VMs = pickSlow(sub, vNorm, lim().SlowMs, lim().SlowRatio)
	var top []string
	want := map[string]bool{}
	for _, v := range out.VMs[:min(reportTop, len(out.VMs))] {
		_, n := splitVMKey(v.Key)
		top = append(top, n)
		want[v.Key] = true
	}
	if len(top) > 0 {
		if vms, err := t.VMsStorage(ctx, uniq(top)); err == nil {
			for _, v := range vms {
				if k := vmKey(v.VC, v.Name); want[k] {
					out.VMInfo[k] = v
				}
			}
		}
	}
	return out, nil
}

// instantAt is instant evaluated at a given time.
func (s *Server) instantAt(ctx context.Context, q string, at time.Time, key func(map[string]string) string) (map[string]float64, error) {
	ser, err := s.Metrics.QueryRange(ctx, q, at, at, time.Minute)
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, x := range ser {
		if n := len(x.Points); n > 0 && x.Points[n-1][1] == x.Points[n-1][1] {
			out[key(x.Labels)] = x.Points[n-1][1]
		}
	}
	return out, nil
}

// pickSlow keeps what peaked at or over slowMs and at least ratio times its
// normal (no normal: the floor alone), worst first. Pure, for tests.
func pickSlow(peak, normal map[string]float64, slowMs, ratio float64) []slowPeak {
	out := []slowPeak{}
	for k, p := range peak {
		if p < slowMs {
			continue
		}
		n, ok := normal[k]
		if ok && p < ratio*n {
			continue
		}
		out = append(out, slowPeak{Key: k, Peak: p, Normal: n, HasNormal: ok})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Peak > out[j].Peak || out[i].Peak == out[j].Peak && out[i].Key < out[j].Key
	})
	return out
}

// withSlowNow adds the storage groups slow now that the day's peaks miss,
// at their latency now, worst first.
func withSlowNow(peaks []slowPeak, now []GroupHealth) []slowPeak {
	have := make(map[string]bool, len(peaks))
	for _, p := range peaks {
		have[p.Key] = true
	}
	added := false
	for _, g := range now {
		k := g.Array + "/" + g.Name
		if have[k] || g.Now == nil {
			continue
		}
		have[k] = true
		p := slowPeak{Key: k, Peak: *g.Now}
		if g.Normal != nil {
			p.Normal, p.HasNormal = *g.Normal, true
		}
		peaks = append(peaks, p)
		added = true
	}
	if added {
		sort.Slice(peaks, func(i, j int) bool {
			return peaks[i].Peak > peaks[j].Peak || peaks[i].Peak == peaks[j].Peak && peaks[i].Key < peaks[j].Key
		})
	}
	return peaks
}

// buildReport puts the sections together. Pure apart from now.
func buildReport(in *reportIn, now time.Time) *Report {
	rep := &Report{Date: in.day.Date, Today: in.day.Today, From: in.day.From.UTC(), To: in.day.To.UTC(), At: now.UTC(),
		SlowMs: lim().SlowMs, SlowRatio: lim().SlowRatio, RunwayWarn: runwayWarn, Stale: []string{}}
	switch {
	case !in.day.Today:
		rep.FreshNote = "Source freshness: only today."
	case in.fresh == nil:
		rep.FreshNote = "Source freshness unknown: " + errText(in.freshErr)
	default:
		for _, src := range in.fresh.Sources {
			switch {
			case src.Stale:
				rep.Stale = append(rep.Stale, srcLabel(src.Label, src.Name))
			case src.LastSuccess == nil: // no pull recorded: not fresh, not known stale
				rep.Unreported = append(rep.Unreported, srcLabel(src.Label, src.Name))
			default:
				rep.Fresh++
			}
		}
		if in.fresh.Error != "" {
			rep.FreshNote = "Source ages unknown: " + in.fresh.Error
		}
	}
	rep.Sections = []ReportSection{
		slowSection(in),
		fabricSection(in),
		checksSection(in),
		replicationSection(in),
		protectionSection(in),
		capacitySection(in),
		reclaimSection(in),
		changesSection(in),
	}
	if in.pr != nil {
		rep.Sections = trimReport(rep.Sections, *in.pr)
	}
	rep.Headline = []ReportCount{}
	for _, sec := range rep.Sections {
		for _, c := range sec.Counts {
			if c.head {
				rep.Headline = append(rep.Headline, c)
				if c.Level == "unknown" || c.N > 0 && (c.Level == "crit" || c.Level == "warn") {
					rep.Problems++
				}
			}
		}
	}
	return rep
}

func errText(err error) string {
	if err == nil {
		return "no answer"
	}
	return err.Error()
}

func level(n float64, bad string) string {
	if n > 0 {
		return bad
	}
	return "ok"
}

func ms(v float64) string { return fmt.Sprintf("%.1f ms", v) }

func msp(v *float64) string {
	if v == nil {
		return "–"
	}
	return ms(*v)
}

func sizeText(b float64) string {
	switch {
	case b >= 1<<50:
		return fmt.Sprintf("%.1f PB", b/(1<<50))
	case b >= 1<<40:
		return fmt.Sprintf("%.1f TB", b/(1<<40))
	case b >= 1<<30:
		return fmt.Sprintf("%.0f GB", b/(1<<30))
	}
	return fmt.Sprintf("%.1f GB", b/(1<<30))
}

// vcHost names a VM's vCenter with its host: VM names repeat across
// vCenters, and a printed or Markdown report has no links to tell them apart.
func vcHost(vc, host string) string {
	switch {
	case vc == "":
		return host
	case host == "":
		return vc
	}
	return vc + " · " + host
}

// causePage is the page of the thing a root cause names: its object page
// (storage group, PowerFlex pool, ONTAP aggregate, the one busy director,
// the UCS fabric interconnect), the congestion page for host switch ports,
// else the array (PowerMax, PowerFlex system or ONTAP cluster). causeLink
// (the brief) goes to the slow VMs instead.
func causePage(c Cause) string {
	switch {
	case c.Kind == "group" && c.Array != "" && c.Group != "":
		return objHref("pmax-sg", "array", c.Array, "sg", c.Group)
	case c.Kind == "pool" && c.Array != "" && c.Group != "":
		return objHref("pflex-pool", "system", c.Array, "pool", c.Group)
	case c.Kind == "aggr" && c.Array != "" && c.Group != "":
		return naAggrHref(c.Array, c.Group)
	case c.Kind == "fi" && c.Array != "" && c.Group != "":
		// A UCS domain is not an array: /arrays/ucs-dc19 is "not found".
		return "/fabric/fi/" + url.PathEscape(c.Array) + "/" + url.PathEscape(c.Group)
	case c.Kind == "fi":
		return "/fabric"
	case c.Kind == "director" && c.Array != "" && len(c.Items) == 1:
		return objHref("pmax-director", "array", c.Array, "director", c.Items[0])
	case c.Kind == "director" && c.Array != "":
		return arrayTabHref(c.Array, "frontend")
	case c.Kind == "srdf" && c.Array != "":
		return "/replication?" + url.Values{"kind": {"srdf"}, "array": {c.Array}}.Encode()
	case c.Kind == "fabric":
		return "/congestion"
	case c.Kind == "host":
		return ""
	case c.Array != "":
		if pl := causePlatform(c.Platform); pl != "" {
			return arrHref(pl, c.Array)
		}
		return "/arrays/" + url.PathEscape(c.Array)
	}
	return ""
}

// causePlatform is the array page's platform for a cause's ("netapp" is "ontap" there).
func causePlatform(p string) string {
	switch p {
	case "powermax", "powerflex", "ontap", "vast":
		return p
	case "netapp":
		return "ontap"
	}
	return ""
}

// findingLink is the page of a check finding's object, from its refs: the
// first VM, host, LUN, switch, OpenShift cluster or array it names.
func findingLink(refs []string) string {
	for _, pre := range []string{"vm:", "host:", "lun:", "switch:", "ocp:", "array:", "source:"} {
		for _, r := range refs {
			k, ok := strings.CutPrefix(r, pre)
			if !ok || k == "" {
				continue
			}
			switch pre {
			case "vm:":
				if vc, n, ok := strings.Cut(k, "/"); ok {
					return vmLink(vc, n)
				}
			case "host:":
				return hostLink(k)
			case "lun:":
				return "/luns/" + url.PathEscape(k)
			case "switch:":
				return "/fabric/" + url.PathEscape(k)
			case "ocp:":
				return "/ocp?cluster=" + url.QueryEscape(k)
			case "array:":
				return "/arrays/" + url.PathEscape(k)
			case "source:":
				return "/sources"
			}
		}
	}
	return ""
}

func vmLink(vc, name string) string { return "/vms/" + url.PathEscape(vc) + "/" + url.PathEscape(name) }

func hostLink(ref string) string {
	vc, h, ok := strings.Cut(ref, "/")
	if !ok {
		return ""
	}
	return "/hosts/" + url.PathEscape(vc) + "/" + url.PathEscape(h)
}

// slowSection: slow storage groups and VMs now, and over the window.
func slowSection(in *reportIn) ReportSection {
	sec := ReportSection{ID: "slow", Title: "Slow storage and VMs", Link: "/vms?slow=1"}
	var notes []string
	if in.day.Today {
		if in.est == nil {
			notes = append(notes, "Now: "+errText(in.estErr))
		} else {
			sec.Counts = append(sec.Counts,
				ReportCount{Label: "Storage groups slow now", N: float64(len(in.est.Groups)), Level: level(float64(len(in.est.Groups)), "crit"), head: true},
				vmsSlowNow(in.est))
			sec.Counts = append(sec.Counts, platformCounts(in.est)...)
			if tb, ok := causesTable(in.est); ok {
				sec.Tables = append(sec.Tables, tb)
			}
			if len(in.est.Groups) > 0 {
				tb := ReportTable{Title: "Slow storage groups now", Cols: []string{"Array", "Storage group", "Write now", "Normal", "IOPS"},
					Total: len(in.est.Groups), Link: "/luns?slow=1"}
				for _, g := range in.est.Groups[:min(reportTop, len(in.est.Groups))] {
					iops := "–"
					if g.IOPS != nil {
						iops = fmt.Sprintf("%.0f", *g.IOPS)
					}
					tb.Rows = append(tb.Rows, []string{g.Array, g.Name, msp(g.Now), msp(g.Normal), iops})
				}
				sec.Tables = append(sec.Tables, tb)
			}
			if len(in.est.Slow) > 0 {
				tb := ReportTable{Title: "Slowest VMs now", Cols: []string{"VM", "vCenter · host", "Write now", "Normal", "Cause"}, Total: in.est.SlowTotal, Link: "/vms?slow=1"}
				causes := map[string]Cause{}
				for _, c := range in.est.Causes {
					causes[c.Key] = c
				}
				for _, v := range in.est.Slow[:min(reportTop, len(in.est.Slow))] {
					cause := causeText(causes[v.Cause]) // with the array: group names repeat across arrays
					tb.Rows = append(tb.Rows, []string{v.Name, vcHost(v.VC, v.Host), msp(v.Now), msp(v.Normal), cause})
					tb.Links = append(tb.Links, vmLink(v.VC, v.Name))
				}
				sec.Tables = append(sec.Tables, tb)
			}
			notes = append(notes, in.est.Errors...)
		}
	}
	span := "in the last 24 h"
	if !in.day.Today {
		span = "that day"
	}
	if in.peaks == nil {
		notes = append(notes, "Over the day: "+errText(in.peakEr))
	} else {
		groups := in.peaks.Groups // shared with the cache: not changed in place
		if in.day.Today && in.est != nil {
			// The day's peaks are 15-minute steps on the clock: the minutes since the last
			// step are not in them. What is slow now was slow in the last 24 h too.
			groups = withSlowNow(slices.Clone(groups), in.est.Groups)
		}
		ng, nv := float64(len(groups)), float64(len(in.peaks.VMs))
		vms := ReportCount{Label: "VMs slow " + span, N: nv, Level: level(nv, "warn"), head: !in.day.Today}
		if in.peaks.Capped {
			vms.Text = fmt.Sprintf("%.0f+", nv)
		}
		sec.Counts = append(sec.Counts,
			ReportCount{Label: "Storage groups slow " + span, N: ng, Level: level(ng, "warn"), head: !in.day.Today}, vms)
		if len(groups) > 0 {
			tb := ReportTable{Title: "Worst storage groups " + span, Cols: []string{"Array", "Storage group", "Worst 15 min", "Normal"}, Total: len(groups), Link: "/heatmap"}
			for _, g := range groups[:min(reportTop, len(groups))] {
				arr, sg, _ := strings.Cut(g.Key, "/")
				tb.Rows = append(tb.Rows, []string{arr, sg, ms(g.Peak), normalText(g)})
			}
			sec.Tables = append(sec.Tables, tb)
		}
		// Today, the VMs in "Slowest VMs now" above are left out of the day's
		// table: it showed the same five rows twice (WP8 F18).
		nowShown := map[string]bool{}
		if in.day.Today && in.est != nil {
			for _, v := range in.est.Slow[:min(reportTop, len(in.est.Slow))] {
				nowShown[v.VC+"/"+v.Name] = true
			}
		}
		var dayVMs []slowPeak
		for _, v := range in.peaks.VMs {
			vc, name := splitVMKey(v.Key)
			if info, ok := in.peaks.VMInfo[v.Key]; ok && info.VC != "" {
				vc, name = info.VC, cmp.Or(info.Name, name)
			}
			if !nowShown[vc+"/"+name] {
				dayVMs = append(dayVMs, v)
			}
		}
		if len(dayVMs) > 0 {
			title := "Worst VMs " + span
			if len(nowShown) > 0 {
				title += " (not in the table above)"
			}
			tb := ReportTable{Title: title, Cols: []string{"VM", "vCenter · host", "Worst 15 min", "Normal"}, Total: len(dayVMs), Link: "/vms?sort=-lat"}
			for _, v := range dayVMs[:min(reportTop, len(dayVMs))] {
				info, ok := in.peaks.VMInfo[v.Key]
				link := ""
				if ok {
					link = vmLink(info.VC, info.Name)
				}
				vc, name := splitVMKey(v.Key)
				if info.VC != "" {
					vc = info.VC
				}
				tb.Rows = append(tb.Rows, []string{name, vcHost(vc, info.Host), ms(v.Peak), normalText(v)})
				tb.Links = append(tb.Links, link)
			}
			sec.Tables = append(sec.Tables, tb)
		}
		if in.peaks.Capped {
			notes = append(notes, "More than 500 VMs went over the latency floor; only the 500 worst were checked against their normal.")
		}
		notes = append(notes, in.peaks.Errors...)
	}
	sec.Summary = summaryOf(sec.Counts, "Nothing slow.")
	sec.Note = strings.Join(notes, " ")
	return sec
}

// vmsSlowNow: the slow VM count, never a green 0 while Aria is down.
func vmsSlowNow(e *Estate) ReportCount {
	n := float64(e.SlowTotal)
	c := ReportCount{Label: "VMs slow now", N: n, Level: level(n, "crit"), head: true}
	if e.SlowCapped { // only the 500 worst were checked against a normal: a floor
		c.Text = commas(n) + "+"
	}
	switch {
	case e.VMsUnknown && len(e.StaleVCs) > 0:
		c.Label = "VMs slow now (" + staleVCText(e.StaleVCs) + " unknown, Aria down)"
	case e.VMsUnknown:
		c.Label, c.Text, c.Level = "VMs slow now (no VM latency from Aria)", "unknown", "unknown" // Aria down, or none stored yet
	case e.VMsAsOf != nil && len(e.StaleVCs) > 0:
		c.Label = "VMs slow now (" + staleVCText(e.StaleVCs) + " as of " + e.VMsAsOf.Local().Format("15:04 MST") + ", Aria down)"
	case e.VMsAsOf != nil:
		c.Label = "VMs slow, as of " + e.VMsAsOf.Local().Format("15:04 MST") + " (Aria down)"
		if n == 0 {
			c.Level = "unknown"
		}
	}
	return c
}

// platformCounts: busy PowerMax front ends, slow PowerFlex and NetApp
// volumes now, from the estate's root causes. In the headline when not zero.
func platformCounts(e *Estate) []ReportCount {
	var dirs, pf, na, rebuild float64
	for _, c := range e.Causes {
		switch c.Kind {
		case "director":
			dirs += float64(len(c.Items))
		case "pool":
			pf += float64(c.Objects)
			if c.Rebuilding {
				rebuild++
			}
		case "aggr":
			na += float64(c.Objects)
		}
	}
	out := []ReportCount{
		{Label: "FE directors busy now", N: dirs, Level: level(dirs, "crit"), head: dirs > 0},
		{Label: "PowerFlex volumes slow now", N: pf, Level: level(pf, "crit"), head: pf > 0},
		{Label: "NetApp volumes slow now", N: na, Level: level(na, "crit"), head: na > 0},
	}
	if rebuild > 0 {
		out = append(out, ReportCount{Label: "PowerFlex pools rebuilding", N: rebuild, Level: "warn", head: true})
	}
	return out
}

// causesTable: the root causes Home lists, top first (the host side left out).
func causesTable(e *Estate) (ReportTable, bool) {
	tb := ReportTable{Title: "Root causes now", Cols: []string{"Cause", "Worst now", "Slow objects", "VMs on it"}, Link: "/"}
	for _, c := range e.Causes {
		if c.Kind == "host" {
			continue
		}
		tb.Total++
		if len(tb.Rows) == reportTop {
			continue
		}
		what := causeText(c)
		if c.Kind == "director" && c.Busy != nil {
			what += fmt.Sprintf(" (%s at %.0f%%)", strings.Join(c.Items[:min(3, len(c.Items))], ", "), *c.Busy)
		}
		objs := fmt.Sprint(max(c.Objects, 1))
		if c.Kind == "fabric" {
			objs = fmt.Sprintf("%d ports", c.Objects)
		}
		now := msp(c.Now)
		if c.Now == nil {
			switch c.Kind { // say why there is no number (WP8 F18)
			case "fi":
				now = "– (an FI has no latency metric)"
			case "fabric":
				now = "– (a switch port has no latency metric)"
			}
		}
		tb.Rows = append(tb.Rows, []string{what, now, objs, fmt.Sprint(c.VMsOn)})
		tb.Links = append(tb.Links, causePage(c))
	}
	return tb, tb.Total > 0
}

func normalText(p slowPeak) string {
	if !p.HasNormal {
		return "–"
	}
	return ms(p.Normal)
}

// summaryOf says the non-zero counts in one line, or calm when there are none.
func summaryOf(cs []ReportCount, calm string) string {
	var parts []string
	for _, c := range cs {
		if (c.N > 0 || c.Level == "unknown") && c.Level != "info" {
			parts = append(parts, countText(c)+" "+lowerFirst(c.Label))
		}
	}
	if len(parts) == 0 {
		return calm
	}
	return strings.Join(parts, ", ") + "."
}

// lowerFirst lowers the first letter, not of a name or an acronym ("VMs", "PowerFlex", "NetApp").
func lowerFirst(s string) string {
	w, _, _ := strings.Cut(s, " ")
	for _, r := range w[min(1, len(w)):] {
		if r >= 'A' && r <= 'Z' {
			return s
		}
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func countText(c ReportCount) string {
	if c.Text != "" {
		return c.Text
	}
	if c.Unit != "" && c.N >= 100 {
		return fmt.Sprintf("%.0f %s", c.N, c.Unit)
	}
	if c.Unit != "" {
		return fmt.Sprintf("%.1f %s", c.N, c.Unit)
	}
	return fmt.Sprintf("%.0f", c.N)
}

func onlyToday(sec ReportSection) ReportSection {
	sec.OnlyToday = true
	sec.Summary = "Only today: there is no history of this for a past day."
	return sec
}

// fabricSection: congestion culprits, weak optics, switch health fails, ports down.
func fabricSection(in *reportIn) ReportSection {
	sec := ReportSection{ID: "fabric", Title: "Fabric", Link: "/fabric"}
	if !in.day.Today {
		return onlyToday(sec)
	}
	var notes []string
	if in.cong == nil {
		notes = append(notes, "Congestion: "+errText(in.congErr)+".")
	} else {
		n := float64(in.cong.Culprits)
		sec.Counts = append(sec.Counts, ReportCount{Label: "Congestion culprits", N: n, Level: level(n, "crit"), head: true},
			ReportCount{Label: "Victim ports", N: float64(in.cong.Victims), Level: level(float64(in.cong.Victims), "warn")},
			ReportCount{Label: "Links spreading congestion", N: float64(in.cong.Spreading), Level: level(float64(in.cong.Spreading), "warn")})
		tb := ReportTable{Title: "Congestion culprits", Cols: []string{"Port", "Attached", "Cause", "TxWait", "Util"}, Link: "/congestion"}
		for _, p := range in.cong.Ports {
			if p.Role != "culprit" {
				continue
			}
			if tb.Total++; len(tb.Rows) < reportTop {
				tb.Rows = append(tb.Rows, []string{p.Switch + " " + p.Port, p.Attached, p.Cause, fmt.Sprintf("%.1f%%", p.TxWaitPct), fmt.Sprintf("%.0f%%", p.Util*100)})
				tb.Links = append(tb.Links, hostLink(p.Host))
			}
		}
		if tb.Total > 0 {
			sec.Tables = append(sec.Tables, tb)
		}
	}
	if in.optics == nil {
		notes = append(notes, "Optics: "+errText(in.optErr)+".")
	} else {
		// One optics count (WP8 F18): the Optics table below, Home's "optics
		// to look at" and the Fabric hub all count bad + weak + dropping.
		weak := float64(in.optics.Bad + in.optics.Weak)
		look := weak + float64(in.optics.Dropping)
		lvl := level(look, "warn")
		if weak > 0 {
			lvl = "crit"
		}
		sec.Counts = append(sec.Counts, ReportCount{Label: "Optics to look at", N: look, Level: lvl, head: true},
			ReportCount{Label: "Weak or failing optics", N: weak, Level: "info"},
			ReportCount{Label: "Optics dropping", N: float64(in.optics.Dropping), Level: "info"})
		tb := ReportTable{Title: "Optics", Cols: []string{"Port", "Attached", "State", "Rx", "To warning"}, Link: "/optics"}
		for _, p := range in.optics.Ports {
			if p.State == "ok" {
				continue
			}
			if tb.Total++; len(tb.Rows) < reportTop {
				tb.Rows = append(tb.Rows, []string{p.Switch + " " + p.Port, p.Attached, p.State, fmt.Sprintf("%.1f dBm", p.RxDBm), fmt.Sprintf("%.1f dB", p.RxMargin)})
				tb.Links = append(tb.Links, hostLink(p.Host))
			}
		}
		if tb.Total > 0 {
			sec.Tables = append(sec.Tables, tb)
		}
		notes = append(notes, in.optics.Errors...)
	}
	if in.sh == nil {
		notes = append(notes, "Switch health: "+errText(in.shErr)+".")
	} else {
		sec.Counts = append(sec.Counts, ReportCount{Label: "Switch health checks failing", N: float64(in.sh.FailChecks), Level: level(float64(in.sh.FailChecks), "crit"), head: true},
			ReportCount{Label: "Switch health warnings", N: float64(in.sh.WarnChecks), Level: level(float64(in.sh.WarnChecks), "warn")})
		tb := ReportTable{Title: "Switch health failures", Cols: []string{"Switch", "Check", "Why"}, Link: "/switch-health"}
		for _, sw := range in.sh.Switches {
			for _, c := range sw.Checks {
				if c.State != "fail" {
					continue
				}
				if tb.Total++; len(tb.Rows) < reportTop {
					tb.Rows = append(tb.Rows, []string{sw.Switch, c.Title, c.Reason})
					tb.Links = append(tb.Links, "/fabric/"+url.PathEscape(sw.Switch)+"?tab=health")
				}
			}
		}
		if tb.Total > 0 {
			sec.Tables = append(sec.Tables, tb)
		}
	}
	if in.fab == nil {
		notes = append(notes, "Ports: "+errText(in.fabErr)+".")
	} else {
		tb := ReportTable{Title: "Ports down", Cols: []string{"Port", "Fabric", "Attached"}, Link: "/fabric"}
		for _, p := range in.fab.Problems {
			if p.State != portDown {
				continue
			}
			if tb.Total++; len(tb.Rows) < reportTop {
				tb.Rows = append(tb.Rows, []string{p.Switch + " " + p.Port, p.Fabric, cmp.Or(p.Attached, p.WWPN)})
				tb.Links = append(tb.Links, "/fabric/"+url.PathEscape(p.Switch))
			}
		}
		n := float64(tb.Total)
		sec.Counts = append(sec.Counts, ReportCount{Label: "Ports down", N: n, Level: level(n, "crit"), head: true})
		if tb.Total > 0 {
			sec.Tables = append(sec.Tables, tb)
		}
	}
	sec.Summary = summaryOf(sec.Counts, "No congestion culprits, weak optics, switch failures or ports down.")
	sec.Note = strings.Join(notes, " ")
	return sec
}

// checksSection: open SAN health check findings, the ones new in the window first.
func checksSection(in *reportIn) ReportSection {
	sec := ReportSection{ID: "checks", Title: "Setup checks", Link: "/checks"}
	if in.chkErr != nil {
		sec.Summary = "Not available: " + in.chkErr.Error()
		return sec
	}
	byID := map[string]topology.CheckResult{}
	for _, c := range in.checks {
		byID[c.ID] = c
	}
	type row struct {
		f     topology.Finding
		at    time.Time
		isNew bool
		sev   int
	}
	sevRank := map[string]int{"crit": 0, "warn": 1, "info": 2}
	var rows []row
	failing := map[string]bool{}
	for _, f := range in.findings {
		if ignoredBy(in.ignores, f) != nil || in.counts != nil && !in.counts(f) {
			continue
		}
		at, _ := time.Parse(time.RFC3339, f.FirstSeen)
		isNew := !at.IsZero() && !at.Before(in.day.From) && at.Before(in.day.To.Add(time.Second))
		if !in.day.Today && !isNew {
			continue // a past day lists what appeared that day (and is still open)
		}
		failing[f.Check] = true
		rows = append(rows, row{f, at, isNew, sevRank[byID[f.Check].Severity]})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.isNew != b.isNew {
			return a.isNew
		}
		if a.sev != b.sev {
			return a.sev < b.sev
		}
		if !a.at.Equal(b.at) {
			return a.at.After(b.at)
		}
		return a.f.Check+a.f.Object < b.f.Check+b.f.Object
	})
	nNew, nCrit := 0, 0
	for _, r := range rows {
		if r.isNew {
			nNew++
		}
		if r.sev == 0 {
			nCrit++
		}
	}
	if in.day.Today {
		sec.Counts = append(sec.Counts,
			ReportCount{Label: "New findings in the last 24 h", N: float64(nNew), Level: level(float64(nNew), "warn"), head: true},
			ReportCount{Label: "Open findings", N: float64(len(rows)), Level: level(float64(len(rows)), "info")},
			ReportCount{Label: "Critical findings", N: float64(nCrit), Level: level(float64(nCrit), "crit")},
			ReportCount{Label: "Checks failing", N: float64(len(failing)), Level: "info"})
	} else {
		sec.Counts = append(sec.Counts, ReportCount{Label: "New findings that day, still open", N: float64(nNew), Level: level(float64(nNew), "warn"), head: true})
		sec.Note = "Findings that appeared that day and are still open in today's snapshot; ones fixed since are not kept."
	}
	if len(rows) > 0 {
		tb := ReportTable{Title: "Findings, new first", Cols: []string{"", "Check", "Object", "Detail", "First seen"}, Total: len(rows), Link: "/checks"}
		for _, r := range rows[:min(reportTop, len(rows))] {
			c := byID[r.f.Check]
			mark := c.Severity
			if r.isNew {
				mark += " new"
			}
			seen := r.f.FirstSeen
			if !r.at.IsZero() {
				seen = r.at.Local().Format("Jan 2 15:04 MST")
			}
			tb.Rows = append(tb.Rows, []string{mark, cmp.Or(c.Title, r.f.Check), r.f.Object, r.f.Detail, seen})
			tb.Links = append(tb.Links, "/checks?open="+url.QueryEscape(r.f.Check))
			tb.ObjectLinks = append(tb.ObjectLinks, findingLink(r.f.Refs))
		}
		sec.Tables = append(sec.Tables, tb)
	}
	sec.Summary = summaryOf(sec.Counts[:1], "No new findings.")
	if in.day.Today && len(rows) > 0 {
		sec.Summary = fmt.Sprintf("%d open findings on %d checks, %d new in the last 24 h.", len(rows), len(failing), nNew)
	}
	return sec
}

// replAllOK is the replication summary with nothing wrong (trimReport names only the kinds read).
const replAllOK = "Every SRDF pair and SnapMirror relationship is healthy."

// replicationSection: SRDF, SnapMirror and snapshot problems.
func replicationSection(in *reportIn) ReportSection {
	sec := ReportSection{ID: "replication", Title: "Replication", Link: "/replication"}
	if !in.day.Today {
		return onlyToday(sec)
	}
	if in.repl == nil {
		sec.Summary = "Not available: " + errText(in.replErr)
		return sec
	}
	r := in.repl
	crit := float64(r.SRDF.Crit + r.SnapMirror.Crit + r.Snapshots.Crit)
	warn := float64(r.SRDF.Warn + r.SnapMirror.Warn + r.Snapshots.Warn)
	sec.Counts = []ReportCount{
		{Label: "Replication critical", N: crit, Level: level(crit, "crit"), head: true},
		{Label: "Replication warnings", N: warn, Level: level(warn, "warn"), head: true},
		{Label: "SRDF pairs", N: float64(r.SRDF.Total), Level: "info"},
		{Label: "SnapMirror relationships", N: float64(r.SnapMirror.Total), Level: "info"},
	}
	tb := ReportTable{Title: "Replication problems", Cols: []string{"", "Kind", "System", "Object", "Problem"}, Link: "/replication"}
	for _, it := range r.Items {
		if it.Severity == "ok" {
			continue
		}
		if tb.Total++; len(tb.Rows) < reportTop {
			tb.Rows = append(tb.Rows, []string{it.Severity, it.Kind, it.System, it.Object, cmp.Or(it.Problem, it.State)})
		}
	}
	if tb.Total > 0 {
		sec.Tables = append(sec.Tables, tb)
	}
	sec.Summary = summaryOf(sec.Counts, replAllOK)
	sec.Note = strings.Join(r.Errors, " ")
	return sec
}

// capacitySection: pools filling soonest, and the pools that grew most in 7 days.
func capacitySection(in *reportIn) ReportSection {
	sec := ReportSection{ID: "capacity", Title: "Capacity", Link: "/capacity"}
	if !in.day.Today {
		return onlyToday(sec)
	}
	if in.capa == nil {
		sec.Summary = "Not available: " + errText(in.capErr)
		return sec
	}
	var crit, warn float64
	var soon, full []Pool
	for _, p := range in.capa.Pools {
		// Full now (95% or more, as Home and the health score say): its own count and
		// table, not "no pool fills within 90 days" beside Home's "2 pools full".
		if p.Total > 0 && p.Used/p.Total >= poolFullCrit {
			full = append(full, p)
			continue
		}
		if p.DaysLeft == nil {
			continue
		}
		// Cumulative buckets (WP8 F6): a pool full within 30 days is also
		// full within 90 days, so "within 30" <= "within 90" always.
		if *p.DaysLeft < runwayCrit {
			crit++
		}
		if *p.DaysLeft < runwayWarn {
			warn++
		}
		soon = append(soon, p)
	}
	sec.Counts = []ReportCount{
		{Label: "Pools full now", N: float64(len(full)), Level: level(float64(len(full)), "crit"), head: true},
		{Label: fmt.Sprintf("Pools full within %.0f days", runwayCrit), N: crit, Level: level(crit, "crit"), head: true},
		{Label: fmt.Sprintf("Pools full within %.0f days", runwayWarn), N: warn, Level: level(warn, "warn"), head: true},
		{Label: "Pools", N: float64(len(in.capa.Pools)), Level: "info"},
	}
	// "PowerMax 000120000003 SRP_1", as every page names an array (not "powermax ...").
	name := func(p Pool) string {
		return cmp.Or(platformLabel[p.Platform], p.Platform) + " " + p.Array + " " + p.Name
	}
	if len(full) > 0 {
		sort.Slice(full, func(i, j int) bool { return full[i].Used/full[i].Total > full[j].Used/full[j].Total })
		tb := ReportTable{Title: "Full now", Cols: []string{"Pool", "Used", "Free"}, Total: len(full), Link: "/capacity"}
		for _, p := range full[:min(reportTop, len(full))] {
			tb.Rows = append(tb.Rows, []string{name(p), fmt.Sprintf("%.0f%% of %s", 100*p.Used/p.Total, sizeText(p.Total)) + oldTail(p), sizeText(max(0, p.Total-p.Used))})
		}
		sec.Tables = append(sec.Tables, tb)
	}
	if len(soon) > 0 {
		tb := ReportTable{Title: "Filling soonest", Cols: []string{"Pool", "Used", "Grows per day", "Full in"}, Total: len(soon), Link: "/capacity"}
		for _, p := range soon[:min(reportTop, len(soon))] { // loadCapacity sorts by days left
			tb.Rows = append(tb.Rows, []string{name(p), fmt.Sprintf("%.0f%% of %s", 100*p.Used/max(p.Total, 1), sizeText(p.Total)) + oldTail(p), sizeText(p.GrowthPerDay), fmt.Sprintf("%.0f days", *p.DaysLeft)})
		}
		sec.Tables = append(sec.Tables, tb)
	}
	type grow struct {
		p Pool
		g float64
	}
	var gs []grow
	for _, p := range in.capa.Pools {
		if g, ok := growth7d(p.History); ok && g > 0 {
			gs = append(gs, grow{p, g})
		}
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].g > gs[j].g })
	if len(gs) > 0 {
		tb := ReportTable{Title: "Grew most in 7 days", Cols: []string{"Pool", "Grew", "Used"}, Total: len(gs), Link: "/capacity"}
		for _, g := range gs[:min(reportTop, len(gs))] {
			tb.Rows = append(tb.Rows, []string{name(g.p), "+" + sizeText(g.g), fmt.Sprintf("%.0f%%", 100*g.p.Used/max(g.p.Total, 1))})
		}
		sec.Tables = append(sec.Tables, tb)
	}
	sec.Summary = summaryOf(sec.Counts[:3], fmt.Sprintf("No pool is full or fills within %.0f days.", runwayWarn))
	// "No pool fills" is a verdict only where there is a forecast behind it: no pool at all (a site with no
	// capacity numbers), or only new or stale pools, is "unknown", not "fine".
	nForecast := 0
	for _, p := range in.capa.Pools {
		if !p.Stale && !p.New && p.Total > 0 {
			nForecast++
		}
	}
	switch {
	case len(in.capa.Pools) == 0:
		sec.Summary = "No pool numbers: nothing to forecast."
	case nForecast == 0 && len(full) == 0:
		sec.Summary = "No pool has a forecast yet (too new or no numbers)."
	}
	notes := capacityCaveats(in.capa)
	if len(in.capa.Errors) > 0 {
		notes = append([]string{"Missing: " + strings.Join(in.capa.Errors, "; ")}, notes...)
	}
	sec.Note = strings.Join(notes, " ")
	return sec
}

// oldTail: " (last known, 5 h old)" after a pool's numbers, "" when fresh.
func oldTail(p Pool) string {
	if n := p.oldNote(); n != "" {
		return " (" + n + ")"
	}
	return ""
}

// growth7d is the used bytes added over the last 7 daily points (or as many as there are, at least 2).
func growth7d(h [][2]float64) (float64, bool) {
	if len(h) < 2 {
		return 0, false
	}
	last := h[len(h)-1]
	first := h[0]
	for i := len(h) - 1; i >= 0; i-- {
		if last[0]-h[i][0] > 7*86400+1 {
			break
		}
		first = h[i]
	}
	if first[0] == last[0] {
		return 0, false
	}
	return last[1] - first[1], true
}

// reclaimSection: storage with no I/O for 30 days.
func reclaimSection(in *reportIn) ReportSection {
	sec := ReportSection{ID: "reclaim", Title: "Reclaim", Link: "/reclaim"}
	if !in.day.Today {
		return onlyToday(sec)
	}
	if in.idle == nil {
		sec.Summary = "Not available: " + errText(in.idleErr)
		return sec
	}
	var bytes int64
	var count int
	plats := slices.Sorted(func(yield func(string) bool) {
		for k := range in.idle.Totals {
			if !yield(k) {
				return
			}
		}
	})
	for _, k := range plats {
		bytes += in.idle.Totals[k].Bytes
		count += in.idle.Totals[k].Count
	}
	gb := float64(bytes) / (1 << 30)
	sec.Counts = []ReportCount{
		{Label: fmt.Sprintf("Idle %d days", idleDays), N: gb, Unit: "GB", Level: "info", head: true},
		{Label: "Idle objects", N: float64(count), Level: "info"},
	}
	// Nothing could be judged yet (a fresh install: every object has under idleDays of numbers): the headline says
	// with "–" (not "0.0 GB idle 30 days", which reads as a measured nothing); the summary says why.
	if count == 0 && len(in.idle.Rows) == 0 && len(idleCaveats(in.idle.Young, in.idle.NoData)) > 0 {
		for i := range sec.Counts {
			sec.Counts[i].Text, sec.Counts[i].Level = "–", "unknown"
		}
	}
	rows := slices.Clone(in.idle.Rows)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].SizeBytes > rows[j].SizeBytes })
	if len(rows) > 0 {
		tb := ReportTable{Title: fmt.Sprintf("Largest with no I/O for %d days", idleDays), Cols: []string{"Platform", "System", "Name", "Size", "Used by"}, Total: len(rows), Link: "/reclaim"}
		for _, it := range rows[:min(reportTop, len(rows))] {
			users := strings.Join(it.Users[:min(2, len(it.Users))], ", ")
			if users == "" {
				users = "nobody"
			}
			tb.Rows = append(tb.Rows, []string{it.Platform, it.Array, it.Name, sizeText(float64(it.SizeBytes)), users})
		}
		sec.Tables = append(sec.Tables, tb)
	}
	if n := len(idleCaveats(in.idle.Young, in.idle.NoData)); count == 0 && n > 0 && len(rows) == 0 {
		// Objects were not judged (new, or no numbers): "nothing idle" would be a guess.
		sec.Summary = fmt.Sprintf("Nothing judged idle for %d days yet.", idleDays)
	} else if count == 0 {
		sec.Summary = fmt.Sprintf("Nothing has sat idle for %d days.", idleDays)
	} else {
		sec.Summary = fmt.Sprintf("%s in %d objects did no I/O for %d days.", sizeText(float64(bytes)), count, idleDays)
	}
	sec.Note = strings.Join(append(idleCaveats(in.idle.Young, in.idle.NoData), in.idle.Errors...), " ")
	return sec
}

// idleCaveats: what "nothing has sat idle" cannot see yet: objects idle so far
// whose numbers start less than idleDays ago, and objects with no I/O numbers.
func idleCaveats(young, noData map[string]int) []string {
	var out []string
	sum := func(m map[string]int) int {
		n := 0
		for _, v := range m {
			n += v
		}
		return n
	}
	if n := sum(young); n > 0 {
		out = append(out, fmt.Sprintf("%s with no I/O so far, but under %d days of numbers: not counted yet.", briefN(n, "object", "objects"), idleDays))
	}
	if n := sum(noData); n > 0 {
		out = append(out, fmt.Sprintf("%s with no I/O numbers at all: not judged.", briefN(n, "object", "objects")))
	}
	return out
}

// changesSection: what changed in the window, by kind, newest first.
func changesSection(in *reportIn) ReportSection {
	sec := ReportSection{ID: "changes", Title: "What changed", Link: "/history?since=24h"}
	if !in.day.Today {
		sec.Link = "/history?since=30d"
	}
	if in.changes == nil {
		sec.Summary = "Not available: " + errText(in.chgErr)
		return sec
	}
	c := in.changes
	sec.Counts = []ReportCount{{Label: "Changes", N: float64(c.Total), Level: "info", head: true}}
	kinds := slices.Sorted(func(yield func(string) bool) {
		for k := range c.Kinds {
			if !yield(k) {
				return
			}
		}
	})
	sort.SliceStable(kinds, func(i, j int) bool { return c.Kinds[kinds[i]] > c.Kinds[kinds[j]] })
	for _, k := range kinds {
		sec.Counts = append(sec.Counts, ReportCount{Label: k, N: float64(c.Kinds[k]), Level: "info"})
	}
	if len(c.Rows) > 0 {
		tb := ReportTable{Title: "Newest", Cols: []string{"When", "Kind", "Change", "Object", "Detail"}, Total: c.Total, Link: sec.Link}
		for _, ch := range c.Rows[:min(reportTop, len(c.Rows))] {
			at := ch.At
			if t, err := time.Parse(time.RFC3339, ch.At); err == nil {
				at = t.Local().Format("Jan 2 15:04 MST")
			}
			tb.Rows = append(tb.Rows, []string{at, ch.Kind, ch.Action, ch.Object, ch.Detail})
		}
		sec.Tables = append(sec.Tables, tb)
	}
	if c.Total == 0 {
		sec.Summary = "No changes recorded."
		if c.From != "" && c.From > in.day.To.UTC().Format(time.RFC3339) {
			sec.Summary = "History starts after this day."
		} else if t, err := time.Parse(time.RFC3339, c.From); err == nil && t.After(in.day.From) {
			// History starts inside the window: "no changes" covers only the time since.
			sec.Summary = "No changes since " + t.Local().Format("Jan 2 15:04 MST") + ", when change history starts (SANset's first map build)."
		}
	} else {
		var parts []string
		for _, k := range kinds[:min(4, len(kinds))] {
			parts = append(parts, fmt.Sprintf("%d %s", c.Kinds[k], k))
		}
		sec.Summary = fmt.Sprintf("%d changes: %s.", c.Total, strings.Join(parts, ", "))
	}
	return sec
}

// Markdown is the report as plain Markdown: headline, then each section's
// counts and top rows with the page to open for the rest.
func (r *Report) Markdown() string {
	var b strings.Builder
	title := "SANset daily report, " + r.Date
	fmt.Fprintf(&b, "# %s\n\n", title)
	if r.Today {
		fmt.Fprintf(&b, "Last 24 hours to %s. ", r.To.Local().Format("2006-01-02 15:04 MST"))
	} else {
		fmt.Fprintf(&b, "The day %s (local time). Sections marked only today have no history. ", r.Date)
	}
	if r.BuiltAt != "" {
		fmt.Fprintf(&b, "Topology built %s.", siteStamp(r.BuiltAt))
	}
	b.WriteString("\n\n## Headline\n\n")
	switch {
	case r.FreshNote != "":
		fmt.Fprintf(&b, "- %s\n", r.FreshNote)
	case r.Fresh == 0 && len(r.Stale) == 0:
		b.WriteString("- Sources: none reporting yet\n")
	case len(r.Stale) == 0 && len(r.Unreported) == 0:
		fmt.Fprintf(&b, "- Sources: all %d fresh\n", r.Fresh)
	case len(r.Stale) == 0:
		fmt.Fprintf(&b, "- Sources: %d fresh, %d not reported yet (%s)\n", r.Fresh, len(r.Unreported), strings.Join(r.Unreported, ", "))
	default:
		fmt.Fprintf(&b, "- Sources: %d fresh, %d stale (%s)\n", r.Fresh, len(r.Stale), strings.Join(r.Stale, ", "))
	}
	for _, c := range r.Headline {
		mark := ""
		if c.Level == "crit" || c.Level == "warn" || c.Level == "unknown" {
			mark = " **" + c.Level + "**"
		}
		fmt.Fprintf(&b, "- %s: %s%s\n", c.Label, countText(c), mark)
	}
	for _, s := range r.Sections {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", s.Title, s.Summary)
		if s.OnlyToday {
			continue
		}
		var cs []string
		for _, c := range s.Counts {
			cs = append(cs, fmt.Sprintf("%s %s", c.Label, countText(c)))
		}
		if len(cs) > 0 {
			fmt.Fprintf(&b, "\n%s\n", strings.Join(cs, " · "))
		}
		for _, t := range s.Tables {
			fmt.Fprintf(&b, "\n**%s** (%d of %d, all on %s)\n\n", t.Title, len(t.Rows), t.Total, t.Link)
			cols := slices.Clone(t.Cols)
			for i := range cols {
				if cols[i] == "" {
					cols[i] = " "
				}
			}
			fmt.Fprintf(&b, "| %s |\n|%s\n", strings.Join(cols, " | "), strings.Repeat(" --- |", len(cols)))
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

func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	if s == "" {
		return "–"
	}
	return s
}

// reportNeeds: the source kinds a count needs, by its label's start (any one will do).
var reportNeeds = []struct {
	prefix string
	ok     func(Present) bool
}{
	{"Storage groups slow", func(p Present) bool { return p.PowerMax }},
	{"FE directors busy", func(p Present) bool { return p.PowerMax }},
	{"SRDF ", func(p Present) bool { return p.PowerMax }},
	{"PowerFlex ", func(p Present) bool { return p.PowerFlex }},
	{"NetApp ", func(p Present) bool { return p.NetApp }},
	{"SnapMirror ", func(p Present) bool { return p.NetApp }},
	{"VMs slow", func(p Present) bool { return p.VMware && p.Aria }},
	{"Congestion ", func(p Present) bool { return p.MDS }},
	{"Victim ports", func(p Present) bool { return p.MDS }},
	{"Links spreading", func(p Present) bool { return p.MDS }},
	{"Weak or failing optics", func(p Present) bool { return p.MDS }},
	{"Optics dropping", func(p Present) bool { return p.MDS }},
	{"Optics to look at", func(p Present) bool { return p.MDS }},
	{"Switch health", func(p Present) bool { return p.MDS }},
	{"Ports down", func(p Present) bool { return p.MDS }},
}

// sectionNeeds: whole sections that mean nothing without these kinds.
var sectionNeeds = map[string]func(Present) bool{
	"slow":        func(p Present) bool { return p.Storage() || p.VMware && p.Aria },
	"fabric":      func(p Present) bool { return p.MDS },
	"replication": func(p Present) bool { return p.PowerMax || p.NetApp },
	"protection":  func(p Present) bool { return p.PowerMax || p.NetApp },
	"capacity":    Present.Storage,
	"reclaim":     func(p Present) bool { return p.Storage() || p.VMware || p.OpenShift },
	"checks":      Present.Inventory,
	"changes":     Present.Inventory,
}

// dropCol removes a table column by name.
func dropCol(tb ReportTable, name string) ReportTable {
	i := slices.Index(tb.Cols, name)
	if i < 0 {
		return tb
	}
	tb.Cols = slices.Delete(slices.Clone(tb.Cols), i, i+1)
	rows := make([][]string, len(tb.Rows))
	for r, row := range tb.Rows {
		if i < len(row) {
			row = slices.Delete(slices.Clone(row), i, i+1)
		}
		rows[r] = row
	}
	tb.Rows = rows
	return tb
}

// trimReport drops the sections and counts for kinds of source the site does
// not have: no "0 PowerFlex volumes slow" or "0 ports down" where there is no
// PowerFlex or switch, which reads as healthy.
func trimReport(secs []ReportSection, p Present) []ReportSection {
	out := secs[:0]
	for _, sec := range secs {
		if ok := sectionNeeds[sec.ID]; ok != nil && !ok(p) {
			continue
		}
		counts := sec.Counts[:0]
		for _, c := range sec.Counts {
			keep := true
			for _, n := range reportNeeds {
				if strings.HasPrefix(c.Label, n.prefix) {
					keep = n.ok(p)
					break
				}
			}
			if keep {
				counts = append(counts, c)
			}
		}
		sec.Counts = counts
		if sec.ID == "replication" && sec.Summary == replAllOK && p.PowerMax != p.NetApp { // name only what is read
			sec.Summary = map[bool]string{true: "Every SRDF pair is healthy.", false: "Every SnapMirror relationship is healthy."}[p.PowerMax]
		}
		if !p.VMware { // no vCenter: "0 VMs on it" is not known, not zero
			for i := range sec.Tables {
				sec.Tables[i] = dropCol(sec.Tables[i], "VMs on it")
			}
		}
		out = append(out, sec)
	}
	return out
}

// protectionSection: storage with no copy at all (docs/protection.md).
func protectionSection(in *reportIn) ReportSection {
	sec := ReportSection{ID: "protection", Title: "Protection gaps", Link: "/replication#protection", OnlyToday: !in.day.Today}
	if !in.day.Today {
		sec.Note = "Only today."
		return sec
	}
	p := in.prot
	if p == nil {
		sec.Note = "Not read: " + errText(in.protErr)
		return sec
	}
	var gaps int
	var bytes int64
	for _, k := range []string{"powermax", "netapp"} {
		c := p.Counts[k]
		gaps += c.Gaps
		bytes += c.Bytes
	}
	lvl := "ok"
	if gaps > 0 {
		lvl = "warn"
	}
	sec.Counts = []ReportCount{
		{Label: "with no copy", N: float64(gaps), Level: lvl, head: true},
		{Label: "TB with no copy", N: float64(bytes) / (1 << 40), Unit: "TB", Level: lvl}, // TB = 2^40, as every size in SANset
	}
	if _, ok := p.Counts["openshift"]; ok { // no OpenShift volume read: no count, not a zero
		sec.Counts = append(sec.Counts, ReportCount{Label: "OpenShift PVs on them", N: float64(p.Counts["openshift"].Gaps), Level: lvl})
	}
	sec.Summary = "No SRDF, SnapVX, SnapMirror or snapshots: " + cmp.Or(protSummary(p), "none")
	tb := ReportTable{Title: "Owners with the most uncopied storage", Cols: []string{"Owner", "Objects", "TB"}, Total: len(p.Owners), Link: "/replication#protection"}
	for _, o := range p.Owners[:min(reportTop, len(p.Owners))] {
		tb.Rows = append(tb.Rows, []string{o.Owner, fmt.Sprint(o.Gaps), fmt.Sprintf("%.1f", float64(o.Bytes)/(1<<40))})
	}
	if len(tb.Rows) > 0 {
		sec.Tables = []ReportTable{tb}
	}
	sec.Note = strings.Join(p.NotChecked, "; ")
	return sec
}
