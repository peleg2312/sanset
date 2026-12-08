package aieval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/aiguard"
	"github.com/peleg2312/sanset/internal/api"
)

// answer mirrors Ask SANset's JSON answer (internal/api/ai.go askResp).
type answer struct {
	Answer string
	Steps  []apiStep
	By     string
	Note   string
	Table  *struct {
		List   string
		Params map[string]string
	}
	Chart *struct{ Query string }
	Guard *struct {
		Checked     int
		Unsupported []aiguard.Unsupported
	}
}

// Result is one scenario's score.
type Result struct {
	ID, Question string
	Pass         bool
	Fail         []string `json:",omitempty"` // what was wrong, in words
	// Each check: ok | miss | - (not asked) | estate (the demo no longer plants it)
	Cause, Table, Tools, Answer string
	Unsupported                 []aiguard.Unsupported `json:",omitempty"`
	ToolCalls                   int
	Ms                          int64
	TokensIn, TokensOut         int64
	By                          string // who answered: the model, or "sanset" (fallback or no model)
	Note                        string `json:",omitempty"`
	Text                        string // the answer
}

// Report is one model's run over the suite.
type Report struct {
	Model   string
	At      time.Time
	Results []Result
	Summary Summary
}

// Summary adds up a report.
type Summary struct {
	Pass, Total                  int
	CauseOK, CauseN              int
	TableOK, TableN              int
	Unsupported                  int // guard violations over all answers
	Fallbacks                    int // answers SANset gave because the model failed
	AvgTools                     float64
	AvgMs, P95Ms                 int64
	TokensIn, TokensOut          int64
}

// Run asks every scenario through h (SANset's API answering with the model
// named model) and scores the answers. Scenarios run one at a time, so the
// latency is the model's and the gateway sees one question at a time.
func Run(ctx context.Context, env *Env, h http.Handler, model string, s *Suite, progress func(Result)) Report {
	rep := Report{Model: model, At: time.Now().UTC()}
	for _, sc := range s.Scenarios {
		if ctx.Err() != nil {
			break
		}
		r := runOne(ctx, env, h, model, sc)
		rep.Results = append(rep.Results, r)
		if progress != nil {
			progress(r)
		}
	}
	rep.Summary = summarize(rep.Results)
	return rep
}

func runOne(ctx context.Context, env *Env, h http.Handler, model string, sc Scenario) Result {
	r := Result{ID: sc.ID, Question: sc.Question, Cause: "-", Table: "-", Tools: "-", Answer: "-"}
	body, _ := json.Marshal(map[string]any{"Question": sc.Question})
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/ai/ask", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	t0 := time.Now()
	h.ServeHTTP(rec, req)
	r.Ms = time.Since(t0).Milliseconds()
	if rec.Code != 200 {
		b, _ := io.ReadAll(rec.Body)
		r.Fail = append(r.Fail, fmt.Sprintf("HTTP %d: %s", rec.Code, strings.TrimSpace(string(b))))
		return r
	}
	var a answer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		r.Fail = append(r.Fail, "answer is not JSON: "+err.Error())
		return r
	}
	for _, run := range api.RecentAIRuns("", 20) { // tokens from the audit: the newest run of this question
		if run.Input == sc.Question {
			r.TokensIn, r.TokensOut = run.TokensIn, run.TokensOut
			break
		}
	}
	r.Fail = score(env, sc.Expect, &a, &r)
	r.Pass = len(r.Fail) == 0
	return r
}

// score fills r's checks and returns what failed.
func score(env *Env, x Expect, a *answer, r *Result) []string {
	var fail []string
	r.By, r.Note, r.Text, r.ToolCalls = a.By, a.Note, a.Answer, len(a.Steps)
	if a.Guard != nil {
		r.Unsupported = a.Guard.Unsupported
	}
	lower := strings.ToLower(a.Answer)
	if x.Cause != "" {
		switch planted := env.planted(x.VM); {
		case planted != x.Cause:
			r.Cause = "estate"
			fail = append(fail, fmt.Sprintf("the demo plants %q on %s, not %q: fix the scenario", planted, x.VM, x.Cause))
		case mentionsCause(lower, x.Cause):
			r.Cause = "ok"
		default:
			r.Cause = "miss"
			fail = append(fail, "answer does not name the cause "+x.Cause)
		}
	}
	if x.Table != nil {
		switch {
		case a.Table == nil:
			r.Table = "miss"
			fail = append(fail, "no table")
		case a.Table.List != x.Table.List || !maps.Equal(a.Table.Params, nonNil(x.Table.Filters)):
			r.Table = "miss"
			fail = append(fail, fmt.Sprintf("table %s %s, want %s %s", a.Table.List, query(a.Table.Params), x.Table.List, query(x.Table.Filters)))
		default:
			r.Table = "ok"
		}
	}
	if x.Chart {
		if a.Chart == nil {
			r.Table = "miss"
			fail = append(fail, "no chart")
		} else {
			r.Table = "ok"
		}
	}
	called := map[string]bool{}
	for _, s := range a.Steps {
		called[s.Tool] = true
	}
	if len(x.Tools) > 0 || len(x.AnyTool) > 0 || x.MaxTools > 0 {
		r.Tools = "ok"
		for _, t := range x.Tools {
			if !called[t] {
				r.Tools = "miss"
				fail = append(fail, "did not call "+t)
			}
		}
		if len(x.AnyTool) > 0 && !slices.ContainsFunc(x.AnyTool, func(t string) bool { return called[t] }) {
			r.Tools = "miss"
			fail = append(fail, "called none of "+strings.Join(x.AnyTool, ", "))
		}
		if x.MaxTools > 0 && len(a.Steps) > x.MaxTools {
			r.Tools = "miss"
			fail = append(fail, fmt.Sprintf("%d tool calls, at most %d", len(a.Steps), x.MaxTools))
		}
	}
	if len(x.AnswerHas) > 0 {
		r.Answer = "ok"
		for _, w := range x.AnswerHas {
			if !slices.ContainsFunc(strings.Split(w, "|"), func(alt string) bool { return strings.Contains(lower, strings.ToLower(alt)) }) {
				r.Answer = "miss"
				fail = append(fail, fmt.Sprintf("answer lacks %q", w))
			}
		}
	}
	if n := len(r.Unsupported); n > x.MaxUnsupported {
		var t []string
		for _, u := range r.Unsupported {
			t = append(t, u.Text)
		}
		fail = append(fail, fmt.Sprintf("%d not found in the data: %s", n, strings.Join(t, ", ")))
	}
	return fail
}

