package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/advisory"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

// SourceStatus is one configured source with its latest pull numbers.
type SourceStatus struct {
	Name, Type, URL string
	Interval        string
	Status          string // healthy | late | failing | unknown
	Why             string
	LastSuccess     *int64 // unix seconds
	Duration        *float64
	Objects         *float64
	Calls           *float64
	LagSeconds      *float64
	Progress        *float64
	FailuresHour    *float64
	Version         string
	// Load on the source (docs/source-load.md): its caps, and every call
	// SANset made to it in the last hour (cycles, retries, sign-ins and
	// on-demand reads), and how often it answered "busy" (429/503).
	MaxSessions       int
	MaxCallsPerSecond float64
	CallsPerMinute    *float64 // last hour's average
	BusyHour          *float64
	// CertExpiry: when the source's TLS certificate ends (unix seconds;
	// docs/expiry.md). Drift: changes seen in its answers (docs/drift.md).
	CertExpiry *int64      `json:",omitempty"`
	Drift      []DriftItem `json:",omitempty"`
	// State is the plain word for the Sources page and Home: working,
	// half working, late, failing, not polled yet or paused
	// (docs/diagnostics.md). Status keeps its values for filters.
	// Paused: disabled in the config or Settings; SANset does not poll it.
	State  string
	Paused bool `json:",omitempty"`
	// Why it is not working (collector/outcome.go): the last cycle error in
	// plain words (Error), its raw text (ErrorDetail), failed | partial |
	// config (ErrorKind), when (ErrorAt, unix seconds) and the source's own
	// hint of what to check (Hint). Only set while that error is newer than
	// the last success.
	Error       string `json:",omitempty"`
	ErrorDetail string `json:",omitempty"`
	ErrorKind   string `json:",omitempty"`
	ErrorAt     *int64 `json:",omitempty"`
	Hint        string `json:",omitempty"`
	// PausedUntil: the source's breaker is open after failed cycles; no
	// call goes out until then. RunningSince: a cycle started then and has
	// not ended (set only when that is longer than the source's interval).
	PausedUntil  *int64 `json:",omitempty"`
	RunningSince *int64 `json:",omitempty"`
	// Problems: data problems counted in the last hour (answers left out,
	// shrunk reads, refused objects), by kind. Kept: objects whose last good
	// inventory is served because a read shrank (sources.Guard).
	Problems []SourceProblem `json:",omitempty"`
	Kept     []string        `json:",omitempty"`
	// GapBuckets: 5-minute buckets of the lookback (refill_max) that the gap
	// checker found short of samples (no-gap rule 5); nil: not checked.
	GapBuckets *float64 `json:",omitempty"`
}

// SourceProblem is one kind of data problem and how often it was seen in the last hour.
type SourceProblem struct {
	Kind  string
	Count float64
}

type sourcesResp struct {
	Sources []SourceStatus
	Metrics bool   // false: no metrics store, only the configured list
	Error   string // metrics store unreachable
	// WriteProblem: pulled numbers are not reaching the database the pages
	// read (vmagent or the external VictoriaMetrics refuses them); "" when fine.
	WriteProblem string `json:",omitempty"`
	// Fallback: the metrics store is unreadable and the rows come from the
	// collector's memory (what each source's last cycle said); "" normally.
	Fallback string `json:",omitempty"`
}

// pullSeries are read per (source, instance) for the Sources page.
var pullSeries = map[string]string{
	"last":     "sanset_source_last_success_timestamp",
	"duration": "sanset_pull_duration_seconds",
	"objects":  "sanset_pull_objects",
	"calls":    "sanset_pull_calls",
	"lag":      "sanset_pull_lag_seconds",
	"progress": "sanset_pull_progress_ratio",
	"failures": "increase(sanset_pull_failures_total[1h])",
	"requests": "increase(sanset_source_requests_total[1h])",
	"busy":     "increase(sanset_source_busy_total[1h])",
	"cert":     "sanset_source_cert_expiry_timestamp",
	"paused":   "sanset_source_breaker_open_until_timestamp",
	"started":  "sanset_source_cycle_started_timestamp",
	"interval": "sanset_pull_interval_seconds",
	"gaps":     "sanset_gap_buckets",
}

