package api

// AI audit and guardrails. Every model call SANset makes (Ask, Ask tables,
// change plans, alert drafts, incident titles) is recorded as one AI run:
// feature, user, model, tokens in and out, tool calls, duration and the
// guard result (internal/aiguard: numbers and names in the model's text that
// the data it got does not hold). The last runs are kept in memory per API
// replica for Settings > AI activity; counters go to /metrics:
//
//	sanset_ai_runs_total{feature,outcome}
//	sanset_ai_tokens_total{feature,direction}   direction = in | out
//	sanset_ai_unsupported_total{feature}
//
// The switch api.ai.off turns every model call off (SANset's own answers
// everywhere); api.ai.disabled_features turns single features off.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/aiguard"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

// The features that may call the model (api.ai.disabled_features takes these names).
const (
	FeatAsk            = "ask"             // Ask SANset answers (the agent with tools)
	FeatAskTables      = "ask_tables"      // Ask list and chart questions compiled by the model
	FeatChangePlan     = "change_plan"     // Check a change: the model splits the plan text
	FeatAlertDrafts    = "alert_drafts"    // Alert drafts from a sentence
	FeatIncidentTitles = "incident_titles" // short incident titles
)

// AIFeatures lists every feature with what it does (Settings shows them).
var AIFeatures = []struct{ Key, Label string }{
	{FeatAsk, "Ask SANset answers"},
	{FeatAskTables, "Ask lists and charts"},
	{FeatChangePlan, "Check a change: read the plan"},
	{FeatAlertDrafts, "Alert drafts from a sentence"},
	{FeatIncidentTitles, "Incident titles"},
}

// aiOn says whether feature may call the model now (gateway set, AI not
// switched off, feature not disabled).
func (s *Server) aiOn(feature string) bool {
	s.aiMu.RLock()
	defer s.aiMu.RUnlock()
	if s.AI == nil || s.AI.Model == nil {
		return false
	}
	if c := s.aiConf; c != nil && (c.Off || slices.Contains(c.DisabledFeatures, feature)) {
		return false
	}
	if c := s.aiConf; c != nil && c.TokensPerDay > 0 {
		fg, bg := aiLedger.today()
		if fg+bg >= int64(c.TokensPerDay) {
			return false // today's tokens are spent: SANset's own answers until tomorrow
		}
	}
	return true
}

// aiModelFor is the model for feature, nil when it may not call one.
func (s *Server) aiModelFor(feature string) ModelClient {
	if !s.aiOn(feature) {
		return nil
	}
	return s.aiModel()
}

// ---- tokens, through the context ----

// Usage adds up the tokens of one run's model calls.
type Usage struct{ in, out, calls atomic.Int64 }

type usageKey struct{}

// WithUsage starts counting tokens for the calls made with ctx.
func WithUsage(ctx context.Context) (context.Context, *Usage) {
	u := &Usage{}
	return context.WithValue(ctx, usageKey{}, u), u
}

// AddUsage records one model call's tokens (internal/ai calls it after
// every Messages answer). Without WithUsage it does nothing.
func AddUsage(ctx context.Context, in, out int64) {
	aiLedger.add(isBackground(ctx), in+out)
	if u, ok := ctx.Value(usageKey{}).(*Usage); ok {
		u.in.Add(in)
		u.out.Add(out)
		u.calls.Add(1)
	}
}

type userKey struct{}

// withAIUser names the person a model call runs for (the audit's user).
func withAIUser(ctx context.Context, user string) context.Context {
	return context.WithValue(ctx, userKey{}, user)
}

func aiUserOf(ctx context.Context) string {
	if u, ok := ctx.Value(userKey{}).(string); ok && u != "" {
		return u
	}
	return "sanset"
}

// requestUser is the signed-in user ("anonymous" without sign-in).
func (s *Server) requestUser(r *http.Request) string {
	if s.Auth != nil {
		if ses, ok := s.Auth.Session(r); ok {
			return ses.User
		}
	}
	if s.Settings != nil && s.Settings.Demo {
		return "demo"
	}
	return "anonymous"
}

// ---- the guard ----

// GuardView is the guard's result as the UI shows it.
type GuardView struct {
	Checked     int
	Unsupported []aiguard.Unsupported
}

