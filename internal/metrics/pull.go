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
	// Interval is how often the job runs (sanset_pull_interval_seconds), so
	// "stale" in Grafana means 3 missed cycles, as on the Sources page, and
	// an hourly source is not stale after 15 minutes. 0 leaves it unset.
	Interval time.Duration
	// Error is the plain reason the cycle failed or was partial
	// (sources.Explain); "" for a clean cycle. Published as
	// sanset_source_error_info for the Sources page's Why.
	Error string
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
	if r.OK {
		gauge("sanset_source_last_success_timestamp"+l, float64(time.Now().Unix()))
	} else {
		Self.GetOrCreateCounter("sanset_pull_failures_total" + l).Inc()
	}
	pullError(r.Source, r.Instance, r.Error)
}

var (
	errMu    sync.Mutex
	errNames = map[string]string{} // source/instance -> current error info series name
)

// maxErrorLabel bounds the reason label (one series per source instance).
const maxErrorLabel = 400

// pullError publishes sanset_source_error_info{source,instance,reason} =
// the unix time of the cycle while it has a reason, and drops it after a
// clean cycle. Only one series per instance exists at a time.
func pullError(source, instance, reason string) {
	k := source + "/" + instance
	errMu.Lock()
	defer errMu.Unlock()
	old, had := errNames[k]
	if reason == "" {
		if had {
			Self.UnregisterMetric(old)
			delete(errNames, k)
		}
		return
	}
	if len(reason) > maxErrorLabel {
		reason = reason[:maxErrorLabel] + "..."
	}
	name := fmt.Sprintf(`sanset_source_error_info{source=%q,instance=%q,reason=%q}`, source, instance, reason)
	if had && old != name {
		Self.UnregisterMetric(old)
	}
	errNames[k] = name
	gauge(name, float64(time.Now().Unix()))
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
	infoMu.Unlock()
	errMu.Lock()
	for k := range errNames {
		if _, inst, _ := strings.Cut(k, "/"); inst == name { // its series went with the loop above
			delete(errNames, k)
		}
	}
	errMu.Unlock()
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