// sourceErr is the newest error series of one source.
type sourceErr struct {
	at                         float64
	kind, reason, detail, hint string
}

func (s *Server) sources(w http.ResponseWriter, r *http.Request) {
	resp, err := s.srcCache.get("all", func() (*sourcesResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return s.loadSources(ctx, time.Now()), nil
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if st := r.URL.Query().Get("status"); st != "" { // attention: late, failing or half working (counts.go)
		resp = sourcesOnly(resp, st)
	}
	writeJSON(w, resp)
}

func (s *Server) loadSources(ctx context.Context, now time.Time) *sourcesResp {
	resp := &sourcesResp{Sources: []SourceStatus{}}
	for _, src := range s.sourceList() {
		resp.Sources = append(resp.Sources, SourceStatus{Name: src.Name, Type: src.Type, URL: src.URL, Interval: shortDur(src.Interval.Duration),
			MaxSessions: src.Budget.MaxSessions, MaxCallsPerSecond: src.Budget.MaxCallsPerSecond})
	}
	if s.Metrics == nil {
		resp.Error = "metrics store not configured"
		resp.Sources = append(resp.Sources, s.pausedRows()...)
		return resp
	}
	resp.Metrics = true
	vals := map[string]map[string]float64{} // series -> "source/instance" -> value
	versions := map[string]string{}
	var errs []error
	for k, m := range pullSeries {
		q := fmt.Sprintf("max by (source, instance) (last_over_time(%s[1h]))", m)
		if strings.HasPrefix(m, "increase(") { // already a window
			q = fmt.Sprintf("max by (source, instance) (%s)", m)
		}
		if k == "started" || k == "paused" {
			// Only while the collector still reports it: a leader that went
			// away mid-cycle leaves its start time in the store, which an
			// hour-long window would show as a stuck cycle.
			q = fmt.Sprintf("max by (source, instance) (last_over_time(%s[5m]))", m)
		}
		ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		vals[k] = map[string]float64{}
		for _, x := range ser {
			if n := len(x.Points); n > 0 {
				vals[k][x.Labels["source"]+"/"+x.Labels["instance"]] = x.Points[n-1][1]
			}
		}
	}
	if ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, version) (last_over_time(sanset_source_info[1d]))", now, now, time.Minute); err == nil {
		for _, x := range ser {
			k := x.Labels["source"] + "/" + x.Labels["instance"]
			if old := versions[k]; old == "" || advisory.Compare(x.Labels["version"], old) > 0 { // an upgrade today: two series
				versions[k] = x.Labels["version"]
			}
		}
	}
	// NX-OS per switch: the topology's, as Switch inventory, Rollouts and
	// Advisories show it (advEstate: one version per switch).
	if t, err := s.snapOrNil(); t != nil && err == nil {
		for n, v := range topoVersions(ctx, t).byName[topology.CompNXOS] {
			versions[config.TypeMDS+"/"+n] = v.Version
		}
	}
	// NetApp clusters through Harvest: their ONTAP release (node_labels), from
	// the same resolver as Advisories and the array header.
	if est, err := s.advEstate(ctx); err == nil {
		for k, v := range arrayVersions(est.objects) {
			if c, ok := strings.CutPrefix(k, topology.PlatONTAP+"\x00"); ok {
				versions["harvest/"+c] = v
			}
		}
	}
	notes := s.sourceNotes(ctx, now) // half-working or stopped (NetApp clusters through Harvest): source_notes.go
	errs2, problems, kept := s.sourceTroubles(ctx)
	drift := s.driftCached(ctx)
	resp.WriteProblem = s.writeProblem(ctx, now)
	probs := s.sourceProblems(ctx, now)
	if len(errs) == len(pullSeries) {
		resp.Error = uniqueErrors(errs)
		// The metrics store does not answer: the collector still knows each
		// source's last cycle in memory. Rows are built from that through the
		// same code below; without it they stay "not readable".
		if !s.collectorFallback(ctx, vals, errs2) {
			for i := range resp.Sources {
				resp.Sources[i].Status, resp.Sources[i].State, resp.Sources[i].Why = "unknown", "not readable", "pull numbers not readable: the metrics store does not answer"
			}
			resp.Sources = append(resp.Sources, s.pausedRows()...)
			return resp
		}
		resp.Fallback = "the metrics store does not answer: this is the collector's own last cycle per source (no history, no call counts)"
	}
	// Jobs that report but are not in the source list (the kuparashit
	// topology job) get a row of their own.
	known := map[string]bool{}
	for _, st := range resp.Sources {
		known[st.Type+"/"+st.Name] = true
	}
	var extra []string
	for k := range vals["last"] {
		if !known[k] {
			extra = append(extra, k)
		}
	}
	for k := range notes {
		if _, ok := vals["last"][k]; !ok && !known[k] {
			extra = append(extra, k) // a cluster Harvest stopped reporting before this collector started
		}
	}
	sort.Strings(extra)
	polled := map[string]bool{}
	for _, t := range []string{config.TypeAria, config.TypeUnisphere, config.TypeMDS, config.TypePowerFlex, config.TypeOCP, config.TypeUCS, config.TypeKuparashit, config.TypeVCenter} {
		polled[t] = true
	}
	polled[config.TypeONTAPRest] = true // NetApp read directly
	for _, k := range extra {
		typ, name, _ := strings.Cut(k, "/")
		// A source removed from the config (or renamed) keeps its last
		// values in VictoriaMetrics for the hour this reads: it is not a row.
		// The kuparashit topology job reports under its folder.
		if polled[typ] && !(typ == config.TypeKuparashit && strings.Contains(name, "/")) {
			continue
		}
		if typ == "harvest" && metrics.NetAppExcluded(name, "") { // left out on Settings > NetApp: its last row stays in the store for an hour
			continue
		}
		iv := "on change"
		if v, ok := vals["interval"][k]; ok && v > 0 && typ != config.TypeKuparashit { // the topology job rebuilds on change
			iv = shortDur(time.Duration(v) * time.Second)
		}
		resp.Sources = append(resp.Sources, SourceStatus{Name: name, Type: typ, Interval: iv})
	}
	for i := range resp.Sources {
		st := &resp.Sources[i]
		k := st.Type + "/" + st.Name
		get := func(name string) *float64 {
			if v, ok := vals[name][k]; ok {
				return &v
			}
			return nil
		}
		st.Duration, st.Objects, st.Calls, st.LagSeconds, st.Progress, st.FailuresHour = get("duration"), get("objects"), get("calls"), get("lag"), get("progress"), get("failures")
		if v := get("last"); v != nil && *v > 0 {
			t := int64(*v)
			st.LastSuccess = &t
		}
		st.Version = versions[k]
		if v := get("requests"); v != nil {
			perMin := *v / 60
			st.CallsPerMinute = &perMin
		}
		st.BusyHour = get("busy")
		if v := get("cert"); v != nil && *v > 0 {
			t := int64(*v)
			st.CertExpiry = &t
		}
		st.Drift = driftOf(drift, st.Type, st.Name)
		interval := s.sourceInterval(st.Name)
		if v := get("interval"); v != nil && *v > 0 && !s.configured(st.Name) {
			interval = time.Duration(*v) * time.Second // a job of its own (Harvest exporter, brain)
		}
		if st.Interval == "on change" {
			interval = 8 * time.Hour // rebuilds only when exports change: failing after a day of silence
		}
		if st.Type == "harvest" { // NetApp clusters through Harvest: read hourly (collector ontap_health.go)
			st.Interval, interval = "1h", time.Hour
		}
		if e, ok := errs2[k]; ok {
			at := int64(e.at)
			// An error older than the last success is over (the series
			// stays in the store for a while after it is cleared).
			if st.LastSuccess == nil || at >= *st.LastSuccess {
				st.Error, st.ErrorDetail, st.ErrorKind, st.ErrorAt, st.Hint = e.reason, e.detail, e.kind, &at, e.hint
			}
		}
		if v := get("paused"); v != nil && int64(*v) > now.Unix() {
			t := int64(*v)
			st.PausedUntil = &t
		}
		if v := get("started"); v != nil && *v > 0 {
			t := int64(*v)
			newer := (st.LastSuccess == nil || t > *st.LastSuccess) && (st.ErrorAt == nil || t > *st.ErrorAt)
			if newer && now.Sub(time.Unix(t, 0)) > interval {
				st.RunningSince = &t
			}
		}
		st.Problems = problems[k]
		st.GapBuckets = get("gaps")
		st.Kept = kept[k]
		st.Status, st.Why = classify(st, interval, now)
		st.State = stateWord(st)
		st.Status, st.Why = withNote(st.Status, st.Why, notes[k])
		st.Status, st.Why = withProblems(st.Status, st.Why, probs[k])
		st.Why = tidyWhy(st.Why)
		if st.State == "working" && st.Status != "healthy" {
			st.State = st.Status
		}
	}
	resp.Sources = append(resp.Sources, s.pausedRows()...)
	sort.SliceStable(resp.Sources, func(i, j int) bool {
		return statusRank[resp.Sources[i].Status] < statusRank[resp.Sources[j].Status]
	})
	return resp
}