// guardText checks model-written text against what the model was given,
// counts what is unsupported, and returns nil when nothing was checked.
func (s *Server) guardText(ctx context.Context, feature, text string, evidence []string) *GuardView {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	evidence = append(evidence[:len(evidence):len(evidence)], guardGlossary())
	r := aiguard.CheckWith(text, evidence, aiguard.Options{Known: s.knownName(ctx)})
	if n := len(r.Unsupported); n > 0 {
		metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_ai_unsupported_total{feature=%q}`, feature)).Add(n)
		slog.Info("ai guard: unsupported in model text", "feature", feature, "n", n, "first", r.Unsupported[0].Text)
	}
	if r.Checked == 0 {
		return nil
	}
	return &GuardView{Checked: r.Checked, Unsupported: r.Unsupported}
}

// guardGlossary is what SANset itself defines and the system prompt and
// tool descriptions tell the model: windows of normals and averages, and
// the site's slow limits. A model may quote them without a tool result.
func guardGlossary() string {
	t := lim()
	return fmt.Sprintf("SANset definitions: 4-week normal (28 days), 15-minute average, 5-minute interval, 1 hour, 24 hours, 7 days, 30 days, 90 days, 48 KB. "+
		"Slow: at least %g ms and %gx the normal. Port busy %g%%/%g%%. Front end busy %g%%/%g%%.",
		t.SlowMs, t.SlowRatio, t.PortWarn, t.PortBad, t.FEBusyWarn, t.FEBusyBad)
}

// knownName says whether a name is an object in the topology (exact name).
func (s *Server) knownName(ctx context.Context) func(string) bool {
	if s.Snaps == nil {
		return nil
	}
	return func(n string) bool {
		ref, err := s.Snaps.Acquire()
		if err != nil {
			return false
		}
		defer ref.Release()
		hits, err := ref.Snap.Search(ctx, n, 5)
		if err != nil {
			return false
		}
		for _, h := range hits {
			if strings.EqualFold(h.Name, n) || strings.EqualFold(h.Ref, n) {
				return true
			}
		}
		return false
	}
}

// ---- the audit ----

// AIRun is one recorded use of the model.
type AIRun struct {
	ID        int64
	At        time.Time
	Feature   string
	User      string
	Model     string
	Input     string   // the question, sentence or plan (first 500 bytes)
	Output    string   // what the model wrote that SANset shows (first 2000 bytes)
	Calls     int64    // model calls (tool rounds)
	TokensIn  int64    // input tokens over all calls
	TokensOut int64    // output tokens
	Tools     []string // tool calls, in order
	Ms        int64
	Error     string     `json:",omitempty"`
	Fallback  bool       // SANset answered itself after the model failed
	Guard     *GuardView `json:",omitempty"`
	Replay    string     `json:",omitempty"` // UI link that asks the same again on today's data
}

const aiRunsKept = 300

type aiAudit struct {
	mu   sync.Mutex
	next int64
	runs []AIRun // newest last, at most aiRunsKept
}

var aiLog aiAudit

// aiRec measures one run: start it before the model call, finish after.
type aiRec struct {
	s       *Server
	run     AIRun
	usage   *Usage
	t0      time.Time
	started bool
}

// startAIRun begins a run; ctx carries the token counter from here on.
func (s *Server) startAIRun(ctx context.Context, feature, model, input string) (context.Context, *aiRec) {
	ctx, u := WithUsage(ctx)
	rec := &aiRec{s: s, usage: u, t0: time.Now(), started: true,
		run: AIRun{At: time.Now().UTC(), Feature: feature, User: aiUserOf(ctx), Model: model, Input: cutUTF8(input, 500)}}
	switch feature {
	case FeatAsk, FeatAskTables:
		rec.run.Replay = "/ask?q=" + url.QueryEscape(cutUTF8(input, 500))
	case FeatAlertDrafts:
		rec.run.Replay = "/alerts?sentence=" + url.QueryEscape(cutUTF8(input, 500))
	}
	return ctx, rec
}

// finish records the run.
func (r *aiRec) finish(output string, steps []Step, err error, guard *GuardView) {
	if r == nil || !r.started {
		return
	}
	r.started = false
	run := r.run
	run.Ms = time.Since(r.t0).Milliseconds()
	run.Output = cutUTF8(output, 2000)
	run.Calls, run.TokensIn, run.TokensOut = r.usage.calls.Load(), r.usage.in.Load(), r.usage.out.Load()
	for _, st := range steps {
		run.Tools = append(run.Tools, st.Tool)
	}
	if run.Tools == nil {
		run.Tools = []string{}
	}
	if err != nil {
		run.Error = shortErr(err)
	}
	run.Guard = guard
	recordAIRun(run)
}

func recordAIRun(run AIRun) {
	outcome := "ok"
	switch {
	case run.Error != "":
		outcome = "error"
	case run.Guard != nil && len(run.Guard.Unsupported) > 0:
		outcome = "unsupported"
	}
	metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_ai_runs_total{feature=%q,outcome=%q}`, run.Feature, outcome)).Inc()
	if run.TokensIn > 0 {
		metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_ai_tokens_total{feature=%q,direction="in"}`, run.Feature)).Add(int(run.TokensIn))
	}
	if run.TokensOut > 0 {
		metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_ai_tokens_total{feature=%q,direction="out"}`, run.Feature)).Add(int(run.TokensOut))
	}
	unsup := 0
	if run.Guard != nil {
		unsup = len(run.Guard.Unsupported)
	}
	slog.Info("ai run", "feature", run.Feature, "user", run.User, "model", run.Model, "ms", run.Ms, "calls", run.Calls,
		"tokens_in", run.TokensIn, "tokens_out", run.TokensOut, "tools", len(run.Tools), "unsupported", unsup, "err", run.Error)
	aiLog.mu.Lock()
	aiLog.next++
	run.ID = aiLog.next
	aiLog.runs = append(aiLog.runs, run)
	if len(aiLog.runs) > aiRunsKept {
		aiLog.runs = slices.Clone(aiLog.runs[len(aiLog.runs)-aiRunsKept:])
	}
	aiLog.mu.Unlock()
}

