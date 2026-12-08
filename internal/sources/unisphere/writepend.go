package unisphere

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// Write pending and SRDF/S cost for the slow-VM diagnosis.
//
// Array category (one call per array per cycle): the share of cache held by
// writes not yet destaged. Near the array's write-pending limit PowerMax
// delays host writes. RDFS category (one call per array with a synchronous
// or Metro RDF group): the time a write waits for the remote array.
// Key names are site assumptions, checked by the probe's field check; the
// first key present wins. Only these fields are kept.
var (
	ArrayWPKeys = map[string][]string{
		"sanset_powermax_array_percent_cache_wp": {"PercentCacheWP", "PercentWP", "WPPercent"},
		"sanset_powermax_array_wp_count":         {"WPCount", "WritePendingCount", "SystemWPCount"},
	}
	RDFSKeys = map[string][]string{
		"sanset_powermax_rdfs_response_time": {"ResponseTime", "AverageIOServiceTime", "AvgIOServiceTime", "WriteResponseTime"},
	}
)

// HasSync reports whether any RDF group writes synchronously (SRDF/S or
// SRDF/Metro): every host write then waits for the remote array.
func (r Replication) HasSync() bool {
	for _, g := range r.Groups {
		if g.Metro {
			return true
		}
		for _, m := range strings.Split(strings.ToLower(g.Mode), ",") {
			if m = strings.TrimSpace(m); m == "synchronous" || m == "active" {
				return true
			}
		}
	}
	return false
}

// pickSamples keeps only the named fields of a category answer, at the
// source interval time, newer than after. idLabel names the instance id
// (array for Array, rdf_group for RDFS).
func pickSamples(instance, array, idLabel string, keys map[string][]string, m CategoryMetrics, after time.Time) ([]metrics.Sample, time.Time) {
	var out []metrics.Sample
	var newest time.Time
	for _, inst := range m.MetricInstances {
		for _, row := range inst.Metrics {
			low := make(map[string]json.RawMessage, len(row))
			for k, v := range row {
				low[strings.ToLower(k)] = v
			}
			var ms int64
			if json.Unmarshal(low["timestamp"], &ms) != nil || ms == 0 {
				continue
			}
			ts := time.UnixMilli(ms).UTC()
			if !ts.After(after) {
				continue
			}
			got := false
			for name, alts := range keys {
				for _, k := range alts {
					var f float64
					if v, ok := low[strings.ToLower(k)]; ok && json.Unmarshal(v, &f) == nil {
						out = append(out, metrics.NewSample(name, f, ts,
							metrics.L("instance", instance), metrics.L("array", array), metrics.L(idLabel, inst.ID)))
						got = true
						break
					}
				}
			}
			if got && ts.After(newest) {
				newest = ts
			}
		}
	}
	return out, newest
}
