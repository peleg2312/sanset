package metrics

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	vm "github.com/VictoriaMetrics/metrics"
)

// Self holds SANset's own metrics, served on /metrics for vmagent to scrape.
var Self = vm.NewSet()

// PullResult is what one source job reports after a cycle.
type PullResult struct {
	Source, Instance string
	Duration         time.Duration
	Objects          int
	Bytes, Calls     int64
	Lag              time.Duration // now minus newest source timestamp
	Progress         float64       // batches done / total, 0..1
	OK               bool
	// Partial: the cycle failed in part but brought data (one array of a
	// Unisphere down, half the batches in time). Its data is fresh, so it
	// counts as a success for the last-success time (or one array down made
	// the whole Unisphere "never succeeded" while the other arrays' numbers
	// came in), sanset_pull_partial is 1 and it still counts as a failure in
	// sanset_pull_failures_total. Grafana alert SansetSourcePartial fires
	// when a source stays partial (docs/diagnostics.md).
	Partial bool
	// Interval is how often the job runs (sanset_pull_interval_seconds), so
	// "stale" in Grafana means 3 missed cycles, as on the Sources page, and
	// an hourly source is not stale after 15 minutes. 0 leaves it unset.
	Interval time.Duration
	// Reason says in one short line why the cycle failed or what it missed
	// (auth refused, NX-API off, 3 of 200 ports missing, inventory 3 h old).
	// Exported as sanset_source_problem_info{reason} for the Sources page;
	// empty clears it. Sources that leave it empty get their error's first line.
	Reason string
	// WriteFailed: the cycle's samples did not reach the metrics sink. The
	// numbers were pulled but are not stored, so the cycle is partial and its
	// success time does not move (see store in the collector).
	WriteFailed bool
}

// RecordPull updates the sanset_pull_* metrics required by CLAUDE.md.
func RecordPull(r PullResult) {
	l := fmt.Sprintf(`{source=%q,instance=%q}`, r.Source, r.Instance)
	Self.GetOrCreateFloatCounter("sanset_pull_calls_total" + l).Add(float64(r.Calls))
	Self.GetOrCreateFloatCounter("sanset_pull_bytes_total" + l).Add(float64(r.Bytes))
	gauge("sanset_pull_duration_seconds"+l, r.Duration.Seconds())
	gauge("sanset_pull_objects"+l, float64(r.Objects))
	gauge("sanset_pull_bytes"+l, float64(r.Bytes))
	gauge("sanset_pull_calls"+l, float64(r.Calls))
	gauge("sanset_pull_lag_seconds"+l, r.Lag.Seconds())
	gauge("sanset_pull_progress_ratio"+l, r.Progress)
	if r.Interval > 0 {
		gauge("sanset_pull_interval_seconds"+l, r.Interval.Seconds())
	}
	// Created at 0 on the first success too: a counter that appears only with
	// its first failure makes increase() and rate() miss that failure.
	failures := Self.GetOrCreateCounter("sanset_pull_failures_total" + l)
	if r.OK || r.Partial && !r.WriteFailed {
		gauge("sanset_source_last_success_timestamp"+l, float64(time.Now().Unix()))
	}
	gauge("sanset_pull_partial"+l, map[bool]float64{true: 1, false: 0}[r.Partial && !r.OK])
	if !r.OK {
		failures.Inc()
	}
	SourceProblem(r.Source, r.Instance, r.Reason)
}

// CircuitState publishes sanset_source_circuit_open{source,instance} (1 while
// the source's circuit breaker is open: its cycles are skipped, so the pull
// gauges keep the last failure) and, while open, the time it closes again
// (sanset_source_circuit_until_timestamp).
func CircuitState(source, instance string, open bool, until time.Time) {
	l := fmt.Sprintf(`{source=%q,instance=%q}`, source, instance)
	gauge("sanset_source_circuit_open"+l, map[bool]float64{true: 1, false: 0}[open])
	if open {
		gauge("sanset_source_circuit_until_timestamp"+l, float64(until.Unix()))
	} else {
		Self.UnregisterMetric("sanset_source_circuit_until_timestamp" + l)
	}
}

