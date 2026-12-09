package collector

import (
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// recordResult publishes why the cycle failed or was partial, in plain words
// (sanset_source_result_timestamp), for the Sources and OpenShift pages.
func recordResult(pull metrics.PullResult, err error) {
	status, reason := "ok", pull.Warn
	switch {
	case err != nil && (sched.IsPartial(err) || pull.OK):
		status, reason = "partial", httpx.Reason(err)
	case err != nil:
		status, reason = "failed", httpx.Reason(err)
	case reason != "":
		status = "partial"
	}
	metrics.SourceResult(pull.Source, pull.Instance, status, reason)
}
