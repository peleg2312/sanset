package collector

// Why a source is not working, for the Sources page: each source cycle's
// error (and a source that cannot even start) becomes
// sanset_source_last_error_timestamp{source,instance,kind,reason,detail},
// its value the unix time of the failed cycle. kind is failed (nothing came
// back), partial (some objects came back) or config (the source could not be
// built: password file missing, bad CA). A clean cycle removes it. The API
// reads it from VictoriaMetrics like the other pull metrics and shows reason
// next to the status. sanset_source_breaker_open_until_timestamp says the
// source is paused after failed cycles, and until when;
// sanset_source_cycle_started_timestamp is set while a cycle runs, so one
// that never ends shows as stuck instead of just "no success".

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

var (
	outMu    sync.Mutex
	outNames = map[string]string{} // source/instance -> current error series name
)

// setOutcome records how a source's cycle ended: err nil clears the error.
func setOutcome(source, instance string, err error, now time.Time) {
	k := source + "/" + instance
	outMu.Lock()
	defer outMu.Unlock()
	old := outNames[k]
	if err == nil {
		metrics.NoteSourceError(source, instance, "", "", "", "", now)
		if old != "" {
			metrics.Self.UnregisterMetric(old)
			delete(outNames, k)
		}
		return
	}
	kind := "failed"
	var ce *configErr
	switch {
	case errors.As(err, &ce):
		kind = "config"
	case sched.IsPartial(err):
		kind = "partial"
	}
	reason, detail, hn := Explain(err), errDetail(err), hint(source, err)
	metrics.NoteSourceError(source, instance, kind, reason, detail, hn, now)
	name := fmt.Sprintf(`sanset_source_last_error_timestamp{source=%q,instance=%q,kind=%q,reason=%q,detail=%q,hint=%q}`,
		source, instance, kind, reason, detail, hn)
	if old != "" && old != name {
		metrics.Self.UnregisterMetric(old)
	}
	outNames[k] = name
	metrics.Gauge(name, float64(now.Unix()))
}

// clearConfigOutcome drops a "could not start" error once the source starts.
func clearConfigOutcome(source, instance string) {
	outMu.Lock()
	old := outNames[source+"/"+instance]
	outMu.Unlock()
	if strings.Contains(old, `kind="config"`) {
		setOutcome(source, instance, nil, time.Time{})
	}
}

// hasOutcome: the source's last cycle (or start) failed.
func hasOutcome(source, instance string) bool {
	outMu.Lock()
	defer outMu.Unlock()
	return outNames[source+"/"+instance] != ""
}

// hasConfigOutcome: the source could not start.
func hasConfigOutcome(source, instance string) bool {
	outMu.Lock()
	defer outMu.Unlock()
	return strings.Contains(outNames[source+"/"+instance], `kind="config"`)
}

// configErr marks an error from building a source's client.
type configErr struct{ err error }

func (e *configErr) Error() string { return "cannot start: " + e.err.Error() }
func (e *configErr) Unwrap() error { return e.err }

// clearRunning zeroes the cycle-running mark of a source whose cycle was
// cancelled for a restart or a slot move (tracked leaves it on a cancel, so a
// removed source's series stays gone). Only for sources that keep running.
func clearRunning(source, instance string) {
	metrics.Gauge(fmt.Sprintf(`sanset_source_cycle_started_timestamp{source=%q,instance=%q}`, source, instance), 0)
}

// tracked wraps a source job: it marks the cycle running and records how it ended.
func tracked(source, instance string, job sched.Job) sched.Job {
	running := fmt.Sprintf(`sanset_source_cycle_started_timestamp{source=%q,instance=%q}`, source, instance)
	return func(ctx context.Context, now time.Time) error {
		metrics.Gauge(running, float64(time.Now().Unix()))
		err := job(ctx, now)
		if errors.Is(ctx.Err(), context.Canceled) {
			// Stopped (source removed or changed, leadership lost): its
			// metrics were just dropped and must not come back.
			return err
		}
		metrics.Gauge(running, 0)
		setOutcome(source, instance, err, time.Now())
		return err
	}
}