var problemNames = map[string]string{} // source/instance -> current problem series name (under infoMu)

// SourceProblem publishes sanset_source_problem_info{source,instance,reason} = 1,
// one series per source (the previous reason is dropped); "" removes it.
func SourceProblem(source, instance, reason string) {
	reason = strings.Join(strings.Fields(reason), " ")
	if len(reason) > 240 {
		reason = reason[:240] + "…"
	}
	k := source + "/" + instance
	name := fmt.Sprintf(`sanset_source_problem_info{source=%q,instance=%q,reason=%q}`, source, instance, reason)
	infoMu.Lock()
	defer infoMu.Unlock()
	if old, ok := problemNames[k]; ok && (old != name || reason == "") {
		Self.UnregisterMetric(old)
		delete(problemNames, k)
	}
	if reason == "" {
		return
	}
	problemNames[k] = name
	gauge(name, 1)
}

// Gauge sets any other self metric.
func Gauge(name string, v float64) { gauge(name, v) }

func gauge(name string, v float64) { Self.GetOrCreateGauge(name, nil).Set(v) }

// WritePrometheus writes all self metrics.
func WritePrometheus(w io.Writer) { Self.WritePrometheus(w) }

var (
	infoMu    sync.Mutex
	infoNames = map[string]string{} // source/instance -> current info series name
)

// SourceInfo publishes sanset_source_info{source,instance,version} = 1 and
// drops the series of the version seen before, so an upgrade shows once.
func SourceInfo(source, instance, version string) {
	name := fmt.Sprintf(`sanset_source_info{source=%q,instance=%q,version=%q}`, source, instance, version)
	infoMu.Lock()
	defer infoMu.Unlock()
	k := source + "/" + instance
	if old, ok := infoNames[k]; ok && old != name {
		Self.UnregisterMetric(old)
	}
	infoNames[k] = name
	gauge(name, 1)
}

// ForgetInstance drops every self metric labelled instance=<name>: the
// sanset_pull_* gauges and counters, last success, gap coverage, clock skew.
// Called when a source is removed from the config and when this replica
// stops leading. Otherwise the frozen values stay on /metrics for as long as
// the pod lives: a removed source fires SansetSourceStale forever, and a
// standby keeps reporting the gap coverage and lag of its last term next to
// the new leader's (the dashboards take max/min over both pods).
func ForgetInstance(name string) {
	l := "instance=" + strconv.Quote(name)
	for _, n := range Self.ListMetricNames() {
		i := strings.Index(n, "{")
		if i < 0 {
			continue
		}
		for _, part := range splitLabels(n[i+1 : len(n)-1]) {
			if part == l {
				Self.UnregisterMetric(n)
				break
			}
		}
	}
	infoMu.Lock()
	for k := range infoNames {
		if _, inst, _ := strings.Cut(k, "/"); inst == name { // its series went with the loop above
			delete(infoNames, k)
		}
	}
	for k := range problemNames {
		if _, inst, _ := strings.Cut(k, "/"); inst == name {
			delete(problemNames, k)
		}
	}
	infoMu.Unlock()
	forgetErrors(name)
	forgetNow(name)
}

// splitLabels splits `a="x",b="y,z"` at the commas between labels.
func splitLabels(s string) []string {
	var out []string
	start, quoted := 0, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			quoted = !quoted
		case ',':
			if !quoted {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// SelfSamples is every self metric as samples at now. vmagent scrapes /metrics
// into the built-in VictoriaMetrics only; an external one chosen on the
// Settings screen gets these from the leader (Collector), or the Sources page
// and Grafana's collector panels and SansetSourceStale read nothing there.
func SelfSamples(now time.Time) []Sample {
	var b bytes.Buffer
	WritePrometheus(&b)
	s, _ := ParseExposition(&b, now, nil)
	return s
}
