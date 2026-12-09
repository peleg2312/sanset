package collector

import (
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// noteProblem keeps sanset_source_problem in step with the last cycle: set
// (class, host, partial) when it failed in whole or in part, removed when it
// was good. The Sources page and Home say why from it (docs/diagnostics.md).
func noteProblem(pull metrics.PullResult, err error, now time.Time) {
	if pull.Source == "" || pull.Instance == "" {
		return
	}
	if err == nil {
		metrics.ClearSourceProblem(pull.Source, pull.Instance)
		return
	}
	d := httpx.Diagnose(err)
	partial := sched.IsPartial(err) || pull.Progress > 0
	metrics.SourceProblem(pull.Source, pull.Instance, d.Class, d.Host, partial, now)
}

// explained is a cycle error with its diagnosis, for the scheduler's log line.
type explained struct {
	err              error
	source, instance string
	d                httpx.Diagnosis
}

func (e *explained) Error() string { return e.err.Error() }
func (e *explained) Unwrap() error { return e.err }

// LogAttrs: source, instance, problem class, host, status and the hint
// (the source's own when it has one).
func (e *explained) LogAttrs() []any {
	a := []any{"source", e.source, "instance", e.instance}
	if e.d.Class == "" {
		return a
	}
	d := e.d
	d.Hint = httpx.SourceHint(e.source, d.Class)
	return append(a, d.LogAttrs()...)
}

// explain wraps a cycle error so the log line says what to check.
func explain(pull metrics.PullResult, err error) error {
	if err == nil {
		return nil
	}
	return &explained{err: err, source: pull.Source, instance: pull.Instance, d: httpx.Diagnose(err)}
}
