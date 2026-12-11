package unisphere

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// Service level (SLO) of each storage group, read in the same hourly
// enhanced storage-group select as the host I/O limits (iolimit.go): no
// extra call.
//
// Field name is NOT verified against a live Unisphere 10.1/10.2: the classic
// sloprovisioning storage group carries "slo" (and "srp", "workload"); the
// enhanced list is assumed to call it "service_level". The parser takes
// service_level, slo, serviceLevel and sloId, flat or nested under
// "service_level"/"slo" objects with a name/id. A server that refuses the
// field drops it from the select (site303.go) and the page says the level is
// not read.
var sloFields = []string{"service_level"}

// SGLevel is one storage group's service level ("Diamond", "Optimized" ...).
type SGLevel struct {
	SG, SLO string
}

// parseSGLevels returns the groups with a service level and whether any item
// carried a service level field at all.
func parseSGLevels(raw json.RawMessage) ([]SGLevel, bool) {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return nil, false
		}
		for _, v := range obj {
			if json.Unmarshal(v, &items) == nil {
				break
			}
		}
	}
	seen := false
	var out []SGLevel
	for _, it := range items {
		id := strOf(it["id"])
		if id == "" {
			id = strOf(it["storageGroupId"])
		}
		if id == "" {
			continue
		}
		for _, k := range []string{"service_level", "slo", "serviceLevel", "sloId", "service_level_id"} {
			v, ok := it[k]
			if !ok {
				continue
			}
			seen = true
			name := strOf(v)
			if m, isMap := v.(map[string]any); isMap {
				for _, nk := range []string{"name", "id", "service_level_id", "sloId"} {
					if name = strOf(m[nk]); name != "" {
						break
					}
				}
			}
			if name != "" && !strings.EqualFold(name, "none") {
				out = append(out, SGLevel{SG: id, SLO: name})
			}
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SG < out[j].SG })
	return out, seen
}

// sloSamples: sanset_powermax_storage_group_slo_info{array, id, slo} = 1,
// re-emitted every cycle like the rest of the inventory.
func sloSamples(instance, array string, ls []SGLevel, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	for _, l := range ls {
		out = append(out, metrics.NewSample("sanset_powermax_storage_group_slo_info", 1, now,
			metrics.L("instance", instance), metrics.L("array", array), metrics.L("id", l.SG), metrics.L("slo", l.SLO)))
	}
	return out
}
