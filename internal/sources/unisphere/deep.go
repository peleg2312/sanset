package unisphere

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
)

// Where inside a PowerMax the time goes (docs/diagnosis.md, "PowerMax: inside
// the array"). Every name below is in PyU4V 10.5.0.1
// PyU4V/utils/performance_category_map.py (docs/vendor/powermax-performance.md);
// "All" means the name is only in the full answer (metric_type=All, which the
// collector asks by default), not in the KPI one a slow array falls back to.
//
// StorageGroup and Array are read every cycle already: their extra fields
// cost no call. BEDirector and DiskGroup are one call per array per cycle,
// RDFDirector one per array with a synchronous or Metro RDF group. Best
// effort: a refused category (4xx) is not asked again for a day on that array.
var (
	// SGDeepKeys: StorageGroup fields kept for the diagnosis (first name present wins).
	SGDeepKeys = map[string][]string{
		"sanset_powermax_storage_group_read_hit_percent":        {"PercentReadHit"},                               // All
		"sanset_powermax_storage_group_read_miss_response_time": {"ReadMissResponseTime"},                         // All, ms
		"sanset_powermax_storage_group_qos_delay_per_io":        {"AvgQOSDelayPerIO", "AvgQoSDelayPerIO"},         // KPI, ms the host I/O limit adds
		"sanset_powermax_storage_group_write_paced_delay":       {"AvgWritePacedDelay", "AvgWritePacingDelay"},    // KPI, ms SRDF/A write pacing adds
		"sanset_powermax_storage_group_wp_count":                {"WPCount"},                                      // KPI, slots
		"sanset_powermax_storage_group_max_wp_threshold":        {"MaxWPThreshold"},                               // All, slots
		"sanset_powermax_storage_group_xcopy_mb":                {"VAAIXCopyMB"},                                  // All
		"sanset_powermax_storage_group_compressed_percent":      {"PercentCompressedTracks", "PercentCompressed"}, // All
	}
	// sgReadParts: the read hit share worked out when PercentReadHit is not sent (All).
	sgReadParts = []string{"HostReadHits", "HostReads"}

	// ArrayDeepKeys: Array fields beside write pending (ArrayWPKeys).
	ArrayDeepKeys = map[string][]string{
		"sanset_powermax_array_system_wp_events":    {"SystemWPEvents"},   // KPI: times the array hit its write-pending limit
		"sanset_powermax_array_device_wp_events":    {"DeviceWPEvents"},   // All: times a device hit its own limit
		"sanset_powermax_array_system_max_wp_limit": {"SystemMaxWPLimit"}, // KPI: the limit, in slots like WPCount
	}
	// BEDirKeys: back-end directors (the engines' drive side).
	BEDirKeys = map[string][]string{
		"sanset_powermax_be_director_percent_busy":    {"PercentBusy"},
		"sanset_powermax_be_director_reqs":            {"Reqs", "IOs"},
		"sanset_powermax_be_director_compressed_reqs": {"CompressedReqs"}, // All
	}
	// DiskGroupKeys: the drives, per disk group.
	DiskGroupKeys = map[string][]string{
		"sanset_powermax_disk_group_response_time":      {"ResponseTime"},
		"sanset_powermax_disk_group_read_response_time": {"ReadResponseTime"},
		"sanset_powermax_disk_group_percent_busy":       {"PercentBusy"},
	}
	// RDFDirKeys: the directors that carry SRDF to the remote array.
	RDFDirKeys = map[string][]string{
		"sanset_powermax_rdf_director_percent_busy":    {"PercentBusy"},
		"sanset_powermax_rdf_director_io_service_time": {"AvgIOServiceTime"},
	}
	// FEPortDeep: FE port fields stored under their own names by toSamples.
	FEPortDeep = []string{"AvgIOSize"} // KPI, KB per I/O: sanset_powermax_fe_port_avg_io_size
)

// deepKeys is the key map of a category the deep pass reads, or nil.
func deepKeys(cat string) map[string][]string {
	switch cat {
	case "StorageGroup":
		return SGDeepKeys
	case "Array":
		return ArrayDeepKeys
	case "BEDirector":
		return BEDirKeys
	case "DiskGroup":
		return DiskGroupKeys
	case "RDFDirector":
		return RDFDirKeys
	}
	return nil
}

// sgDeepOnly: StorageGroup fields decoded for sgDeepSamples only (not stored
// under their raw name by toSamples, not asked by the classic API).
var sgDeepOnly = map[string]bool{}

func init() {
	for _, alts := range SGDeepKeys {
		for _, k := range alts {
			sgDeepOnly[strings.ToLower(k)] = true
		}
	}
	for _, k := range sgReadParts {
		if !slices.ContainsFunc(CategoryKeep["StorageGroup"], func(x string) bool { return strings.EqualFold(x, k) }) {
			sgDeepOnly[strings.ToLower(k)] = true
		}
	}
	for k := range sgDeepOnly {
		CategoryKeep["StorageGroup"] = append(CategoryKeep["StorageGroup"], k)
	}
	sort.Strings(CategoryKeep["StorageGroup"][len(CategoryKeep["StorageGroup"])-len(sgDeepOnly):])
	CategoryKeep["FEPort"] = append(CategoryKeep["FEPort"], FEPortDeep...)
}

// deepOnly: a field kept only for the deep pass (toSamples and the classic API skip it).
func deepOnly(category, field string) bool {
	return category == "StorageGroup" && sgDeepOnly[strings.ToLower(field)]
}

