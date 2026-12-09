package metrics

import (
	"bytes"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
	// the whole Unisphere "never succeeded" on the Sources page while the
	// other arrays' numbers came in), and sanset_pull_partial is 1.
	Partial bool
	// Err is the cycle's error, kept as the source's last error for the
	// Sources page (LastErrors), so it says why, not only "failing".
	Err error
	// Interval is how often the job runs (sanset_pull_interval_seconds), so
	// "stale" in Grafana means 3 missed cycles, as on the Sources page, and
	// an hourly source is not stale after 15 minutes. 0 leaves it unset.
	Interval time.Duration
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
	if r.OK || r.Partial {
		gauge("sanset_source_last_success_timestamp"+l, float64(time.Now().Unix()))
	}
	if !r.OK {
		Self.GetOrCreateCounter("sanset_pull_failures_total" + l).Inc()
	}
	gauge("sanset_pull_partial"+l, map[bool]float64{true: 1, false: 0}[r.Partial && !r.OK])
	noteError(r)
}

// SourceError is the last failed or partial cycle of one source instance.
type SourceError struct {
	Source, Instance string
	Error            string
	At               time.Time
	// Since: the first failure of this run of failures; Fails: cycles in it.
	Since   time.Time
	Fails   int
	Partial bool
}

var (
	errMu   sync.Mutex
	lastErr = map[string]SourceError{} // source/instance
)

// maxErrLen bounds the error text kept per source.
const maxErrLen = 400

func noteError(r PullResult) {
	k := r.Source + "/" + r.Instance
	errMu.Lock()
	defer errMu.Unlock()
	if r.OK || r.Err == nil {
		delete(lastErr, k) // a clean cycle: nothing to explain any more
		return
	}
	now := time.Now()
	e := lastErr[k]
	if e.Fails == 0 {
		e.Since = now
	}
	e.Source, e.Instance, e.At, e.Partial = r.Source, r.Instance, now, r.Partial
	e.Fails++
	e.Error = CleanError(r.Err.Error())
	lastErr[k] = e
}

// CleanError makes an error fit to show: query strings cut from URLs (they
// may carry a token), at most maxErrLen bytes, one line.
func CleanError(s string) string {
	var b strings.Builder
	inQuery := false
	for _, r := range s {
		switch {
		case r == '?':
			inQuery = true
			continue
		case inQuery && (r == '"' || r == ' ' || r == ':'):
			inQuery = false
		case inQuery:
			continue
		case r == '\n' || r == '\r' || r == '\t':
			r = ' '
		}
		b.WriteRune(r)
	}
	out := b.String()
	if len(out) > maxErrLen {
		cut := maxErrLen
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = out[:cut] + "…"
	}
	return out
}

// LastErrors is the last error of every source instance whose last cycle
// failed or was partial, sorted by source and instance.
func LastErrors() []SourceError {
	errMu.Lock()
	defer errMu.Unlock()
	out := make([]SourceError, 0, len(lastErr))
	for _, e := range lastErr {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Instance < out[j].Instance
	})
	return out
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
	for k := range lastErr {
		if _, inst, _ := strings.Cut(k, "/"); inst == name {
			delete(lastErr, k)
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
