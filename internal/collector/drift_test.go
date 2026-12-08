package collector

import (
	"bytes"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
)

// Open changes are exported; a closed one's series goes away.
func TestExportDrift(t *testing.T) {
	scrape := func() string {
		var b bytes.Buffer
		metrics.WritePrometheus(&b)
		return b.String()
	}
	ch := probe.DriftChange{Call: "univmax/rest/v1/systems/*/performance-categories/FEPort", Field: "metric_instances.metrics.PercentBusy", Change: probe.DriftMissing, Used: true, Since: 1700000000}
	exportDrift("unisphere", "unis-drift-test", []probe.DriftChange{ch})
	if s := scrape(); !strings.Contains(s, `sanset_source_field_drift{source="unisphere",instance="unis-drift-test",call="univmax/rest/v1/systems/*/performance-categories/FEPort",field="metric_instances.metrics.PercentBusy",change="missing",used="true",detail=""} 1700000000`) {
		t.Fatalf("not exported:\n%s", s)
	}
	exportDrift("unisphere", "unis-drift-test", nil)
	if strings.Contains(scrape(), `instance="unis-drift-test"`) {
		t.Fatal("closed change still exported")
	}
}