// pausedRows: one row per disabled source.
func (s *Server) pausedRows() []SourceStatus {
	var out []SourceStatus
	for _, src := range s.pausedList() {
		out = append(out, SourceStatus{Name: src.Name, Type: src.Type, URL: src.URL, Interval: shortDur(src.Interval.Duration),
			Status: "paused", State: "paused", Paused: true, Why: "paused in Settings (disabled): not polled, its numbers are not collected",
			MaxSessions: src.Budget.MaxSessions, MaxCallsPerSecond: src.Budget.MaxCallsPerSecond})
	}
	return out
}

// uniqueErrors joins the distinct error texts: one query per pull series
// failed with the same "metrics database ... is not answering", and the page
// showed it ten times in a row.
func uniqueErrors(errs []error) string {
	seen := map[string]bool{}
	var out []string
	for _, e := range errs {
		if m := e.Error(); !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return strings.Join(out, "; ")
}

var statusRank = map[string]int{"failing": 0, "late": 1, "unknown": 2, "healthy": 3, "paused": 4}

// SetSources swaps the source list after a config reload.
func (s *Server) SetSources(srcs []config.Source) {
	s.srcMu.Lock()
	s.Sources = SourceList(srcs)
	s.srcMu.Unlock()
}

// SetOwners replaces the owner rules (Settings screen or config reload).
func (s *Server) SetOwners(rules []config.OwnerRule) {
	s.srcMu.Lock()
	s.Owners = rules
	s.srcMu.Unlock()
}

func (s *Server) owners() []config.OwnerRule {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	return s.Owners
}

// ApplyLive is ApplyConfig plus sign-in (api.auth), for the running api:
// sign-in can be turned on or changed from Settings without a restart.
func (s *Server) ApplyLive(c *config.Config) {
	s.ApplyConfig(c)
	s.applyAI(c.API.AI)
	if rt := s.brainRuntime(); rt != nil {
		rt.Apply(c.Brain)
	}
	if s.Auth != nil {
		if err := s.Auth.Configure(c.API.Auth); err != nil {
			slog.Error("sign-in change rejected, keeping the running sign-in", "err", err)
		} else if c.API.Auth.Enabled() {
			slog.Info("sign-in with Active Directory", "domain", c.API.Auth.Domain, "group", c.API.Auth.Group)
		}
	}
}

// ApplyConfig takes a new config's sources, owner rules and thresholds.
func (s *Server) ApplyConfig(c *config.Config) {
	s.SetGameLab(c.GameLab)                                       // game days lab mode (gamelab.go)
	s.applyNetAppExclude(c.NetAppExclude)                         // Settings > NetApp (settings_netapp.go)
	metrics.SetNetAppSites(metrics.SiteNames(c.Sites, c.Sources)) // same cluster name at two sites (netappsites.go)
	// NetApp clusters read directly (netappdirect.go)
	metrics.SetNetAppDirect(config.HasType(c.Sources, config.TypeONTAPRest))
	s.SetSources(config.Enabled(c.Sources))
	var paused []config.Source
	for _, src := range c.Sources {
		if src.Disabled {
			paused = append(paused, src)
		}
	}
	s.srcMu.Lock()
	s.paused = SourceList(paused)
	s.srcMu.Unlock()
	s.SetOwners(c.API.Owners)
	s.srcMu.Lock()
	s.VCenterHosts = c.API.VCenterHosts
	s.srcMu.Unlock()
	s.SetCheckIgnores(c.API.CheckIgnores)
	s.SetTriage(c.API.Triage)
	s.srcMu.Lock()
	s.OwnCertFile = c.API.TLS.CertFile
	s.srcMu.Unlock()
	s.SetExpiries(c.API.Expiries)
	s.SetClusterCerts(c.API.ClusterCerts) // SANset's own certificates (clustercerts.go)
	s.SetGoldenRules(c.API.GoldenRules)
	SetThresholds(c.API.Thresholds)
	s.SetTuner(c.API.Tuner) // rule tuner settings and decisions (tuner.go)
	// Definition-changed markers and dismissals (defchange.go).
	SetDefChange(c.API.DefChange)
	SetOpticsForecast(c.API.OpticsForecast)
	SetDecommission(c.API.Decommission)
	SetSlowDrain(c.API.SlowDrain) // slow-drain protection levels and driver rows (slowdrain.go)
	SetStaleAfter(c.API.StaleAfter)
	SetTicket(c.API.Ticket) // copy as ticket templates (ticket.go)
	s.applyMetricsLive(c)
	// Answers that depend on these: drop them now rather than within a minute.
	s.srcCache.reset()
	s.freshCache.reset()
	s.breakCache.reset()
	s.estateCache.reset()
	s.hopsCache.reset()
	s.devCache.reset()
	s.diagCache.reset()
	s.insCache.reset()
	s.fabCache.reset() // port busy and TxWait limits
	s.healthCache.reset()
	s.reportCache.reset()
	// These read the thresholds or the stale-after times too (slow VMs, port
	// limits, slow-drain), directly or through the answers above.
	s.slowCache.reset()
	s.congCache.reset()
	s.neighCache.reset()
	s.flowCache.reset()
	s.briefCache.reset()
	s.periodCache.reset()  // weekly and monthly report (report_period.go)
	s.vmStatsCache.reset() // a new metrics database (Settings) answers for the same VMs
	s.grpStatsCache.reset()
	s.lunStatsCache.reset()
	s.warmSoon() // load them again now, not when the first person opens a page
}

// pausedList: sources kept in the config but paused (disabled).
func (s *Server) pausedList() []config.Source {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	return s.paused
}

func (s *Server) sourceList() []config.Source {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	return s.Sources
}

func (s *Server) sourceInterval(name string) time.Duration {
	for _, src := range s.sourceList() {
		if src.Name == name {
			return src.Interval.Duration
		}
	}
	return 5 * time.Minute
}

// classify: failing when no success for 3 intervals (or ever, with
// failures counted), when it cannot start or while its breaker pauses it;
// late when the last cycle failed or partly failed, the data lags 2
// intervals, a cycle did not finish, read nothing, or the last good
// inventory is kept; healthy otherwise. The reason says why, in the
// source's own error where there is one.
func classify(st *SourceStatus, interval time.Duration, now time.Time) (string, string) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	reason := func(s string) string {
		if st.Error != "" {
			return s + ": " + st.Error
		}
		return s
	}
	if st.PausedUntil != nil {
		// No clock time: the server's zone is not the reader's.
		left := max(time.Unix(*st.PausedUntil, 0).Sub(now), time.Minute).Round(time.Minute)
		return "failing", reason(fmt.Sprintf("paused for %s more after failed cycles", shortDur(left)))
	}
	if st.ErrorKind == "config" {
		return "failing", st.Error
	}
	if st.RunningSince != nil {
		return "late", fmt.Sprintf("a cycle has been running for %s (stuck? its deadline is 60%% of %s)", shortDur(now.Sub(time.Unix(*st.RunningSince, 0)).Round(time.Minute)), shortDur(interval))
	}
	switch {
	case st.LastSuccess == nil && st.ErrorKind == "partial":
		return "late", "never complete, " + st.Error
	case st.LastSuccess == nil && (st.Error != "" || st.FailuresHour != nil && *st.FailuresHour > 0):
		return "failing", reason("never succeeded")
	case st.LastSuccess == nil:
		return "unknown", "no pull recorded yet"
	}
	age := now.Sub(time.Unix(*st.LastSuccess, 0))
	ageText := shortDur(age.Round(time.Minute))
	switch {
	case st.ErrorKind == "partial" && st.ErrorAt != nil && now.Sub(time.Unix(*st.ErrorAt, 0)) <= 3*interval:
		// Most of it answers: the numbers flow, some objects are missing.
		return "late", st.Error + "; last complete cycle " + ageText + " ago"
	case age > 3*interval:
		return "failing", reason("no success for " + ageText)
	case st.Error != "":
		return "late", "last cycle failed: " + st.Error + "; last success " + ageText + " ago"
	case st.LagSeconds != nil && time.Duration(*st.LagSeconds*float64(time.Second)) > lagLimit(st, interval):
		return "late", lagWhy(st)
	case st.Progress != nil && *st.Progress < 1:
		return "late", fmt.Sprintf("last cycle finished %.0f%%", *st.Progress*100)
	case st.Objects != nil && *st.Objects == 0 && st.Interval != "on change" && st.Type != "brain" && st.Type != "harvest-exporter":
		return "late", "last cycle read 0 objects (an empty answer?)"
	case len(st.Kept) > 0:
		return "late", "a read shrank, the last good inventory is kept for " + strings.Join(st.Kept, ", ")
	}
	return "healthy", ""
}

