package collector

import (
	"bytes"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// recordHarvestClusters gives each NetApp cluster a "harvest" row with its
// note; a cleared note and a dropped cluster leave no stale series.
func TestRecordHarvestClusters(t *testing.T) {
	dump := func() string {
		var b bytes.Buffer
		metrics.WritePrometheus(&b)
		return b.String()
	}
	recordHarvestClusters([]ontap.ClusterStatus{{Cluster: "na-ok", Objects: 4}, {Cluster: "na-gone", Objects: 2, Down: true, Note: "Harvest reports nothing"}})
	out := dump()
	for _, want := range []string{`sanset_source_last_success_timestamp{source="harvest",instance="na-ok"}`, `sanset_pull_failures_total{source="harvest",instance="na-gone"} 1`,
		`sanset_source_note{source="harvest",instance="na-gone",level="down",note="Harvest reports nothing"} 1`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(out, `sanset_source_last_success_timestamp{source="harvest",instance="na-gone"}`) {
		t.Error("a cluster Harvest stopped reporting got a success")
	}
	recordHarvestClusters([]ontap.ClusterStatus{{Cluster: "na-ok", Objects: 4}})
	if out := dump(); strings.Contains(out, `instance="na-gone"`) {
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "na-gone") {
				t.Errorf("dropped cluster still on /metrics: %s", l)
			}
		}
	}
}
