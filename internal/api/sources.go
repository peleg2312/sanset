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
	// Why the last cycle failed, from the collector (GET /sources/errors):
	// the error, when, since when it fails, and what to fix (Hint). Partial:
	// the last cycle brought data but not all of it.
	LastError    string `json:",omitempty"`
	LastErrorAt  *int64 `json:",omitempty"`
	FailingSince *int64 `json:",omitempty"`
	Partial      bool   `json:",omitempty"`
	Hint         string `json:",omitempty"`
	// Paused: disabled in the config or Settings; SANset does not poll it.
	Paused bool `json:",omitempty"`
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
		s.withoutMetrics(ctx, resp, "no metrics store configured (api.vmauth_url): pull numbers not read")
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
	drift := s.driftCached(ctx)
	srcErrs := s.sourceErrors(ctx)
	if len(errs) == len(pullSeries) {
		resp.Error = uniqueErrors(errs)
		s.withoutMetrics(ctx, resp, "pull numbers not readable: the metrics store does not answer", srcErrs)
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
		if e, ok := srcErrs[k]; ok {
			applySourceError(st, e)
		}
		interval := s.sourceInterval(st.Name)
		if st.Interval == "on change" {
			interval = 8 * time.Hour // rebuilds only when exports change: failing after a day of silence
		}
		st.Status, st.Why = classify(st, interval, now)
	}
	sort.SliceStable(resp.Sources, func(i, j int) bool {
		return statusRank[resp.Sources[i].Status] < statusRank[resp.Sources[j].Status]
	})
	resp.Sources = append(resp.Sources, s.pausedRows()...)
	return resp
}

// withoutMetrics fills what is known without the metrics store: the
// collector's last errors (it answers even when VictoriaMetrics does not) and
// the paused sources. Status stays "unknown" unless the collector says the
// source fails.
func (s *Server) withoutMetrics(ctx context.Context, resp *sourcesResp, why string, errs ...map[string]collectorSourceError) {
	var srcErrs map[string]collectorSourceError
	if len(errs) > 0 {
		srcErrs = errs[0]
	} else {
		srcErrs = s.sourceErrors(ctx)
	}
	for i := range resp.Sources {
		st := &resp.Sources[i]
		st.Status, st.Why = "unknown", why
		if e, ok := srcErrs[st.Type+"/"+st.Name]; ok {
			applySourceError(st, e)
			if !e.Partial {
				st.Status, st.Why = "failing", "last cycle failed"
			}
		}
	}
	resp.Sources = append(resp.Sources, s.pausedRows()...)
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

// pausedRows: one row per disabled source, last in the list.
func (s *Server) pausedRows() []SourceStatus {
	var out []SourceStatus
	for _, src := range s.pausedList() {
		out = append(out, SourceStatus{Name: src.Name, Type: src.Type, URL: src.URL, Interval: shortDur(src.Interval.Duration),
			Status: "paused", Why: "paused in Settings (disabled): not polled, its numbers are not collected", Paused: true,
			MaxSessions: src.Budget.MaxSessions, MaxCallsPerSecond: src.Budget.MaxCallsPerSecond})
	}
	return out
}

var statusRank = map[string]int{"failing": 0, "late": 1, "unknown": 2, "healthy": 3, "paused": 4}

// SetSources swaps the source list after a config reload.
func (s *Server) SetSources(srcs []config.Source) {
	s.srcMu.Lock()
	s.Sources = SourceList(srcs)
	s.srcMu.Unlock()
}

// setPaused keeps the disabled sources, so the Sources page lists them as
// paused instead of leaving them out (a source paused in Settings vanished,
// and its arrays' missing numbers had no explanation anywhere).
func (s *Server) setPaused(all []config.Source) {
	var p []config.Source
	for _, src := range all {
		if src.Disabled {
			p = append(p, src)
		}
	}
	p = SourceList(p)
	s.srcMu.Lock()
	s.PausedSources = p
	s.srcMu.Unlock()
}

func (s *Server) pausedList() []config.Source {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	return s.PausedSources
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
	s.setPaused(c.Sources)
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
	case st.Partial:
		return "late", "last cycle got only part of the data"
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