// configured reports whether name is a source in the config.
func (s *Server) configured(name string) bool {
	for _, src := range s.sourceList() {
		if src.Name == name {
			return true
		}
	}
	return false
}

// sourceTroubles reads each source's newest cycle error, its data problems
// of the last hour and the objects whose last good inventory is kept.
// Keys are "source/instance". A query that fails leaves its part empty.
func (s *Server) sourceTroubles(ctx context.Context) (map[string]sourceErr, map[string][]SourceProblem, map[string][]string) {
	errs := map[string]sourceErr{}
	problems := map[string][]SourceProblem{}
	kept := map[string][]string{}
	if s.Metrics == nil {
		return errs, problems, kept
	}
	now := time.Now()
	key := func(l map[string]string) string { return l["source"] + "/" + l["instance"] }
	last := func(x Series) (float64, bool) {
		if n := len(x.Points); n > 0 {
			return x.Points[n-1][1], true
		}
		return 0, false
	}
	parallel(
		func() {
			ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, kind, reason, detail, hint) (last_over_time(sanset_source_last_error_timestamp[1h]))", now, now, time.Minute)
			if err != nil {
				return
			}
			for _, x := range ser {
				v, ok := last(x)
				if !ok {
					continue
				}
				if e, have := errs[key(x.Labels)]; !have || v > e.at {
					errs[key(x.Labels)] = sourceErr{at: v, kind: x.Labels["kind"], reason: x.Labels["reason"], detail: x.Labels["detail"], hint: x.Labels["hint"]}
				}
			}
		},
		func() {
			ser, err := s.Metrics.QueryRange(ctx, "sum by (source, instance, kind) (increase(sanset_source_problems_total[1h])) > 0", now, now, time.Minute)
			if err != nil {
				return
			}
			for _, x := range ser {
				if v, ok := last(x); ok && v >= 0.5 {
					k := key(x.Labels)
					problems[k] = append(problems[k], SourceProblem{Kind: x.Labels["kind"], Count: math.Round(v)})
				}
			}
			for k := range problems {
				sort.Slice(problems[k], func(i, j int) bool { return problems[k][i].Count > problems[k][j].Count })
			}
		},
		func() {
			ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, object) (last_over_time(sanset_inventory_kept[20m])) == 1", now, now, time.Minute)
			if err != nil {
				return
			}
			for _, x := range ser {
				if v, ok := last(x); ok && v == 1 {
					k := key(x.Labels)
					kept[k] = append(kept[k], x.Labels["object"])
				}
			}
			for k := range kept {
				sort.Strings(kept[k])
			}
		},
	)
	return errs, problems, kept
}

