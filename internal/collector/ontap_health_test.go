package collector

import (
	"bytes"
	"strings"
	"testing"
	"time"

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
	recordHarvestClusters([]ontap.ClusterStatus{{Cluster: "na-ok", Objects: 4}, {Cluster: "na-gone", Objects: 2, Down: true, Note: "Harvest reports nothing"}}, 0)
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
	recordHarvestClusters([]ontap.ClusterStatus{{Cluster: "na-ok", Objects: 4}}, 0)
	if out := dump(); strings.Contains(out, `instance="na-gone"`) {
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "na-gone") {
				t.Errorf("dropped cluster still on /metrics: %s", l)
			}
		}
	}
}

func TestHarvestProgress(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    ontap.ClusterStatus
		want float64
	}{
		{"complete", ontap.ClusterStatus{Objects: 10}, 1},
		{"down", ontap.ClusterStatus{Objects: 10, Down: true}, 0},
		{"no serial on 4 of 10", ontap.ClusterStatus{Objects: 10, NoSerial: 4, Note: "x"}, 0.6},
		{"no perf", ontap.ClusterStatus{Objects: 10, NoPerf: true, Note: "x"}, 0.5},
		{"empty cluster", ontap.ClusterStatus{}, 1},
	} {
		if got := progressOf(tc.c); got < tc.want-1e-9 || got > tc.want+1e-9 {
			t.Errorf("%s: progress %v, want %v", tc.name, got, tc.want)
		}
	}
	recordHarvestClusters([]ontap.ClusterStatus{{Cluster: "na-dur", Objects: 3}}, 1500*time.Millisecond)
	var b bytes.Buffer
	metrics.WritePrometheus(&b)
	if !strings.Contains(b.String(), `sanset_pull_duration_seconds{source="harvest",instance="na-dur"} 1.5`) {
		t.Error("harvest row has no real duration")
	}
}
