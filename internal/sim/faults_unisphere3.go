package sim

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"
)

// Unisphere performance fault modes, third pass: the vendor's own shapes
// (docs/vendor/powermax-performance.md). All hit unisphere-1; -not-registered
// only its first array.
const (
	// FaultUniVolumeNested: Volume/metrics answers as gopowermax v2 and
	// csm-metrics-powermax read it: one result per device with its
	// intervals under "volumeResult" (not one flat row per interval).
	FaultUniVolumeNested = "unisphere-volume-nested"
	// FaultUniFEPortNames: FEPort rows carry IOs and MBs (the real FEPort
	// metric names, PyU4V performance_category_map), not HostIOs/HostMBs.
	FaultUniFEPortNames = "unisphere-feport-names"
	// FaultUniSlowAll: StorageGroup asked with metric_type=All waits
	// UniSlowAll even for the newest interval (134 metrics per group on a big
	// array); the KPI answer (no metric_type) is quick and, like a real one,
	// has no AllocatedCapacity.
	FaultUniSlowAll = "unisphere-slow-all"
	// FaultUniNotRegistered: the first array is not registered for
	// performance: performance/Array/registrationdetails says diagnostic
	// false and its categories answer 200 with no metric_instances.
	FaultUniNotRegistered = "unisphere-not-registered"
	// FaultUniNumericIDs: RDFS and RDFA instance ids (RDF group numbers) are JSON numbers.
	FaultUniNumericIDs = "unisphere-numeric-ids"
)

// UniSlowAll is the wait of unisphere-slow-all (tests shrink it).
var UniSlowAll = 90 * time.Second

var perf3Modes = []string{FaultUniVolumeNested, FaultUniFEPortNames, FaultUniSlowAll, FaultUniNotRegistered, FaultUniNumericIDs}

func init() {
	FaultModes = append(FaultModes, perf3Modes...)
}

// uniRegRoutes answers the performance registration of every array (PyU4V
// performance.py: performance/Array/registration and registrationdetails).
func (e *Estate) uniRegRoutes(mux *http.ServeMux, byID map[string]int, idx int, arrays []int) {
	reg := func(id string) bool {
		_, ok := byID[id]
		return ok && !(e.Fault(FaultUniNotRegistered) && idx == 0 && len(arrays) > 0 && id == e.ArrayIDs[arrays[0]])
	}
	mux.HandleFunc("GET /univmax/restapi/performance/Array/registration/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"isRegistered": reg(r.PathValue("id"))})
	})
	mux.HandleFunc("GET /univmax/restapi/performance/Array/registrationdetails/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		writeJSON(w, map[string]any{"registrationDetailsInfo": []any{map[string]any{"symmetrixId": id, "realtime": false, "diagnostic": reg(id), "collectionintervalmins": 5}}})
	})
}

// uniPerf3 wraps unisphere-1's handler (and the second-pass wrapper) when
// one of the modes above is on; nil when none applies.
func (e *Estate) uniPerf3(idx int, arrays []int, mux http.Handler) http.Handler {
	on := false
	for _, m := range perf3Modes {
		on = on || e.Fault(m)
	}
	if !on || idx != 0 || len(arrays) == 0 {
		return nil
	}
	next := mux
	if h := e.uniHunt2(idx, arrays, mux); h != nil {
		next = h
	}
	first := e.ArrayIDs[arrays[0]]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		perf := strings.Contains(p, "/performance-categories/")
		cat := p[strings.LastIndex(p, "/")+1:]
		if e.Fault(FaultUniNotRegistered) && perf && strings.Contains(p, "/systems/"+first+"/") {
			writeJSON(w, map[string]any{"id": cat, "resource_type": "performance-categories", "system": first, "metric_instances": []any{}})
			return
		}
		all := r.URL.Query().Get("metric_type") == "All"
		if e.Fault(FaultUniSlowAll) && perf && cat == "StorageGroup" && all {
			t := time.NewTimer(UniSlowAll)
			defer t.Stop()
			select {
			case <-t.C:
			case <-r.Context().Done():
				return
			}
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		var body any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			copyRec(w, rec, rec.Body.Bytes())
			return
		}
		switch {
		case e.Fault(FaultUniVolumeNested) && p == "/univmax/restapi/performance/Volume/metrics":
			body = uniVolumeNested(body)
		case perf:
			eachInstance(body, func(inst map[string]any) {
				if e.Fault(FaultUniNumericIDs) && (cat == "RDFS" || cat == "RDFA") {
					if s, ok := inst["id"].(string); ok && s != "" && strings.Trim(s, "0123456789") == "" {
						inst["id"] = json.Number(strings.TrimLeft(s, "0"))
					}
				}
				rows, _ := inst["metrics"].([]any)
				for _, x := range rows {
					row, ok := x.(map[string]any)
					if !ok {
						continue
					}
					if e.Fault(FaultUniFEPortNames) && cat == "FEPort" {
						row["IOs"], row["MBs"] = row["HostIOs"], row["HostMBs"]
						delete(row, "HostIOs")
						delete(row, "HostMBs")
					}
					if e.Fault(FaultUniSlowAll) && cat == "StorageGroup" && !all {
						delete(row, "AllocatedCapacity") // not a KPI
						delete(row, "TotalCapacity")
					}
				}
			})
		}
		b, _ := json.Marshal(body)
		copyRec(w, rec, b)
	})
}

// eachInstance calls f on every metric instance of a category answer.
func eachInstance(body any, f func(map[string]any)) {
	m, ok := body.(map[string]any)
	if !ok {
		return
	}
	l, _ := m["metric_instances"].([]any)
	for _, x := range l {
		if inst, ok := x.(map[string]any); ok {
			f(inst)
		}
	}
}

// uniVolumeNested regroups flat Volume/metrics rows per device under
// volumeResult, as gopowermax types/v100 VolumeResult.
func uniVolumeNested(body any) any {
	m, ok := body.(map[string]any)
	if !ok {
		return body
	}
	rl, _ := m["resultList"].(map[string]any)
	if rl == nil {
		return body
	}
	rows, _ := rl["result"].([]any)
	var order []string
	byDev := map[string][]any{}
	for _, x := range rows {
		row, ok := x.(map[string]any)
		if !ok {
			continue
		}
		dev, _ := row["volumeId"].(string)
		delete(row, "volumeId")
		if _, seen := byDev[dev]; !seen {
			order = append(order, dev)
		}
		byDev[dev] = append(byDev[dev], row)
	}
	out := make([]any, 0, len(order))
	for _, dev := range order {
		item := map[string]any{"volumeResult": byDev[dev], "storageGroups": ""}
		if dev != "" {
			item["volumeId"] = dev
		}
		out = append(out, item)
	}
	rl["result"] = out
	m["count"] = len(out)
	return m
}
