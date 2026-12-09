package sim

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// PowerFlex fault modes: answers as real gateways send them, not as the API
// reference shows them (docs/simulation.md).
const (
	// FaultPFOddTypes: every Gen1 system sends numbers as strings and floats:
	// sizeInKb "104857600", sparePercentage "13", maxCapacityInKb as 1.7e+08,
	// statistics *InKb as "1,234" and BWC windows as {"numOccured":"12",...}.
	// Same values: the collector must read the same numbers as without it.
	FaultPFOddTypes = "pflex-odd-types"
	// FaultPFBadItem: pflex-01 sends one volume whose sizeInKb is "N/A", one
	// volume object that does not decode (name is an object), an SDC with no
	// name, a volume with numSeconds 0 in its write window and a pool with
	// degraded capacity "N/A" and used capacity null.
	FaultPFBadItem = "pflex-bad-item"
	// FaultPFGen2Nulls: 5.x /dtapi answers carry two timestamps as epoch
	// milliseconds and a null as each metric's newest value.
	FaultPFGen2Nulls = "pflex-gen2-nulls"
)

func init() {
	FaultModes = append(FaultModes, FaultPFOddTypes, FaultPFBadItem, FaultPFGen2Nulls)
}

// pfOddVolume changes one volume object of the Volume list (n: its index).
func (e *Estate) pfOddVolume(idx, n int, m map[string]any) {
	if e.Fault(FaultPFOddTypes) {
		m["sizeInKb"] = fmt.Sprint(m["sizeInKb"])
	}
	if e.Fault(FaultPFBadItem) && idx == 0 && n == 1 {
		m["sizeInKb"] = "N/A"
	}
}

// pfBadVolumes is the extra volume object that does not decode (pflex-bad-item, pflex-01).
func (e *Estate) pfBadVolumes(idx int) []any {
	if !e.Fault(FaultPFBadItem) || idx != 0 {
		return nil
	}
	return []any{map[string]any{"id": PFVolumeID(idx, 9999), "name": map[string]any{"broken": true}, "sizeInKb": 1}}
}

// pfOddPools: the pool list with sparePercentage as a string; nil when off.
func (e *Estate) pfOddPools(pool string) []any {
	if !e.Fault(FaultPFOddTypes) {
		return nil
	}
	return []any{map[string]any{"id": pool, "name": "SP-SSD-1", "protectionDomainId": "pd01", "sparePercentage": strconv.Itoa(pflexSparePct)}}
}

// pfOddList changes the SDC or Device list in place.
func (e *Estate) pfOddList(idx int, list []any) {
	for i, x := range list {
		m, _ := x.(map[string]any)
		if m == nil {
			continue
		}
		if v, ok := m["maxCapacityInKb"].(int64); ok && e.Fault(FaultPFOddTypes) {
			m["maxCapacityInKb"] = float64(v) // 1.7895697e+08 in JSON
		}
		if _, sdc := m["sdcIp"]; sdc && i == 0 && idx == 0 && e.Fault(FaultPFBadItem) {
			m["name"] = nil
		}
	}
}

// pfOddStats changes one object's statistics (typ: Volume, StoragePool, ...).
func (e *Estate) pfOddStats(idx int, typ, id string, props map[string]any, firstVol, firstPool bool) {
	if e.Fault(FaultPFOddTypes) {
		for k, v := range props {
			switch x := v.(type) {
			case map[string]any:
				for f, n := range x {
					x[f] = fmt.Sprint(n)
				}
			case int64:
				props[k] = commas(x)
			}
		}
	}
	if !e.Fault(FaultPFBadItem) || idx != 0 {
		return
	}
	if typ == "Volume" && firstVol {
		if _, ok := props["userDataWriteBwc"]; ok {
			props["userDataWriteBwc"] = map[string]any{"numOccured": 0, "numSeconds": 0, "totalWeightInKb": 0}
		}
	}
	if typ == "StoragePool" && firstPool {
		for k := range props {
			switch k {
			case "degradedHealthyCapacityInKb":
				props[k] = "N/A"
			case "capacityInUseInKb":
				props[k] = nil
			}
		}
	}
}

// commas prints 1234567 as "1,234,567".
func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// pf5Nulls is a /dtapi answer with epoch-millisecond timestamps and a null
// newest value for each metric (pflex-gen2-nulls); nil when off.
func (e *Estate) pf5Nulls(typ string, now time.Time, resources any) map[string]any {
	if !e.Fault(FaultPFGen2Nulls) {
		return nil
	}
	b, _ := json.Marshal(resources)
	var rs []map[string]any
	json.Unmarshal(b, &rs)
	for _, r := range rs {
		ms, _ := r["metrics"].([]any)
		for _, m := range ms {
			if mm, ok := m.(map[string]any); ok {
				vals, _ := mm["values"].([]any)
				mm["values"] = append(vals, nil)
			}
		}
	}
	return map[string]any{"format": "ID_TIMESTAMP_METRIC", "resource_type": typ,
		"timestamps": []int64{now.Add(-20 * time.Second).UnixMilli(), now.UnixMilli()}, "resources": rs}
}
