package sim

import (
	"fmt"
	"net/http"
	"strings"
)

// Unisphere fault modes (docs/simulation.md): what a real Unisphere for
// PowerMax sends that the tidy simulator did not.
const (
	// FaultUniPerfNA: on unisphere-1 the StorageGroup and FEPort answers
	// carry text numbers ("1520.5"), "NaN" and -1 (not available), and every
	// fourth instance's Timestamp as a string.
	FaultUniPerfNA = "unisphere-perf-na"
	// FaultUniStringSizes: on unisphere-1 volume cap_gb and allocated_percent
	// come as text ("1,024.00"), every 50th device "N/A"; SRP capacity as text.
	FaultUniStringSizes = "unisphere-string-sizes"
	// FaultUniArray503: the last array of unisphere-1 (when it has two or
	// more) answers 503 on every /systems/{id}/... call (offline, degraded).
	FaultUniArray503 = "unisphere-array-503"
	// FaultUniPerfRefused: the first array of unisphere-1 answers 400 "not
	// registered for performance" on every performance category.
	FaultUniPerfRefused = "unisphere-perf-refused"
	// FaultUniSGGone: unisphere-1's first array lists a storage group that
	// no longer exists (deleted after the list was made), its bulk
	// StorageGroup answer leaves out one real group, and an "id in (...)"
	// filter naming the gone group is refused with 400.
	FaultUniSGGone = "unisphere-sg-gone"
)

// SimGoneSG is the storage group unisphere-sg-gone lists but never reports.
const SimGoneSG = "SG_GONE_SIM"

func init() {
	FaultModes = append(FaultModes, FaultUniPerfNA, FaultUniStringSizes, FaultUniArray503, FaultUniPerfRefused, FaultUniSGGone)
}

// uniFaultArray is the array a Unisphere fault hits on server idx, or "".
func (e *Estate) uniFaultArray(idx int, arrays []int, mode string) string {
	if !e.Fault(mode) || len(arrays) == 0 {
		return ""
	}
	switch mode {
	case FaultUniArray503:
		if idx == 0 && len(arrays) > 1 {
			return e.ArrayIDs[arrays[len(arrays)-1]]
		}
	default: // unisphere-perf-refused, unisphere-sg-gone
		if idx == 0 {
			return e.ArrayIDs[arrays[0]]
		}
	}
	return ""
}

// uniFaultAnswer answers a /systems/{id}/... request for a faulted array
// (503 for the whole array, 400 for its performance or for a re-fetch
// naming the gone group). It reports whether it answered.
func (e *Estate) uniFaultAnswer(w http.ResponseWriter, r *http.Request, idx int, arrays []int) bool {
	id := r.PathValue("id")
	if id != "" && id == e.uniFaultArray(idx, arrays, FaultUniArray503) {
		http.Error(w, `{"message":"Symmetrix `+id+` is not available (sansim unisphere-array-503)"}`, http.StatusServiceUnavailable)
		return true
	}
	if !strings.Contains(r.URL.Path, "/performance-categories/") {
		return false
	}
	if id != "" && id == e.uniFaultArray(idx, arrays, FaultUniPerfRefused) {
		http.Error(w, `{"message":"Symmetrix `+id+` is not registered for performance data collection (sansim unisphere-perf-refused)"}`, http.StatusBadRequest)
		return true
	}
	if id != "" && id == e.uniFaultArray(idx, arrays, FaultUniSGGone) && strings.Contains(r.URL.Query().Get("filter"), SimGoneSG) {
		http.Error(w, `{"message":"Storage Group `+SimGoneSG+` cannot be found (sansim unisphere-sg-gone)"}`, http.StatusBadRequest)
		return true
	}
	return false
}

// uniSGGoneList adds the gone group to an array's storage group list.
func (e *Estate) uniSGGoneList(idx int, arrays []int, a int, list []any) []any {
	if e.ArrayIDs[a] != e.uniFaultArray(idx, arrays, FaultUniSGGone) {
		return list
	}
	return append(list, map[string]string{"id": SimGoneSG})
}

// uniSGSkip: the bulk StorageGroup answer (no id filter) leaves out the
// array's first storage group, so the collector re-fetches it by id.
func (e *Estate) uniSGSkip(idx int, arrays []int, a int, cat, id string, only map[string]bool) bool {
	if cat != "StorageGroup" || only != nil || e.ArrayIDs[a] != e.uniFaultArray(idx, arrays, FaultUniSGGone) {
		return false
	}
	ks := sortedKeys(e.SGs[a])
	return len(ks) > 0 && id == ks[0]
}

// uniPerfNA rewrites a performance row as unisphere-perf-na describes.
func (e *Estate) uniPerfNA(idx int, cat, id string, row map[string]any) map[string]any {
	if !e.Fault(FaultUniPerfNA) || idx != 0 || (cat != "StorageGroup" && cat != "FEPort") {
		return row
	}
	if v, ok := row["HostIOs"].(float64); ok {
		row["HostIOs"] = fmt.Sprintf("%.1f", v)
	}
	row["ResponseTime"] = "NaN"
	row["HostMBs"] = -1
	if fnvIdx(id, 4) == 0 {
		row["Timestamp"] = fmt.Sprint(row["Timestamp"])
	}
	return row
}

// uniStringSizes rewrites a volume list as unisphere-string-sizes describes.
func (e *Estate) uniStringSizes(idx int, list []any) {
	if !e.Fault(FaultUniStringSizes) || idx != 0 {
		return
	}
	for i, x := range list {
		v, ok := x.(map[string]any)
		if !ok {
			continue
		}
		if gb, ok := v["cap_gb"].(float64); ok {
			v["cap_gb"] = commaNum(gb)
		}
		if p, ok := v["allocated_percent"].(float64); ok {
			v["allocated_percent"] = fmt.Sprintf("%.1f", p)
		}
		if i%50 == 0 {
			v["cap_gb"], v["allocated_percent"] = "N/A", "N/A"
		}
	}
}

// uniSRPStrings answers an SRP's capacity with text numbers (unisphere-string-sizes).
func (e *Estate) uniSRPStrings(w http.ResponseWriter, idx int, a int) bool {
	if !e.Fault(FaultUniStringSizes) || idx != 0 {
		return false
	}
	var used float64
	for _, d := range e.ByArray[a] {
		used += float64(d.SizeBytes)
	}
	tb := used / (1 << 40)
	writeJSON(w, map[string]any{"srpId": "SRP_1", "srp_capacity": map[string]any{"usable_used_tb": commaNum(tb * 0.45),
		"usable_total_tb": commaNum(tb * 0.8), "subscribed_total_tb": commaNum(tb)}})
	return true
}

// commaNum writes 1234.5 as "1,234.50".
func commaNum(f float64) string {
	s := fmt.Sprintf("%.2f", f)
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String() + "." + frac
}
