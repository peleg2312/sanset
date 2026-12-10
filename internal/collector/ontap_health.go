package collector

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// HarvestSource is the source label of the per-cluster NetApp rows on
// Settings > Sources. Harvest is not a SANset source; these rows say, per
// ONTAP cluster, whether Harvest still exports it and why not fully.
const HarvestSource = "harvest"

var (
	harvestMu   sync.Mutex
	harvestSeen = map[string]bool{}
)

// recordHarvestClusters publishes each cluster's pull numbers and note. A
// cluster Harvest stopped reporting records a failed pull (its last success
// stays where it was), so its row turns failing; a cluster gone from the
// saved inventory too (dropped after ontap.MaxStale) loses its row.
func recordHarvestClusters(st []ontap.ClusterStatus, took time.Duration) {
	harvestMu.Lock()
	defer harvestMu.Unlock()
	now := map[string]bool{}
	for _, c := range st {
		now[c.Cluster] = true
		metrics.RecordPull(metrics.PullResult{Source: HarvestSource, Instance: c.Cluster, Objects: c.Objects, Calls: 0, Duration: took,
			Progress: progressOf(c), OK: !c.Down, Interval: time.Hour})
		level := "warn"
		if c.Down {
			level = "down"
		}
		metrics.SourceNote(HarvestSource, c.Cluster, level, c.Note)
		if c.Note != "" {
			slog.Warn("netapp cluster through harvest", "cluster", c.Cluster, "down", c.Down, "why", c.Note)
		}
	}
	for c := range harvestSeen {
		if !now[c] {
			metrics.SourceNote(HarvestSource, c, "", "")
			l := fmt.Sprintf(`{source=%q,instance=%q}`, HarvestSource, c)
			for _, n := range []string{"sanset_source_last_success_timestamp", "sanset_pull_objects", "sanset_pull_progress_ratio", "sanset_pull_duration_seconds",
				"sanset_pull_bytes", "sanset_pull_calls", "sanset_pull_lag_seconds", "sanset_pull_interval_seconds", "sanset_pull_failures_total",
				"sanset_pull_bytes_total", "sanset_pull_calls_total", "sanset_pull_partial"} {
				metrics.Self.UnregisterMetric(n + l)
			}
		}
	}
	harvestSeen = now
}

// progressOf: the fraction of what a cluster should give that arrived. A
// cluster Harvest stopped reporting gave nothing (0); LUNs without a serial
// count as unread; no performance series halves it (inventory only).
func progressOf(c ontap.ClusterStatus) float64 {
	if c.Down {
		return 0
	}
	p := 1.0
	if c.Objects > 0 && c.NoSerial > 0 {
		p = float64(max(c.Objects-c.NoSerial, 0)) / float64(c.Objects)
	}
	if c.NoPerf {
		p /= 2
	}
	return p
}