// breakerState exports when a source's breaker lets calls out again (0: closed).
func breakerState(source, instance string) func(until time.Time, fails int) {
	name := fmt.Sprintf(`sanset_source_breaker_open_until_timestamp{source=%q,instance=%q}`, source, instance)
	return func(until time.Time, _ int) {
		v := 0.0
		if !until.IsZero() {
			v = float64(until.Unix())
		}
		metrics.Gauge(name, v)
		metrics.NoteSourcePaused(source, instance, until)
	}
}

// Explain is httpx.Why plus the "cannot start" case of this package and
// the source's own words for a failure (PullResult.Reason: MDS says
// "no NX-API at this URL ...").
func Explain(err error) string {
	var ce *configErr
	var re *reasonErr
	if errors.As(err, &re) {
		return re.reason
	}
	if errors.As(err, &ce) {
		return "cannot start: " + httpx.ErrDetail(ce.err) + " (check the source's settings, password or token file and CA file)"
	}
	return httpx.Why(err)
}

func errDetail(err error) string { return StableDetail(httpx.ErrDetail(err)) }

var (
	// "read tcp 10.9.9.9:51234->10.1.2.3:443": the local end is a new
	// ephemeral port on every attempt.
	localEndRe = regexp.MustCompile(`(?:\[[0-9a-fA-F:.]+\]|\d{1,3}(?:\.\d{1,3}){3}):\d+->`)
	// "after 37.2s", "(took 1m3s)": a new duration on every attempt.
	elapsedRe = regexp.MustCompile(`\b(after|took|in) \d+(?:\.\d+)?(?:ms|s|m\d*s?|h\d*m?\d*s?)\b`)
)

// StableDetail drops what changes on every attempt of the same failure (the
// local ephemeral port, elapsed time) from the error text that becomes the
// "detail" label of sanset_source_last_error_timestamp. Each distinct text is
// a new series in VictoriaMetrics: a source down for a day would otherwise
// leave one series per 5-minute cycle (and Sources page "changed" flaps).
func StableDetail(s string) string {
	s = localEndRe.ReplaceAllString(s, "")
	return elapsedRe.ReplaceAllString(s, "$1 a while")
}

// hint is what to check on this type of source for the failure's kind
// (httpx.SourceHint: "set ca_file", "use network-operator"), "" when none.
func hint(source string, err error) string {
	kind, _, ok := httpx.Explain(err)
	if !ok {
		return ""
	}
	return httpx.SourceHint(source, kind)
}

// reasonErr carries the source's own words for a failed cycle.
type reasonErr struct {
	reason string
	err    error
}

func (e *reasonErr) Error() string { return e.err.Error() }
func (e *reasonErr) Unwrap() error { return e.err }

// joinWords joins the non-empty parts with "; ".
func joinWords(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "; ")
}

// pruneOutcomes drops the error series of sources not in keep (instance
// names): a source removed from the config, also one that never started,
// and every source when this replica stops leading.
func pruneOutcomes(keep map[string]bool) {
	outMu.Lock()
	defer outMu.Unlock()
	for k, name := range outNames {
		if _, inst, _ := strings.Cut(k, "/"); !keep[inst] {
			metrics.Self.UnregisterMetric(name)
			delete(outNames, k)
		}
	}
}

func init() {
	// A cycle that never returns stops its source with no error to show:
	// this gauge (seconds past its deadline, 0 again once it returns) is the
	// sign, next to the stale last-success timestamp.
	sched.OnStuck = func(job string, over time.Duration) {
		metrics.Gauge(fmt.Sprintf(`sanset_cycle_stuck_seconds{job=%q}`, job), over.Seconds())
	}
}
