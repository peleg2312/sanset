package sim

// The Dell gaps round in sansim, so full-scale runs exercise it:
//
//   - Unisphere /system/alert (list with created_date_milliseconds and
//     acknowledged filters, detail per id): server 0 has a failed director, a
//     failed drive and an SRP warning; every server a few minor alerts.
//   - SRP answers carry srp_efficiency and the snapshot keys.
//   - PowerFlex System carries mdmCluster (system 1 degraded), SDSs their
//     maintenanceState (one in maintenance on system 0), disks their
//     errorState (one error on system 0), SDSs and MDMs their versions.
//
// Added by wrapping the server's answers (uniGaps, pfGaps), so the shared
// handlers in servers.go keep their lines.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"
)

type simAlert struct {
	id, array, sev, obj, objType, text string
	created                            time.Time
}

// uniAlerts are server idx's alerts, raised relative to the estate's start.
func (e *Estate) uniAlerts(idx int, arrays []int) []simAlert {
	if len(arrays) == 0 {
		return nil
	}
	base := time.Now().Truncate(time.Hour).Add(-6 * time.Hour)
	a0 := e.ArrayIDs[arrays[0]]
	out := []simAlert{
		{fmt.Sprintf("a%d-minor-1", idx), a0, "MINOR", "", "Array", "Array time differs from the NTP server by 2 s", base.Add(-48 * time.Hour)},
	}
	if idx == 0 {
		out = append(out,
			simAlert{"a0-dir", a0, "CRITICAL", "FA-2D", "Director", "Director FA-2D is offline", base.Add(time.Hour)},
			simAlert{"a0-drive", a0, "FATAL", "1A:C5", "Disk", "Drive 1A:C5 failed; sparing in progress", base.Add(2 * time.Hour)})
		if len(arrays) > 1 {
			out = append(out, simAlert{"a0-srp", e.ArrayIDs[arrays[1]], "WARNING", "SRP_1", "SRP", "SRP_1 subscribed capacity above 120%", base.Add(3 * time.Hour)})
		}
	}
	return out
}

// uniAlertRoutes serves /system/alert under every API version the server knows.
func (e *Estate) uniAlertRoutes(mux *http.ServeMux, idx int, arrays []int) {
	alerts := e.uniAlerts(idx, arrays)
	mux.HandleFunc("GET /univmax/restapi/{ver}/system/alert", func(w http.ResponseWriter, r *http.Request) {
		cut := int64(0)
		if c := r.URL.Query().Get("created_date_milliseconds"); c != "" {
			n, err := strconv.ParseInt(strings.TrimLeft(c, "<>="), 10, 64)
			if err != nil {
				http.Error(w, `{"message":"invalid created_date_milliseconds"}`, http.StatusBadRequest)
				return
			}
			cut = n
		}
		ids := []string{}
		for _, a := range alerts {
			if a.created.UnixMilli() > cut {
				ids = append(ids, a.id)
			}
		}
		writeJSON(w, map[string]any{"alertId": ids, "num_of_alerts": len(ids)})
	})
	mux.HandleFunc("GET /univmax/restapi/{ver}/system/alert/{id}", func(w http.ResponseWriter, r *http.Request) {
		for _, a := range alerts {
			if a.id == r.PathValue("id") {
				writeJSON(w, map[string]any{"alertId": a.id, "state": "NEW", "severity": a.sev, "type": "ARRAY", "array": a.array, "object": a.obj,
					"object_type": a.objType, "created_date": a.created.Format("Jan-02-2006 15:04:05"), "created_date_milliseconds": a.created.UnixMilli(),
					"description": a.text, "acknowledged": "No"})
				return
			}
		}
		http.NotFound(w, r)
	})
}

// rewrite runs h and lets edit change a JSON answer of the paths it takes.
func rewrite(h http.Handler, take func(path string) bool, edit func(r *http.Request, v any) any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !take(r.URL.Path) {
			h.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var v any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			for k, vs := range rec.Header() {
				w.Header()[k] = vs
			}
			w.WriteHeader(rec.Code)
			w.Write(rec.Body.Bytes())
			return
		}
		var buf bytes.Buffer
		json.NewEncoder(&buf).Encode(edit(r, v))
		w.Header().Set("Content-Type", "application/json")
		w.Write(buf.Bytes())
	})
}

// uniGaps adds the alert routes and the SRP efficiency keys.
func (e *Estate) uniGaps(idx int, arrays []int, mux *http.ServeMux) http.Handler {
	e.uniAlertRoutes(mux, idx, arrays)
	return rewrite(mux, func(p string) bool {
		return strings.Contains(p, "/sloprovisioning/symmetrix/") && strings.Contains(p, "/srp/")
	},
		func(r *http.Request, v any) any {
			m, ok := v.(map[string]any)
			if !ok {
				return v
			}
			id := r.URL.Path
			m["srp_efficiency"] = map[string]any{"compression_state": "Enabled", "data_reduction_ratio_to_one": 1.5 + 2*noise(id+"drr", 0),
				"overall_efficiency_ratio_to_one": 4 + 3*noise(id+"eff", 0), "data_reduction_enabled_percent": 92.0}
			if c, ok := m["srp_capacity"].(map[string]any); ok {
				if used, ok := c["usable_used_tb"].(float64); ok {
					c["snapshot_modified_tb"] = used * 0.05
					c["snapshot_total_tb"] = used * 0.9
					c["subscribed_allocated_tb"] = used * 2
					c["effective_used_capacity_percent"] = 55.0
				}
			}
			return m
		})
}

// pfGaps adds the MDM cluster, SDS maintenance and disk error fields.
func (e *Estate) pfGaps(idx int, mux *http.ServeMux) http.Handler {
	ver := "R4_6.0.0"
	if idx%3 == 0 {
		ver = "R3_6.700.0"
	}
	return e.pfRisk(idx, rewrite(mux, func(p string) bool { // pool settings, maintenance type, limit faults (dellrisk.go)
		return p == "/api/types/System/instances" || p == "/api/types/Sds/instances" || p == "/api/types/Device/instances"
	}, func(r *http.Request, v any) any {
		l, ok := v.([]any)
		if !ok {
			return v
		}
		for i, x := range l {
			m, ok := x.(map[string]any)
			if !ok {
				continue
			}
			switch r.URL.Path {
			case "/api/types/System/instances":
				state, good := "ClusteredNormal", 3
				if idx == 1 {
					state, good = "ClusteredDegraded", 2
				}
				node := map[string]any{"versionInfo": ver}
				m["mdmCluster"] = map[string]any{"clusterState": state, "clusterMode": "ThreeNodes", "goodNodesNum": good, "goodReplicasNum": 2,
					"master": node, "slaves": []any{node}, "tieBreakers": []any{node}}
			case "/api/types/Sds/instances":
				m["maintenanceState"], m["softwareVersionInfo"] = "NoMaintenance", ver
				if idx == 0 && i == 2 {
					m["maintenanceState"] = "InMaintenance"
				}
			case "/api/types/Device/instances":
				m["errorState"], m["deviceState"] = "NoError", "Normal"
				if idx == 0 && i == 7 {
					m["errorState"] = "MediumError"
				}
			}
		}
		return l
	}))
}