func (e *Env) planted(vm string) string {
	if e == nil {
		return ""
	}
	return e.Planted(vm)
}

// causeWords: words that name a cause in prose, for answers that explain
// it instead of quoting the code (from the diagnosis titles).
var causeWords = map[string][]string{
	"clean":            {"healthy", "looks fine", "not slow", "no hop", "clean"},
	"pmax-fe-director": {"front end", "front-end", "director"},
	"pmax-io-limit":    {"i/o limit", "io limit", "host i/o limit"},
	"host-guest":       {"inside the host", "guest"},
	"pmax-pool":        {"back end", "back-end"},
	"fab-crc":          {"crc", "bit error", "optic", "cable"},
	"host-psp-not-rr":  {"round robin", "one path", "mru"},
	"pf-rebuild":       {"rebuild"},
	"na-throttle":      {"throttle"},
	"na-indirect":      {"indirect", "does not own", "alua"},
	"fab-slow-drain-host": {"slow drain"},
	"pmax-write-pending":  {"write pending", "write-pending"},
}

// mentionsCause: the code itself, or every word group of the cause's prose.
func mentionsCause(lower, cause string) bool {
	if strings.Contains(lower, cause) {
		return true
	}
	return slices.ContainsFunc(causeWords[cause], func(w string) bool { return strings.Contains(lower, w) })
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func query(m map[string]string) string {
	v := url.Values{}
	for k, x := range m {
		v.Set(k, x)
	}
	return "?" + v.Encode()
}

func summarize(rs []Result) Summary {
	var s Summary
	var ms []int64
	tools := 0
	for _, r := range rs {
		s.Total++
		if r.Pass {
			s.Pass++
		}
		switch r.Cause {
		case "ok":
			s.CauseOK++
			s.CauseN++
		case "miss":
			s.CauseN++
		}
		switch r.Table {
		case "ok":
			s.TableOK++
			s.TableN++
		case "miss":
			s.TableN++
		}
		s.Unsupported += len(r.Unsupported)
		if strings.Contains(r.Note, "did not answer") {
			s.Fallbacks++
		}
		tools += r.ToolCalls
		ms = append(ms, r.Ms)
		s.TokensIn += r.TokensIn
		s.TokensOut += r.TokensOut
	}
	if s.Total > 0 {
		s.AvgTools = float64(tools) / float64(s.Total)
		var sum int64
		for _, m := range ms {
			sum += m
		}
		s.AvgMs = sum / int64(s.Total)
		sort.Slice(ms, func(i, j int) bool { return ms[i] < ms[j] })
		s.P95Ms = ms[min(len(ms)-1, (len(ms)*95+99)/100-1)]
	}
	return s
}

// Scorecard writes one or more reports as a text table; with two or more,
// side by side per scenario.
func Scorecard(w io.Writer, reps []Report) {
	if len(reps) == 0 {
		return
	}
	fmt.Fprintf(w, "%-24s", "scenario")
	for _, r := range reps {
		fmt.Fprintf(w, " | %-34s", cut(r.Model, 34))
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%-24s", "")
	for range reps {
		fmt.Fprintf(w, " | %-34s", "pass cause table unsup tools    ms")
	}
	fmt.Fprintln(w)
	for i, sc := range reps[0].Results {
		fmt.Fprintf(w, "%-24s", cut(sc.ID, 24))
		for _, rep := range reps {
			if i >= len(rep.Results) {
				fmt.Fprintf(w, " | %-34s", "")
				continue
			}
			r := rep.Results[i]
			p := "FAIL"
			if r.Pass {
				p = "ok"
			}
			fmt.Fprintf(w, " | %-4s %-5s %-5s %5d %5d %5d", p, r.Cause, r.Table, len(r.Unsupported), r.ToolCalls, r.Ms)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w)
	for _, rep := range reps {
		s := rep.Summary
		fmt.Fprintf(w, "%s: %d/%d pass, causes %d/%d, tables %d/%d, %d not found in the data, %d fallbacks, %.1f tools/answer, avg %d ms, p95 %d ms, tokens %d in / %d out\n",
			rep.Model, s.Pass, s.Total, s.CauseOK, s.CauseN, s.TableOK, s.TableN, s.Unsupported, s.Fallbacks, s.AvgTools, s.AvgMs, s.P95Ms, s.TokensIn, s.TokensOut)
		for _, r := range rep.Results {
			if !r.Pass {
				fmt.Fprintf(w, "  %s: %s\n", r.ID, strings.Join(r.Fail, "; "))
			}
		}
	}
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n-1] + "…"
	}
	return s
}

type apiStep = api.Step
