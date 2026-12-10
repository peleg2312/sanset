package api

// Rule tuner (docs/rule-tuner.md): for each tunable threshold, replay it
// over the last 30 days of stored history (the alert-draft replay,
// replaySpans), mark each firing with what the team said about it (a
// snooze or an "expected" acknowledgement in triage = noise; an incident
// closed out as real or fixed in the incident memory = a confirmed case;
// an incident closed out as "not this" = noise), and search a grid of
// quantiles of the firings' peaks for the smallest change that drops the
// most noise while still catching every confirmed case. An admin accepts
// (the threshold is written through the Settings overlay, with history)
// or rejects (remembered). Read-only toward every source; no model.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/memory"
)

// tunerRule is one tunable threshold: the per-object query SANset's rule
// compares with it (>=), and how its firings map to what people said.
type tunerRule struct {
	Key, Label, Unit, What string
	Query                  string // one series per object, no comparison
	Step                   float64
	Causes                 []string // incident memory cause codes of the rule's root cause
	TriagePrefix           []string // triage keys of the rule's root cause
	names                  func(l map[string]string) []string
	object                 func(l map[string]string) string
	field                  func(t *config.Thresholds) *float64
	hi                     func(t config.Thresholds) float64 // the largest value that still validates
}

var tunerRules = []tunerRule{
	{
		Key: "dir_busy_bad", Label: "PowerMax FE director busy (bad)", Unit: "%",
		What:  "A director at or over this busy % is the cause of the slow storage groups zoned to it (Home root cause).",
		Query: "max by (array, id) (sanset_powermax_fe_director_percent_busy)", Step: 1,
		Causes: []string{"rc:director"}, TriagePrefix: []string{"cause:director:"},
		names: func(l map[string]string) []string {
			return []string{"director:" + l["array"] + "/" + l["id"], "array:" + l["array"], "cause:director:" + l["array"]}
		},
		object: func(l map[string]string) string { return l["array"] + " " + l["id"] },
		field:  func(t *config.Thresholds) *float64 { return &t.DirBusyBad },
		hi:     func(config.Thresholds) float64 { return 100 },
	},
	{
		Key: "slow_ms", Label: "Slow write latency floor", Unit: "ms",
		What:  "A storage group writing at or over this many ms (and 2x its normal) is slow (Home root causes, slow VMs).",
		Query: "max by (array, id) (sanset_powermax_storage_group_write_response_time)", Step: 0.5,
		Causes: []string{"rc:group", "rc:array", "off:sg"}, TriagePrefix: []string{"cause:group:", "cause:array:"},
		names: func(l map[string]string) []string {
			a, g := l["array"], l["id"]
			return []string{"sg:" + a + "/" + g, "array:" + a, "cause:group:" + a + "/" + g, "cause:array:" + a}
		},
		object: func(l map[string]string) string { return l["array"] + " " + l["id"] },
		field:  func(t *config.Thresholds) *float64 { return &t.SlowMs },
		hi:     func(config.Thresholds) float64 { return 1000 },
	},
	{
		Key: "txwait_warn", Label: "Switch port TxWait (slow drain)", Unit: "%",
		What:  "A host-facing switch port waiting for credits at least this % of the time is a slow-drain culprit (Home root cause).",
		Query: "max by (instance, port) (rate(sanset_mds_port_txwait_total[15m])) * 2.5e-4", Step: 0.5,
		Causes: []string{"rc:fabric:slow-drain"}, TriagePrefix: []string{"cause:fabric:slow-drain"},
		names: func(l map[string]string) []string {
			return []string{"port:" + l["instance"] + "/" + l["port"], "switch:" + l["instance"], "cause:fabric:slow-drain"}
		},
		object: func(l map[string]string) string { return l["instance"] + " " + l["port"] },
		field:  func(t *config.Thresholds) *float64 { return &t.TxWaitWarn },
		hi:     func(t config.Thresholds) float64 { return t.TxWaitBad - 0.5 }, // warning stays below bad
	},
}

func tunerRuleOf(key string) *tunerRule {
	for i := range tunerRules {
		if tunerRules[i].Key == key {
			return &tunerRules[i]
		}
	}
	return nil
}

// ---- verdicts ----

