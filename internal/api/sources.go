package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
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
	// (docs/diagnostics.md). Status keeps its four values for filters.
	State string
	// Problem: why the last cycle failed, from sanset_source_problem
	// (an httpx.Diagnose class), its plain Reason, what to check (Hint),
	// the host called and when (ProblemAt, unix seconds). Empty once a
	// good cycle came after it.
	Problem   string `json:",omitempty"`
	Reason    string `json:",omitempty"`
	Hint      string `json:",omitempty"`
	ProblemAt *int64 `json:",omitempty"`
	// LastAnswer: the last cycle that brought data back, also in part
	// (unix seconds). A half-working source has no LastSuccess while
	// most of its numbers are fresh.
	LastAnswer *int64 `json:",omitempty"`
}

// sourceProblem is the newest sanset_source_problem series of a source.
type sourceProblem struct {
	class, host string
	partial     bool
	at          int64
}

type sourcesResp struct {
	Sources []SourceStatus
	Metrics bool   // false: no metrics store, only the configured list
	Error   string // metrics store unreachable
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
	problems := map[string]sourceProblem{}
	if ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, class, host, partial) (last_over_time(sanset_source_problem[1h]))", now, now, time.Minute); err == nil {
		for _, x := range ser {
			if n := len(x.Points); n > 0 {
				k := x.Labels["source"] + "/" + x.Labels["instance"]
				p := sourceProblem{class: x.Labels["class"], host: x.Labels["host"], partial: x.Labels["partial"] == "1", at: int64(x.Points[n-1][1])}
				if p.at > problems[k].at {
					problems[k] = p
				}
			}
		}
	}
	drift := s.driftCached(ctx)
	if len(errs) == len(pullSeries) {
		resp.Error = errors.Join(errs...).Error()
		return resp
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
		if st.Interval == "on change" {
			interval = 8 * time.Hour // rebuilds only when exports change: failing after a day of silence
		}
		st.Status, st.Why = classify(st, interval, now)
		var pp *sourceProblem
		if p, ok := problems[k]; ok {
			pp = &p
		}
		explainStatus(st, pp, interval, now)
	}
	for _, src := range s.pausedList() {
		resp.Sources = append(resp.Sources, SourceStatus{Name: src.Name, Type: src.Type, URL: src.URL, Interval: shortDur(src.Interval.Duration),
			Status: "paused", State: "paused", Why: "paused in Settings: not polled"})
	}
	sort.SliceStable(resp.Sources, func(i, j int) bool {
		return statusRank[resp.Sources[i].Status] < statusRank[resp.Sources[j].Status]
	})
	return resp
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
	switch {
	case age > 3*interval:
		return "failing", "no success for " + shortDur(age.Round(time.Minute))
	case st.LagSeconds != nil && time.Duration(*st.LagSeconds*float64(time.Second)) > 2*interval:
		return "late", fmt.Sprintf("newest data is %s old", (time.Duration(*st.LagSeconds) * time.Second).Round(time.Minute))
	case st.Progress != nil && *st.Progress < 1:
		return "late", fmt.Sprintf("last cycle finished %.0f%%", *st.Progress*100)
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

// explainStatus adds the reason of the last failed cycle and the plain
// state word. A problem older than the last success is over. A partial
// failure within 3 intervals is "half working": the source answers, some
// arrays, categories or objects did not come back; its numbers are mostly
// fresh, so it is late (warn), not failing.
func explainStatus(st *SourceStatus, p *sourceProblem, interval time.Duration, now time.Time) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	if p != nil && (st.LastSuccess == nil || p.at > *st.LastSuccess) {
		st.Problem = p.class
		what, _ := httpx.ClassText(p.class)
		st.Reason = what
		if p.host != "" {
			st.Reason += " (" + p.host + ")"
		}
		st.Hint = httpx.SourceHint(st.Type, p.class)
		at := p.at
		st.ProblemAt = &at
		recent := now.Sub(time.Unix(p.at, 0)) <= 3*interval
		switch {
		case p.partial && recent:
			st.Status, st.State = "late", "half working"
			st.Why = "half working: " + what
			la := p.at
			st.LastAnswer = &la
		case st.Status == "failing" || st.Status == "unknown":
			st.Status, st.State = "failing", "failing"
			if st.LastSuccess == nil {
				st.Why = "never succeeded: " + what
			} else {
				st.Why = what + "; " + st.Why
			}
		default:
			st.Status, st.State = "late", "late"
			st.Why = "last cycle failed: " + what
		}
	}
	if st.LastAnswer == nil && st.LastSuccess != nil {
		la := *st.LastSuccess
		st.LastAnswer = &la
	}
	if st.State != "" {
		return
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
