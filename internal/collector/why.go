package collector

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// noteWhy records why a source's cycle failed as
// sanset_source_failure_timestamp{source,instance,kind} = now, with kind one
// of httpx's fixed kinds (bounded labels). Settings > Sources shows the
// plain sentence of the newest kind that is newer than the last success
// (api.sourceWhy), so the page says "the source refused the user name or
// password" instead of only "never succeeded".
func noteWhy(source, instance string, err error) {
	kind, plain, ok := httpx.Explain(err)
	if !ok || err == nil {
		return
	}
	metrics.Gauge(fmt.Sprintf(`sanset_source_failure_timestamp{source=%q,instance=%q,kind=%q}`, source, instance, kind), float64(time.Now().Unix()))
	attrs := []any{"source", source, "instance", instance, "kind", kind}
	if h := httpx.SourceHint(source, kind); h != "" {
		attrs = append(attrs, "hint", h)
	}
	slog.Warn("source call failed: "+plain, attrs...)
}
