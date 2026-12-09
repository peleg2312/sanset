package metrics

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

var (
	resultMu    sync.Mutex
	resultNames = map[string]string{} // source/instance -> current result series name
)

// SourceResult publishes why a source's last cycle failed or was only partly
// done, as sanset_source_result_timestamp{source,instance,status,reason} =
// the cycle's unix time. status is "ok", "partial" or "failed"; reason is a
// plain line (httpx.Reason) for the Sources and OpenShift pages, "" when ok.
// One series per source: the one before is dropped, so the page reads the
// newest without a reason growing a series per message.
func SourceResult(source, instance, status, reason string) {
	if len(reason) > 300 {
		reason = reason[:300] + "…"
	}
	name := fmt.Sprintf(`sanset_source_result_timestamp{source=%q,instance=%q,status=%q,reason=%q}`, source, instance, status, reason)
	resultMu.Lock()
	defer resultMu.Unlock()
	k := source + "/" + instance
	if old, ok := resultNames[k]; ok && old != name {
		Self.UnregisterMetric(old)
	}
	resultNames[k] = name
	gauge(name, float64(time.Now().Unix()))
}

// forgetResult drops the remembered result name of instance (ForgetInstance
// has removed the series itself).
func forgetResult(instance string) {
	resultMu.Lock()
	defer resultMu.Unlock()
	for k := range resultNames {
		if _, inst, ok := strings.Cut(k, "/"); ok && inst == instance {
			delete(resultNames, k)
		}
	}
}