// aiRuns: newest first, optionally one feature.
func aiRuns(feature string, limit int) []AIRun {
	aiLog.mu.Lock()
	defer aiLog.mu.Unlock()
	out := []AIRun{}
	for i := len(aiLog.runs) - 1; i >= 0 && len(out) < limit; i-- {
		if feature == "" || aiLog.runs[i].Feature == feature {
			out = append(out, aiLog.runs[i])
		}
	}
	return out
}

// RecentAIRuns are the newest recorded AI runs of this process (ai-eval reads tokens from them).
func RecentAIRuns(feature string, limit int) []AIRun { return aiRuns(feature, limit) }

// aiAdmin: only those who may change settings see what others asked.
func (s *Server) aiAdmin(r *http.Request) bool {
	if s.Settings != nil {
		can, _, _ := s.canEditSettings(r)
		return can
	}
	if s.Auth != nil {
		ses, ok := s.Auth.Session(r)
		return ok && ses.Admin
	}
	return true // no sign-in at all (dev)
}

type aiActivityResp struct {
	On       bool     // a model is set up and AI is not switched off
	Model    string   // the gateway's model name
	Off      bool     // api.ai.off
	Disabled []string // api.ai.disabled_features
	Features []struct{ Key, Label string }
	Runs     []AIRun
	Totals   map[string]aiTotals // per feature, over the runs kept
	Replica  string              // runs are kept per API replica
}

type aiTotals struct {
	Runs, Errors, Unsupported int
	TokensIn, TokensOut       int64
	AvgMs                     int64
}

func (s *Server) aiActivity(w http.ResponseWriter, r *http.Request) {
	if !s.aiAdmin(r) {
		writeErr(w, http.StatusForbidden, fmt.Errorf("only SANset admins see AI activity"))
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > aiRunsKept {
		limit = 100
	}
	out := aiActivityResp{Model: "", Features: AIFeatures, Totals: map[string]aiTotals{}, Disabled: []string{}}
	s.aiMu.RLock()
	c := s.aiConf
	if s.AI != nil && s.AI.Model != nil {
		out.Model = s.AI.Model.Name()
	}
	if c != nil {
		out.Off = c.Off
		out.Disabled = append(out.Disabled, c.DisabledFeatures...)
	}
	s.aiMu.RUnlock()
	out.On = out.Model != "" && !out.Off
	out.Runs = aiRuns(r.URL.Query().Get("feature"), limit)
	var sum = map[string]int64{}
	for _, run := range aiRuns("", aiRunsKept) {
		t := out.Totals[run.Feature]
		t.Runs++
		if run.Error != "" {
			t.Errors++
		}
		if run.Guard != nil {
			t.Unsupported += len(run.Guard.Unsupported)
		}
		t.TokensIn += run.TokensIn
		t.TokensOut += run.TokensOut
		sum[run.Feature] += run.Ms
		t.AvgMs = sum[run.Feature] / int64(t.Runs)
		out.Totals[run.Feature] = t
	}
	out.Replica, _ = os.Hostname()
	writeJSON(w, out)
}

// sameGateway: a and b reach the same model the same way (the switches aside).
func sameGateway(a, b config.AI) bool {
	return a.BaseURL == b.BaseURL && a.KeyFile == b.KeyFile && a.KeyHeader == b.KeyHeader && a.Model == b.Model && a.Background.Model == b.Background.Model &&
		a.CAFile == b.CAFile && a.InsecureSkipVerify == b.InsecureSkipVerify
}