// tunerVerdict is one thing people said, about the objects in Match, that
// covers firings overlapping [From, To] (unix seconds).
type tunerVerdict struct {
	Real     bool
	From, To float64
	Match    []string
	Case     string // a confirmed case (incident id); "" for noise
	Why      string
}

// noiseWords in an acknowledgement note make it a "this is noise" verdict.
var noiseWords = []string{"noise", "noisy", "expected", "false alarm", "false positive", "benign", "harmless", "known", "by design",
	"not a problem", "not an issue", "ignore", "backup"}

func noiseNote(s string) bool {
	s = strings.ToLower(s)
	for _, w := range noiseWords {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// tunerLookback: a snooze or acknowledgement is about what fired in the
// hours before it (the night's peak, snoozed in the morning).
const tunerLookback = 12 * time.Hour

// tunerSlack widens an incident's span on both sides.
const tunerSlack = 15 * time.Minute

// tunerVerdicts gathers what people said that is about rule r: triage
// snoozes and "expected" acknowledgements on its root cause, and incident
// close-outs whose causes are the rule's. Pure, for tests.
func tunerVerdicts(r *tunerRule, t config.Triage, recs []*memory.Record, now time.Time) []tunerVerdict {
	var out []tunerVerdict
	mine := func(key string) bool {
		for _, p := range r.TriagePrefix {
			if strings.HasPrefix(key, p) {
				return true
			}
		}
		return false
	}
	end := float64(now.Unix())
	triage := func(key, user, at, what string) {
		ts, err := time.Parse(time.RFC3339, at)
		if err != nil || !mine(key) {
			return
		}
		from := float64(ts.Add(-tunerLookback).Unix())
		switch {
		case strings.HasPrefix(what, "snoozed until "):
			rest := strings.TrimPrefix(what, "snoozed until ")
			until, note, _ := strings.Cut(rest, ": ")
			to := float64(ts.Unix())
			if u, err := time.Parse(time.RFC3339, until); err == nil {
				to = math.Min(end, math.Max(to, float64(u.Unix())))
			}
			why := "snoozed by " + user
			if note != "" {
				why += ": " + note
			}
			out = append(out, tunerVerdict{From: from, To: to, Match: []string{key}, Why: why})
		case strings.HasPrefix(what, "acknowledged") && noiseNote(what):
			_, note, _ := strings.Cut(what, ": ")
			out = append(out, tunerVerdict{From: from, To: float64(ts.Unix()), Match: []string{key}, Why: "acknowledged by " + user + " as " + strconv.Quote(note)})
		}
	}
	seen := map[string]bool{}
	for _, e := range t.Audit {
		seen[e.Key+"|"+e.At] = true
		triage(e.Key, e.User, e.At, e.What)
	}
	// Marks whose audit line was pruned (the newest 400 are kept).
	for _, m := range t.Marks {
		if seen[m.Key+"|"+m.At] {
			continue
		}
		if m.SnoozeUntil != "" {
			triage(m.Key, m.By, m.At, "snoozed until "+m.SnoozeUntil+": "+m.Note)
		} else if m.Ack {
			triage(m.Key, m.AckBy, m.AckAt, "acknowledged: "+m.Note)
		}
	}
	for _, rec := range recs {
		if rec == nil || !slices.ContainsFunc(rec.Sig.Causes, func(c string) bool { return slices.Contains(r.Causes, c) }) {
			continue
		}
		var real bool
		switch {
		case rec.Confirmed == memory.ConfirmYes || rec.Confirmed == memory.ConfirmOther:
			real = true // "other" too: the problem was real; never let it go
		case rec.Confirmed == "" && strings.TrimSpace(rec.Fix) != "":
			real = true
		case rec.Confirmed == memory.ConfirmNo:
		default:
			continue
		}
		to := rec.End
		if to.IsZero() {
			to = rec.Start.Add(time.Duration(max(rec.Minutes, 30)) * time.Minute)
		}
		v := tunerVerdict{Real: real, From: float64(rec.Start.Add(-tunerSlack).Unix()), To: float64(to.Add(tunerSlack).Unix()),
			Match: append(slices.Clone(rec.Sig.Objects), rec.Element)}
		who := ""
		if rec.ClosedBy != "" {
			who = " by " + rec.ClosedBy
		}
		if real {
			v.Case = rec.ID
			v.Why = rec.ID + " confirmed" + who
			if rec.Fix != "" {
				v.Why += ", fixed: " + rec.Fix
			}
		} else {
			v.Why = rec.ID + " closed out as not this cause" + who
		}
		out = append(out, v)
	}
	return out
}

// ---- replay and search (pure) ----

// tunerSeries is one object's samples at or over the current threshold.
type tunerSeries struct {
	Labels map[string]string
	Names  []string
	Points [][2]float64
}

// TunerStats is a rule's replay at one threshold.
type TunerStats struct {
	Value   float64
	Fires   int // firings in the window
	Objects int // objects that fired
	Noise   int // firings people marked as noise
	Real    int // firings on a confirmed case
	Unknown int // firings nobody said anything about
	Cases   int // confirmed cases it still catches
}

type tunerIdx struct {
	ev     []tunerVerdict
	byName map[string][]int
}

func newTunerIdx(ev []tunerVerdict) *tunerIdx {
	x := &tunerIdx{ev: ev, byName: map[string][]int{}}
	for i, v := range ev {
		for _, n := range v.Match {
			x.byName[n] = append(x.byName[n], i)
		}
	}
	return x
}

// verdict of one firing: real wins over noise. cases gets the confirmed
// cases it matches; why the first reason.
func (x *tunerIdx) verdict(names []string, sp replaySpan, cases map[string]float64) (string, string) {
	kind, why := "", ""
	for _, n := range names {
		for _, i := range x.byName[n] {
			v := &x.ev[i]
			if sp.Last < v.From || sp.First > v.To {
				continue
			}
			if v.Real {
				if cases != nil {
					cases[v.Case] = math.Max(cases[v.Case], sp.Peak)
				}
				if kind != "real" {
					kind, why = "real", v.Why
				}
			} else if kind == "" {
				kind, why = "noise", v.Why
			}
		}
	}
	return kind, why
}

// tunerEval replays the rule (value >= v fires, each 5-minute sample counts
// as SANset's rules evaluate) and counts firings by verdict. cases: the
// confirmed cases caught, with the worst value seen on each.
func tunerEval(ser []tunerSeries, x *tunerIdx, v float64, step time.Duration, each func(s *tunerSeries, sp replaySpan, kind, why string)) (TunerStats, map[string]float64) {
	st := TunerStats{Value: v}
	cases := map[string]float64{}
	holds := func(y float64) bool { return !math.IsNaN(y) && y >= v }
	for i := range ser {
		s := &ser[i]
		spans := replaySpans(s.Points, ">", holds, 0, step)
		if len(spans) > 0 {
			st.Objects++
		}
		for _, sp := range spans {
			st.Fires++
			kind, why := x.verdict(s.Names, sp, cases)
			switch kind {
			case "real":
				st.Real++
			case "noise":
				st.Noise++
			default:
				st.Unknown++
			}
			if each != nil {
				each(s, sp, kind, why)
			}
		}
	}
	st.Cases = len(cases)
	return st, cases
}

// TunerCandidate is one value of the search grid, backtested.
type TunerCandidate struct {
	TunerStats
	KeepsAll bool // catches every confirmed case caught today
}

// tunerParams bound the search.
type tunerParams struct {
	Current, Step, Hi         float64
	MinVerdicts, MinConfirmed int
	StepDur                   time.Duration
}

// tunerOutcome is the search's answer for one rule.
type tunerOutcome struct {
	Status   string // proposal | never | few-verdicts | no-confirmed | no-noise | no-change
	Now      TunerStats
	At       *TunerStats
	Proposed *float64
	Grid     []TunerCandidate
	Cases    map[string]float64 // confirmed cases caught today, worst value of each
}

// stepAbove is the first multiple of step strictly above v: the smallest
// threshold on the grid that no longer fires at v (rules fire at >=).
func stepAbove(v, step float64) float64 {
	c := (math.Floor(v/step+1e-9) + 1) * step
	return math.Round(c*1e6) / 1e6
}

// tunerSearch finds the smallest change of the threshold that drops the
// most noise and still catches every confirmed case caught today. The grid
// is the quantiles of the firings' peaks (see the loop), each moved to the
// first step above it; a quantile winner is then walked step by step to the
// smallest value that does as well. It never proposes a value
// that misses a confirmed case. Pure, for tests.
func tunerSearch(ser []tunerSeries, ev []tunerVerdict, p tunerParams) tunerOutcome {
	x := newTunerIdx(ev)
	var peaks []float64
	cur, curCases := tunerEval(ser, x, p.Current, p.StepDur, func(_ *tunerSeries, sp replaySpan, _, _ string) { peaks = append(peaks, sp.Peak) })
	out := tunerOutcome{Now: cur, Cases: curCases}
	switch {
	case cur.Fires == 0:
		out.Status = "never"
		return out
	case cur.Noise+cur.Real < p.MinVerdicts:
		out.Status = "few-verdicts"
		return out
	case cur.Cases < p.MinConfirmed:
		out.Status = "no-confirmed"
		return out
	case cur.Noise == 0:
		out.Status = "no-noise"
		return out
	}
	sort.Float64s(peaks)
	try := func(v float64) TunerCandidate {
		st, cs := tunerEval(ser, x, v, p.StepDur, nil)
		keeps := true
		for c := range curCases {
			if _, ok := cs[c]; !ok {
				keeps = false
				break
			}
		}
		return TunerCandidate{TunerStats: st, KeepsAll: keeps}
	}
	// The grid: every distinct peak when there are few (each is a quantile,
	// and the exact points where a firing stops), else the 1 % to 99 %
	// quantiles of the peaks. Each value moves to the first step above it.
	qs := []float64{}
	distinct := slices.Compact(slices.Clone(peaks))
	exact := len(distinct) <= tunerExactMax
	if exact {
		qs = distinct
	} else {
		for k := 1; k <= 99; k++ {
			qs = append(qs, quantile(peaks, float64(k)/100))
		}
	}
	seen := map[float64]bool{}
	for _, q := range qs {
		v := stepAbove(q, p.Step)
		if v <= p.Current || v > p.Hi || seen[v] {
			continue
		}
		seen[v] = true
		out.Grid = append(out.Grid, try(v))
	}
	sort.Slice(out.Grid, func(i, j int) bool { return out.Grid[i].Value < out.Grid[j].Value })
	// better: drops more noise; of equal noise dropped, the smaller change.
	better := func(a TunerCandidate, b *TunerCandidate) bool {
		if !a.KeepsAll || a.Noise >= cur.Noise || a.Fires >= cur.Fires {
			return false
		}
		return b == nil || a.Noise < b.Noise || a.Noise == b.Noise && a.Value < b.Value
	}
	var best *TunerCandidate
	bi := -1
	for i := range out.Grid {
		if better(out.Grid[i], best) {
			best, bi = &out.Grid[i], i
		}
	}
	if best == nil {
		out.Status = "no-change"
		return out
	}
	// With quantiles, walk up from the grid value below the winner (or
	// today's value): the first value that does as well is the smallest
	// change. With every peak on the grid there is nothing between: a value
	// between two peaks stops no more firings than the step above the lower
	// one, and a higher value can only split a firing in two.
	lo := p.Current
	if bi > 0 {
		lo = out.Grid[bi-1].Value
	}
	win := *best
	stride := p.Step * math.Max(1, math.Ceil((best.Value-lo)/p.Step/200))
	for v := stepAbove(lo, stride); !exact && v < best.Value-1e-9; v = math.Round((v+stride)*1e6) / 1e6 {
		if v <= p.Current {
			continue
		}
		c := try(v)
		if c.KeepsAll && c.Noise == best.Noise && c.Fires < cur.Fires {
			win = c
			out.Grid = append(out.Grid, c)
			sort.Slice(out.Grid, func(i, j int) bool { return out.Grid[i].Value < out.Grid[j].Value })
			break
		}
	}
	out.Status = "proposal"
	out.At = &win.TunerStats
	v := win.Value
	out.Proposed = &v
	return out
}

// ---- the job and the view ----

// TunerRule is one rule as the page and the MCP tool show it.
type TunerRule struct {
	Rule, Label, Unit, What string
	Current                 float64
	Status                  string                // proposal | rejected | never | few-verdicts | no-confirmed | no-noise | no-change | error
	Why                     string                // one plain sentence
	Proposed                *float64              `json:",omitempty"`
	Now                     TunerStats            // replay at today's value
	At                      *TunerStats           `json:",omitempty"` // replay at the proposed value
	Grid                    []TunerCandidate      // the values backtested
	Cases                   []TunerCase           // confirmed cases caught today
	Firings                 []TunerFiring         // newest firings at today's value (40 at most)
	Decision                *config.TunerDecision `json:",omitempty"` // a rejection of this very proposal
	Error                   string                `json:",omitempty"`
}

// TunerCase is a confirmed real case: its worst value and whether the
// proposed value still catches it.
type TunerCase struct {
	ID     string
	Why    string
	Peak   float64
	Caught bool
}

// TunerFiring is one replayed firing at today's value.
type TunerFiring struct {
	Object     string
	Start, End int64
	Peak       float64
	Verdict    string // noise | real | "" (nothing said)
	Why        string `json:",omitempty"`
	StillFires bool   // at the proposed value
	Link       string `json:",omitempty"`
}

type tunerResp struct {
	Running      bool
	At           *time.Time `json:",omitempty"`
	Days         int
	MinVerdicts  int
	MinConfirmed int
	Disabled     bool `json:",omitempty"`
	CanEdit      bool
	Why          string `json:",omitempty"`
	Note         string `json:",omitempty"`
	Rules        []TunerRule
	Decisions    []config.TunerDecision // newest first
}

// tunerJob replays the rules in the background (one at a time, through the
// ad-hoc query slots) and keeps the answer an hour, or until a threshold,
// a triage verdict or an incident close-out changes.
type tunerJob struct {
	mu      sync.Mutex
	cfg     config.Tuner
	running bool
	at      time.Time
	sig     string
	rules   []TunerRule
	note    string
	done    chan struct{} // closed when the running pass ends
}

// SetTuner applies api.tuner (config reload or overlay save).
func (s *Server) SetTuner(t config.Tuner) {
	s.tuner.mu.Lock()
	s.tuner.cfg = t
	s.tuner.mu.Unlock()
}

func (s *Server) tunerConf() config.Tuner {
	s.tuner.mu.Lock()
	defer s.tuner.mu.Unlock()
	return s.tuner.cfg
}

// tunerInputs reads what the replay needs: the triage state, the memory
// records, and a signature that changes when any input does.
func (s *Server) tunerInputs(ctx context.Context, now time.Time) (config.Triage, []*memory.Record, string) {
	_, t := s.triageNow()
	var recs []*memory.Record
	var memSig string
	if s.Memory != nil {
		if st, err := s.memState(ctx); err == nil && st != nil {
			recs = st.Records
			var newest time.Time
			for _, r := range recs {
				if r.Updated.After(newest) {
					newest = r.Updated
				}
			}
			memSig = fmt.Sprintf("%d/%d", len(recs), newest.Unix())
		}
	}
	th, _ := json.Marshal(lim())
	cf := s.tunerConf()
	return t, recs, fmt.Sprintf("%s|%s|%s|%d/%d/%d", th, s.triageSig(now), memSig, cf.MinVerdictsOr(), cf.MinConfirmedOr(), cf.DaysOr())
}

// tunerFresh: the answer is current (same inputs, under an hour old).
func (j *tunerJob) fresh(sig string, now time.Time) bool {
	return j.sig == sig && !j.at.IsZero() && now.Sub(j.at) < time.Hour
}

// tunerStart runs a pass in the background when the answer is stale.
func (s *Server) tunerStart(ctx context.Context) {
	now := time.Now()
	t, recs, sig := s.tunerInputs(ctx, now)
	j := &s.tuner
	j.mu.Lock()
	if j.running || j.fresh(sig, now) {
		j.mu.Unlock()
		return
	}
	j.running = true
	j.done = make(chan struct{})
	done := j.done
	j.mu.Unlock()
	go func() {
		defer logx.Recover("tuner")
		defer close(done)
		rules, note := s.tunerPass(context.Background(), t, recs, now)
		j.mu.Lock()
		j.running, j.at, j.sig, j.rules, j.note = false, time.Now(), sig, rules, note
		j.mu.Unlock()
	}()
}

// tunerWait waits for a running pass, up to ctx.
func (s *Server) tunerWait(ctx context.Context) {
	s.tuner.mu.Lock()
	done, running := s.tuner.done, s.tuner.running
	s.tuner.mu.Unlock()
	if !running || done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// tunerPass replays every rule.
func (s *Server) tunerPass(ctx context.Context, t config.Triage, recs []*memory.Record, now time.Time) ([]TunerRule, string) {
	cf := s.tunerConf()
	if s.Metrics == nil {
		return nil, "No metrics store: nothing to replay."
	}
	th := *lim()
	out := make([]TunerRule, 0, len(tunerRules))
	for i := range tunerRules {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		out = append(out, s.tuneRule(rctx, &tunerRules[i], th, t, recs, cf, now))
		cancel()
	}
	return out, ""
}

const tunerStep = 5 * time.Minute

// tunerExactMax: up to this many distinct firing peaks, every one is on
// the search grid (the exact answer); above it, the 99 percentiles.
const tunerExactMax = 300

// tuneRule replays one rule and searches it.
func (s *Server) tuneRule(ctx context.Context, r *tunerRule, th config.Thresholds, t config.Triage, recs []*memory.Record, cf config.Tuner, now time.Time) TunerRule {
	cur := *r.field(&th)
	out := TunerRule{Rule: r.Key, Label: r.Label, Unit: r.Unit, What: r.What, Current: cur, Grid: []TunerCandidate{}, Cases: []TunerCase{}, Firings: []TunerFiring{}}
	days := cf.DaysOr()
	ev := tunerVerdicts(r, t, recs, now)
	// Nothing confirmed for this rule: say so without reading 30 days of it.
	real := 0
	for _, v := range ev {
		if v.Real {
			real++
		}
	}
	if real < cf.MinConfirmedOr() || len(ev) == 0 {
		out.Status = "no-confirmed"
		out.Why = tunerWhy(out, days, cf)
		return out
	}
	ser, err := s.tunerSeries(ctx, r, cur, days, now)
	if err != nil {
		out.Status, out.Error = "error", shortErr(err)
		out.Why = "Could not replay: " + out.Error
		return out
	}
	res := tunerSearch(ser, ev, tunerParams{Current: cur, Step: r.Step, Hi: r.hi(th), MinVerdicts: cf.MinVerdictsOr(), MinConfirmed: cf.MinConfirmedOr(), StepDur: tunerStep})
	out.Status, out.Now, out.At, out.Proposed = res.Status, res.Now, res.At, res.Proposed
	if res.Grid != nil {
		out.Grid = res.Grid
	}
	// Cases and firings, with what the proposed value does to each.
	var atCases map[string]float64
	stillFires := func(*tunerSeries, replaySpan) bool { return true }
	if res.Proposed != nil {
		x := newTunerIdx(ev)
		_, atCases = tunerEval(ser, x, *res.Proposed, tunerStep, nil)
		pv := *res.Proposed
		stillFires = func(_ *tunerSeries, sp replaySpan) bool { return sp.Peak >= pv }
	}
	whyOf := map[string]string{}
	for _, v := range ev {
		if v.Real {
			whyOf[v.Case] = v.Why
		}
	}
	for id, pk := range res.Cases {
		c := TunerCase{ID: id, Why: whyOf[id], Peak: round2(pk), Caught: true}
		if atCases != nil {
			_, c.Caught = atCases[id]
		}
		out.Cases = append(out.Cases, c)
	}
	slices.SortFunc(out.Cases, func(a, b TunerCase) int { return strings.Compare(b.ID, a.ID) })
	x := newTunerIdx(ev)
	var fs []TunerFiring
	tunerEval(ser, x, cur, tunerStep, func(s *tunerSeries, sp replaySpan, kind, why string) {
		fs = append(fs, TunerFiring{Object: r.object(s.Labels), Start: int64(sp.First), End: int64(sp.Last), Peak: round2(sp.Peak),
			Verdict: kind, Why: why, StillFires: stillFires(s, sp), Link: objectLink(metricOfQuery(r.Query), s.Labels)})
	})
	slices.SortFunc(fs, func(a, b TunerFiring) int { return int(b.Start - a.Start) })
	out.Firings = fs[:min(len(fs), 40)]
	out.Why = tunerWhy(out, days, cf)
	return out
}

func metricOfQuery(q string) string {
	if m := reMetricName.FindString(q); m != "" {
		return m
	}
	return ""
}

var reMetricName = regexp.MustCompile(`sanset_[a-z0-9_]+`)

// tunerSeries reads the samples at or over today's value, 5-minute steps.
// The comparison is in the query, so the store sends only those.
func (s *Server) tunerSeries(ctx context.Context, r *tunerRule, cur float64, days int, now time.Time) ([]tunerSeries, error) {
	if err := adhocAcquire(ctx); err != nil {
		return nil, err
	}
	defer adhocRelease()
	expr := "(" + r.Query + ") >= " + strconv.FormatFloat(cur, 'f', -1, 64)
	end := now.Truncate(tunerStep)
	ser, err := s.Metrics.QueryRange(ctx, expr, end.Add(-time.Duration(days)*24*time.Hour), end, tunerStep)
	if err != nil {
		return nil, err
	}
	out := make([]tunerSeries, 0, len(ser))
	for _, x := range ser {
		delete(x.Labels, "__name__")
		out = append(out, tunerSeries{Labels: x.Labels, Names: r.names(x.Labels), Points: x.Points})
	}
	return out, nil
}

func tunerVal(v float64, unit string) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if unit == "%" {
		return s + " %"
	}
	return s + " " + unit
}

func tunerCount(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// tunerWhy is the rule's line in plain words.
func tunerWhy(r TunerRule, days int, cf config.Tuner) string {
	n := r.Now
	head := fmt.Sprintf("Fired %s in %d days at %s", tunerCount(n.Fires, "time", "times"), days, tunerVal(r.Current, r.Unit))
	marks := fmt.Sprintf("%s marked noise, %s on confirmed incidents", tunerCount(n.Noise, "firing", "firings"), strconv.Itoa(n.Real))
	switch r.Status {
	case "proposal", "rejected":
		a := r.At
		return fmt.Sprintf("%s: %s. At %s it fires %s and still catches %s.", head, marks, tunerVal(*r.Proposed, r.Unit),
			tunerCount(a.Fires, "time", "times"), map[bool]string{true: "the confirmed incident", false: "all " + strconv.Itoa(n.Cases) + " confirmed incidents"}[n.Cases == 1])
	case "never":
		return fmt.Sprintf("Did not fire in %d days at %s: nothing to tune.", days, tunerVal(r.Current, r.Unit))
	case "few-verdicts":
		return fmt.Sprintf("%s; %d have a verdict, %d needed (api.tuner.min_verdicts).", head, n.Noise+n.Real, cf.MinVerdictsOr())
	case "no-confirmed":
		return fmt.Sprintf("No confirmed real case in %d days (%d needed): a higher limit would be a guess. Close out incidents on this cause so the tuner can check against them.", days, cf.MinConfirmedOr())
	case "no-noise":
		return head + ": nothing was snoozed or marked as noise. Keep it."
	case "no-change":
		return head + ": " + marks + ". Every higher value that drops noise also misses a confirmed incident. Keep it."
	}
	return head + "."
}

// view is the page's answer: the last pass, rejections applied.
func (s *Server) tunerView(r *http.Request) *tunerResp {
	cf := s.tunerConf()
	j := &s.tuner
	j.mu.Lock()
	out := &tunerResp{Running: j.running, Days: cf.DaysOr(), MinVerdicts: cf.MinVerdictsOr(), MinConfirmed: cf.MinConfirmedOr(), Note: j.note,
		Disabled: cf.Disabled, Rules: slices.Clone(j.rules), Decisions: []config.TunerDecision{}}
	if !j.at.IsZero() {
		at := j.at
		out.At = &at
	}
	j.mu.Unlock()
	if out.Rules == nil {
		out.Rules = []TunerRule{}
	}
	for i := len(cf.Decisions) - 1; i >= 0 && len(out.Decisions) < 30; i-- {
		out.Decisions = append(out.Decisions, cf.Decisions[i])
	}
	for i := range out.Rules {
		ru := &out.Rules[i]
		if ru.Status != "proposal" || ru.Proposed == nil {
			continue
		}
		for k := len(cf.Decisions) - 1; k >= 0; k-- {
			d := cf.Decisions[k]
			if d.Rule == ru.Rule && d.Action == config.TunerRejected && d.Value == *ru.Proposed && d.From == ru.Current {
				ru.Status, ru.Decision = "rejected", &d
				break
			}
		}
	}
	if r != nil && s.Settings != nil {
		out.CanEdit, out.Why, _ = s.canEditSettings(r)
	} else if r != nil {
		out.Why = "Saving is off in this build (no Settings store)."
	}
	return out
}

// ---- routes ----

func (s *Server) tunerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tuner", func(w http.ResponseWriter, r *http.Request) {
		if s.tunerConf().Disabled {
			writeErr(w, http.StatusNotFound, errors.New("the rule tuner is off (api.tuner.disabled)"))
			return
		}
		s.tunerStart(r.Context())
		writeJSON(w, s.tunerView(r))
	})
	mux.HandleFunc("POST /api/tuner/accept", func(w http.ResponseWriter, r *http.Request) { s.tunerDecide(w, r, config.TunerAccepted) })
	mux.HandleFunc("POST /api/tuner/reject", func(w http.ResponseWriter, r *http.Request) { s.tunerDecide(w, r, config.TunerRejected) })
}