// SourceList keeps what the API may show of each source: no credentials.
func SourceList(srcs []config.Source) []config.Source {
	out := make([]config.Source, len(srcs))
	for i, s := range srcs {
		out[i] = config.Source{Name: s.Name, Type: s.Type, URL: s.URL, Interval: s.Interval, Budget: config.Budget{MaxSessions: s.Budget.MaxSessions, MaxCallsPerSecond: s.Budget.MaxCallsPerSecond}}
		// The PowerMax telemetry setting (no secret): the Sources telemetry
		// table's Setting column reads it (it said "poll" on every row while
		// the arrays streamed).
		out[i].Unisphere.PerfSource, out[i].Unisphere.PerfSourceArrays = s.Unisphere.PerfSource, maps.Clone(s.Unisphere.PerfSourceArrays)
	}
	return out
}

// shortDur prints 5m instead of 5m0s and 1h2m instead of 1h2m0s.
func shortDur(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// stateWord is the plain state for the Sources page and Home
// (docs/diagnostics.md): a source whose last cycle got only part of the data
// (some arrays, switches' side reads or objects missing) is "half working";
// its numbers are mostly fresh, so it is late (warn), not failing.
func stateWord(st *SourceStatus) string {
	switch {
	case st.Status == "healthy":
		return "working"
	case st.Status == "unknown":
		return "not polled yet"
	case st.Status == "late" && st.ErrorKind == "partial":
		return "half working"
	}
	return st.Status
}

// collectorFallback fills the maps loadSources reads from the metrics store
// with what the collector keeps in memory (GET /status/sources): last
// success, the cycle's error (kind, reason, detail, hint) and the breaker's
// pause. Reports whether the collector answered.
func (s *Server) collectorFallback(ctx context.Context, vals map[string]map[string]float64, errs map[string]sourceErr) bool {
	var now []metrics.SourceNow
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.collectorGet(cctx, "/status/sources", nil, &now); err != nil || len(now) == 0 {
		return false
	}
	for _, name := range []string{"last", "paused"} {
		if vals[name] == nil {
			vals[name] = map[string]float64{}
		}
	}
	for _, n := range now {
		k := n.Source + "/" + n.Instance
		if n.LastSuccess > 0 {
			vals["last"][k] = float64(n.LastSuccess)
		}
		if n.PausedUntil > 0 {
			vals["paused"][k] = float64(n.PausedUntil)
		}
		if n.Kind != "" {
			errs[k] = sourceErr{at: float64(n.At), kind: n.Kind, reason: n.Error, detail: n.Detail, hint: n.Hint}
		}
	}
	return true
}
