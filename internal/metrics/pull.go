package metrics

import (
	"fmt"
	"io"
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
	if r.OK {
		gauge("sanset_source_last_success_timestamp"+l, float64(time.Now().Unix()))
	} else {
		Self.GetOrCreateCounter("sanset_pull_failures_total" + l).Inc()
	}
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