type tunerDecideReq struct {
	Rule  string
	Value float64
	From  float64
	Note  string
}

// tunerDecide accepts (writes the threshold through the Settings overlay)
// or rejects (remembers it) one proposal of the last pass. Admins only, the
// same rule as the Settings tabs; same-origin JSON like every write.
func (s *Server) tunerDecide(w http.ResponseWriter, r *http.Request, action string) {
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
	var in tunerDecideReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("send {Rule, Value, From, Note}"))
		return
	}
	rule := tunerRuleOf(in.Rule)
	if rule == nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("no tunable rule %q", in.Rule))
		return
	}
	// Only the proposal SANset made, for the value in effect now.
	var prop *TunerRule
	for _, ru := range s.tunerView(nil).Rules {
		if ru.Rule == in.Rule && ru.Proposed != nil && *ru.Proposed == in.Value && ru.Current == in.From {
			prop = &ru
			break
		}
	}
	if prop == nil || *rule.field(lim()) != in.From {
		writeErr(w, http.StatusConflict, errors.New("that proposal is out of date: reload the page"))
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
		var what string
		if action == config.TunerAccepted {
			th := before.API.Thresholds
			if *rule.field(&th) != in.From {
				writeErr(w, http.StatusConflict, errors.New("the threshold changed since: reload the page"))
				return
			}
			*rule.field(&th) = in.Value
			ov.Thresholds = &th
			what = diffThresholds(before.API.Thresholds, th) + " (rule tuner: " + prop.Why + ")"
		} else {
			what = fmt.Sprintf("Rule tuner: rejected %s %s→%s", rule.Key, strconv.FormatFloat(in.From, 'f', -1, 64), strconv.FormatFloat(in.Value, 'f', -1, 64))
		}
		if note != "" {
			what += ": " + note
		}
		ds := before.API.Tuner.Decisions
		ds = append(slices.Clone(ds), config.TunerDecision{Rule: rule.Key, From: in.From, Value: in.Value, Action: action, By: user, At: now.Format(time.RFC3339), Note: note})
		if n := len(ds); n > config.MaxTunerDecisions {
			ds = ds[n-config.MaxTunerDecisions:]
		}
		ov.Tuner = &ds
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
		slog.Info("settings changed", "user", user, "section", "tuner", "what", what, "where", sc.Store.Where())
		if sc.Apply != nil {
			sc.Apply(eff) // this replica at once (thresholds, decisions); the others within a minute
		} else {
			SetThresholds(eff.API.Thresholds)
			s.SetTuner(eff.API.Tuner)
		}
		if action == config.TunerAccepted {
			s.tunerStart(r.Context()) // replay again from the new value
		}
		writeJSON(w, s.tunerView(r))
		return
	}
}

// ---- MCP ----

// tunerTool: the proposals, read only (rule_tuning).
func (s *Server) tunerTool(ctx context.Context, rule string) (any, error) {
	if s.tunerConf().Disabled {
		return nil, toolErr{"the rule tuner is off (api.tuner.disabled)"}
	}
	s.tunerStart(ctx)
	wctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	s.tunerWait(wctx)
	cancel()
	v := s.tunerView(nil)
	if rule != "" {
		v.Rules = slices.DeleteFunc(v.Rules, func(r TunerRule) bool { return r.Rule != rule })
	}
	for i := range v.Rules {
		v.Rules[i].Firings = v.Rules[i].Firings[:min(len(v.Rules[i].Firings), 10)]
	}
	if v.Running {
		v.Note = strings.TrimSpace(v.Note + " Still replaying: ask again in a minute.")
	}
	return v, nil
}
