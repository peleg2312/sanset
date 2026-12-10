package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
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
	// Problem: why the last cycle failed or what it missed, from the
	// collector (sanset_source_problem_info): "login refused (HTTP 401)...",
	// "3 of 200 ports missing", "inventory 3h05m old (...)". Empty when fine.
	Problem string `json:",omitempty"`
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
	// (docs/diagnostics.md). Status keeps its four values for filters.
	State string
	// ProblemKind: the failure kind of the last failed cycle
	// (sanset_source_failure_timestamp, an httpx.Explain kind), its plain
	// Reason, the source's own hint (Hint) and when (ProblemAt, unix
	// seconds). Empty once a good cycle came after it. (Problem above is the
	// collector's own words.) Paused: disabled in the config or Settings;
	// SANset does not poll it.
	Paused      bool   `json:",omitempty"`
	ProblemKind string `json:",omitempty"`
	Reason      string `json:",omitempty"`
	Hint        string `json:",omitempty"`
	ProblemAt   *int64 `json:",omitempty"`
	// LastError: why the newest cycle failed or partly failed, in words
	// (sanset_source_error_info), when it is newer than the last success or
	// the source is failing. LastErrorAt: that cycle (unix seconds).
	// Problems: data problems in the last hour by kind
	// (sanset_source_problems_total: answer repaired, last good kept ...).
	LastError   string         `json:",omitempty"`
	LastErrorAt *int64         `json:",omitempty"`
	Problems    map[string]int `json:",omitempty"`
	// CircuitOpen: the collector's circuit breaker stopped polling this
	// source after repeated failures; CircuitUntil (unix seconds) is when it
	// tries again. Its pull numbers stay at the last failure meanwhile.
	CircuitOpen  bool   `json:",omitempty"`
	CircuitUntil *int64 `json:",omitempty"`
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
	"partial":  "sanset_pull_partial",        // 1: the last cycle got only part of the data
	"circuit":  "sanset_source_circuit_open", // 1: the circuit breaker is open, cycles are skipped
	"circuitt": "sanset_source_circuit_until_timestamp",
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
			versions[x.Labels["source"]+"/"+x.Labels["instance"]] = x.Labels["version"]
		}
	}
	notes := s.sourceNotes(ctx, now) // half-working or stopped (NetApp clusters through Harvest): source_notes.go
	reasons := map[string]string{}
	// Instant: the collector drops the series when the problem clears.
	if ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, reason) (sanset_source_problem_info)", now, now, time.Minute); err == nil {
		for _, x := range ser {
			reasons[x.Labels["source"]+"/"+x.Labels["instance"]] = x.Labels["reason"]
		}
	}
	lastErr := s.sourceErrors(ctx, now)
	problems := s.sourceProblemCounts(ctx, now)
	drift := s.driftCached(ctx)
	fails := s.failureKinds(ctx, now)
	resp.WriteProblem = s.writeProblem(ctx, now)
	probs := s.sourceProblems(ctx, now)
	if len(errs) == len(pullSeries) {
		resp.Error = uniqueErrors(errs)
		// The metrics store does not answer: the collector still knows each
		// source's last cycle in memory. Rows are built from that through the
		// same code below; without it they stay "not readable".
		if !s.collectorFallback(ctx, vals, reasons, lastErr, fails) {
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
	for _, k := range extra {
		typ, name, _ := strings.Cut(k, "/")
		resp.Sources = append(resp.Sources, SourceStatus{Name: name, Type: typ, Interval: "on change"})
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
		st.Problem = reasons[k]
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
		if e, ok := lastErr[k]; ok {
			st.LastError, st.LastErrorAt = e.reason, &e.at
		}
		st.Problems = problems[k]
		if v := get("circuit"); v != nil && *v == 1 {
			st.CircuitOpen = true
			if u := get("circuitt"); u != nil && *u > float64(now.Unix()) {
				t := int64(*u)
				st.CircuitUntil = &t
			} else {
				st.CircuitOpen = false // an old series: the cool-down has passed
			}
		}
		interval := s.sourceInterval(st.Name)
		if st.Interval == "on change" {
			interval = 8 * time.Hour // rebuilds only when exports change: failing after a day of silence
		}
		if st.Type == "harvest" { // NetApp clusters through Harvest: read hourly (collector ontap_health.go)
			st.Interval, interval = "1h", time.Hour
		}
		st.Status, st.Why = classify(st, interval, now)
		why := st.Why
		partial := get("partial")
		explainStatus(st, fails[k], partial != nil && *partial == 1)
		switch {
		case st.Problem != "":
			// The collector's own reason (sanset_source_problem_info) is
			// already in Why: the cycle error would say it a second time.
			st.LastError, st.LastErrorAt = "", nil
		case st.Why == why:
			st.Why = withReason(st) // no reason from the collector: the cycle error's
		}
		st.Status, st.Why = withNote(st.Status, st.Why, notes[k])
		st.Status, st.Why = withProblems(st.Status, st.Why, probs[k])
		if st.State == "working" && st.Status != "healthy" {
			st.State = st.Status
		}
		if st.State == "partial" {
			st.State = "half working"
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

func init() { statusRank["partial"] = 2 } // data flows with a part missing (Problem)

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
	s.SetCheckIgnores(c.API.CheckIgnores)
	s.SetTriage(c.API.Triage)
	s.srcMu.Lock()
	s.OwnCertFile = c.API.TLS.CertFile
	s.srcMu.Unlock()
	s.SetExpiries(c.API.Expiries)
	s.SetGoldenRules(c.API.GoldenRules)
	SetThresholds(c.API.Thresholds)
	SetStaleAfter(c.API.StaleAfter)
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
// failures counted), late when the data lags 2 intervals or a cycle did not
// finish, healthy otherwise.
func classify(st *SourceStatus, interval time.Duration, now time.Time) (string, string) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	switch {
	case st.LastSuccess == nil && st.FailuresHour != nil && *st.FailuresHour > 0:
		return "failing", "never succeeded"
	case st.LastSuccess == nil:
		return "unknown", "no pull recorded yet"
	}
	age := now.Sub(time.Unix(*st.LastSuccess, 0))
	because := ""
	if st.Problem != "" {
		because = ": " + st.Problem
	}
	switch {
	case age > 3*interval:
		return "failing", "no success for " + shortDur(age.Round(time.Minute)) + because
	case st.LagSeconds != nil && time.Duration(*st.LagSeconds*float64(time.Second)) > 2*interval:
		return "late", fmt.Sprintf("newest data is %s old", shortDur((time.Duration(*st.LagSeconds) * time.Second).Round(time.Minute)))
	case st.Progress != nil && *st.Progress < 1 && st.Problem != "":
		// Data flows, some of it is missing: say what (a switch with 3 ports
		// silent, a refused command), not only a percentage.
		return "partial", fmt.Sprintf("last cycle got %.0f%%: %s", *st.Progress*100, st.Problem)
	case st.Progress != nil && *st.Progress < 1:
		return "late", fmt.Sprintf("last cycle finished %.0f%%", *st.Progress*100)
	case st.Problem != "":
		// Succeeding, with a part missing or old (zones not read, inventory
		// kept from 3 h ago, optics refused): not "healthy" with no word.
		return "partial", st.Problem
	}
	return "healthy", ""
}

// SourceList keeps what the API may show of each source: no credentials.
func SourceList(srcs []config.Source) []config.Source {
	out := make([]config.Source, len(srcs))
	for i, s := range srcs {
		out[i] = config.Source{Name: s.Name, Type: s.Type, URL: s.URL, Interval: s.Interval, Budget: config.Budget{MaxSessions: s.Budget.MaxSessions, MaxCallsPerSecond: s.Budget.MaxCallsPerSecond}}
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

// explainStatus adds why the last failed cycle failed (the httpx kind the
// collector recorded, its plain reason and the source's own hint) and the
// plain state word. A failure older than the last success is over, except
// for a partial cycle: it records its success and its failure together.
// A partial cycle is "half working": the source answers, some arrays,
// categories or objects did not come back; its numbers are mostly fresh,
// so it is late (warn), not failing (docs/diagnostics.md).
func explainStatus(st *SourceStatus, f failureKind, partial bool) {
	current := f.Kind != "" && f.Kind != httpx.KindOther &&
		(st.LastSuccess == nil || f.At > float64(*st.LastSuccess) || partial && f.At >= float64(*st.LastSuccess)-60)
	if current {
		st.ProblemKind = f.Kind
		st.Reason = httpx.KindText(f.Kind)
		st.Hint = httpx.SourceHint(st.Type, f.Kind)
		at := int64(f.At)
		st.ProblemAt = &at
	}
	switch {
	case partial && st.Status != "failing" && st.Status != "partial":
		st.Status, st.State = "late", "half working"
		st.Why = "half working: the last cycle got only part of the data"
		if st.Reason != "" {
			st.Why += ": " + st.Reason
		}
		return
	case current && st.Status != "healthy":
		if st.Why == "" {
			st.Why = st.Reason
		} else {
			st.Why += ": " + st.Reason
		}
	}
	switch st.Status {
	case "healthy":
		st.State = "working"
	case "unknown":
		st.State = "not polled yet"
	default:
		st.State = st.Status
	}
}

type srcErr struct {
	reason string
	at     int64
}

// sourceErrors reads the newest failure reason per source/instance
// (sanset_source_error_info, value = time of the failed cycle; 0 once a
// cycle went well).
func (s *Server) sourceErrors(ctx context.Context, now time.Time) map[string]srcErr {
	out := map[string]srcErr{}
	ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, reason) (last_over_time(sanset_source_error_info[1d]))", now, now, time.Minute)
	if err != nil {
		return out
	}
	for _, x := range ser {
		n := len(x.Points)
		if n == 0 || x.Points[n-1][1] <= 0 {
			continue
		}
		k := x.Labels["source"] + "/" + x.Labels["instance"]
		at := int64(x.Points[n-1][1])
		if cur, ok := out[k]; !ok || at > cur.at {
			out[k] = srcErr{reason: x.Labels["reason"], at: at}
		}
	}
	return out
}

// sourceProblemCounts counts data problems of the last hour per source/instance and kind.
func (s *Server) sourceProblemCounts(ctx context.Context, now time.Time) map[string]map[string]int {
	out := map[string]map[string]int{}
	ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, kind) (increase(sanset_source_problems_total[1h]))", now, now, time.Minute)
	if err != nil {
		return out
	}
	for _, x := range ser {
		n := len(x.Points)
		if n == 0 || x.Points[n-1][1] < 0.5 {
			continue
		}
		k := x.Labels["source"] + "/" + x.Labels["instance"]
		if out[k] == nil {
			out[k] = map[string]int{}
		}
		out[k][x.Labels["kind"]] = int(x.Points[n-1][1] + 0.5)
	}
	return out
}

// withReason keeps the failure reason only while it is news (newer than the
// last success, or the source is failing) and adds it to Why for a failing
// or late source, so "no success for 20m" says why.
func withReason(st *SourceStatus) string {
	if st.LastError == "" || st.LastErrorAt == nil {
		return st.Why
	}
	if st.LastSuccess != nil && *st.LastErrorAt < *st.LastSuccess && st.Status != "failing" {
		st.LastError, st.LastErrorAt = "", nil // fixed since
		return st.Why
	}
	if st.Status == "failing" || st.Status == "late" {
		if st.Why == "" {
			return st.LastError
		}
		return st.Why + ": " + st.LastError
	}
	return st.Why
}

// collectorFallback fills the maps loadSources reads from the metrics store
// with what the collector keeps in memory (GET /status/sources): last
// success, the cycle's reason, failure kind, partial, circuit state. The
// reason text stays one mechanism: the kind is an httpx.Explain kind and the
// words come from httpx. Reports whether the collector answered.
func (s *Server) collectorFallback(ctx context.Context, vals map[string]map[string]float64, reasons map[string]string, lastErr map[string]srcErr, fails map[string]failureKind) bool {
	var now []metrics.SourceNow
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.collectorGet(cctx, "/status/sources", nil, &now); err != nil || len(now) == 0 {
		return false
	}
	for _, name := range []string{"last", "partial", "circuit", "circuitt"} {
		if vals[name] == nil {
			vals[name] = map[string]float64{}
		}
	}
	for _, n := range now {
		k := n.Source + "/" + n.Instance
		if n.LastSuccess > 0 {
			vals["last"][k] = float64(n.LastSuccess)
		}
		if n.Partial {
			vals["partial"][k] = 1
		}
		if n.CircuitOpen {
			vals["circuit"][k] = 1
			vals["circuitt"][k] = float64(n.CircuitUntil)
		}
		if n.Problem != "" {
			reasons[k] = n.Problem
		}
		if n.Error != "" {
			lastErr[k] = srcErr{reason: n.Error, at: n.At}
		}
		if n.Kind != "" {
			fails[k] = failureKind{Kind: n.Kind, At: float64(n.At)}
		}
	}
	return true
}