// sgDeepSamples: the deep StorageGroup fields of every row newer than after,
// plus the read hit share from HostReadHits / HostReads when PercentReadHit is not sent.
func sgDeepSamples(instance, array string, m CategoryMetrics, after time.Time) []metrics.Sample {
	out, _ := pickSamples(instance, array, "id", SGDeepKeys, m, after)
	have := map[string]bool{}
	for _, s := range out {
		if s.Name == "sanset_powermax_storage_group_read_hit_percent" {
			have[sampleLabel(s, "id")+"@"+s.Time.String()] = true
		}
	}
	for _, inst := range m.MetricInstances {
		for _, row := range inst.Metrics {
			low := make(map[string]json.RawMessage, len(row))
			for k, v := range row {
				low[strings.ToLower(k)] = v
			}
			ts, ok := perfTime(low["timestamp"])
			if !ok || !ts.After(after) || have[inst.ID+"@"+ts.String()] {
				continue
			}
			hits, ok1, _ := perfValue(low["hostreadhits"])
			reads, ok2, _ := perfValue(low["hostreads"])
			if !ok1 || !ok2 || reads <= 0 {
				continue
			}
			out = append(out, metrics.NewSample("sanset_powermax_storage_group_read_hit_percent", min(100, 100*hits/reads), ts,
				metrics.L("instance", instance), metrics.L("array", array), metrics.L("id", inst.ID)))
		}
	}
	return out
}

func sampleLabel(s metrics.Sample, name string) string {
	for _, l := range s.Labels {
		if l.Name == name {
			return l.Value
		}
	}
	return ""
}

// deepPick: the extra fields of a category the collector already reads
// (Array). Other categories are picked with their own key map.
func deepPick(instance, array, cat string, m CategoryMetrics, after time.Time) []metrics.Sample {
	if cat != "Array" {
		return nil
	}
	out, _ := pickSamples(instance, array, "id", ArrayDeepKeys, m, after)
	return out
}

// Refused categories, per source and array: not asked again for deepOffFor.
var (
	deepMu  sync.Mutex
	deepOff = map[string]time.Time{}
)

const deepOffFor = 24 * time.Hour

// deepOn: the category may be asked on this array now.
func deepOn(source, array, cat string) bool {
	deepMu.Lock()
	defer deepMu.Unlock()
	at, ok := deepOff[source+"|"+array+"|"+cat]
	return !ok || time.Since(at) >= deepOffFor
}

// deepNoteErr remembers a refused deep category (4xx but 429): this
// Unisphere or array does not serve it, so it is not asked for a day.
func deepNoteErr(source, array, cat string, err error) {
	if deepKeys(cat) == nil || cat == "StorageGroup" || cat == "Array" {
		return
	}
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code >= 400 && se.Code < 500 && se.Code != http.StatusTooManyRequests {
		deepMu.Lock()
		deepOff[source+"|"+array+"|"+cat] = time.Now()
		deepMu.Unlock()
	}
}

// deepFields lists, for one category answer, the metric names found and
// missing among its deep keys (the first alternative stands for a missing one).
func deepFields(cat string, m CategoryMetrics) (found, missing []string) {
	keys := deepKeys(cat)
	if keys == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	for _, inst := range m.MetricInstances {
		for _, row := range inst.Metrics {
			for k := range row {
				seen[strings.ToLower(k)] = true
			}
		}
	}
	for _, alts := range keys {
		hit := ""
		for _, k := range alts {
			if seen[strings.ToLower(k)] {
				hit = k
				break
			}
		}
		if hit != "" {
			found = append(found, hit)
		} else {
			missing = append(missing, alts[0])
		}
	}
	sort.Strings(found)
	sort.Strings(missing)
	return found, missing
}

// deepFieldCheck is the probe's field check of one category answer.
func deepFieldCheck(rec *probe.Recorder, array, cat string, m CategoryMetrics) {
	found, missing := deepFields(cat, m)
	if len(found)+len(missing) == 0 || m.Instances() == 0 {
		return
	}
	name := array + " perf " + cat + " diagnosis fields"
	if len(missing) == 0 {
		rec.R.Check(probe.OK, name, strings.Join(found, ", "))
		return
	}
	rec.R.Check(probe.Warn, name, fmt.Sprintf("not sent: %s (the slow-VM diagnosis leaves those checks out); sent: %s",
		strings.Join(missing, ", "), strings.Join(found, ", ")))
}

// probeDeep asks the categories only the diagnosis reads, as the collector does.
func (c *Client) probeDeep(rec *probe.Recorder, ask func(cat string) (CategoryMetrics, error), array string, sync bool) {
	cats := []string{"BEDirector", "DiskGroup"}
	if sync {
		cats = append(cats, "RDFDirector")
	}
	for _, cat := range cats {
		if slices.Contains(c.src.Unisphere.Categories, cat) {
			continue
		}
		rec.Step(array+" perf "+cat+" (slow-VM diagnosis)", func() (int, error) {
			m, err := ask(cat)
			if err != nil {
				rec.R.Check(probe.Warn, array+" perf "+cat, "not read ("+err.Error()+"): the diagnosis leaves "+cat+" out; the collector asks again in a day")
				return 0, nil // best effort, never fails the probe
			}
			deepFieldCheck(rec, array, cat, m)
			return m.Instances(), nil
		})
	}
}
