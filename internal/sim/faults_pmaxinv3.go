package sim

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
)

// PowerMax inventory fault modes, round 3: the enhanced API's real shapes
// (docs/vendor/powermax-inventory.md). Both hit unisphere-1, every array.
const (
	// FaultUniPaging: enhanced-API lists (volumes, storage-groups, ports,
	// masking-views, port-groups, hosts, host-groups) answer in pages,
	// {"<objects>": [...], "paging": {"resume_token", "total_instances",
	// "remaining_instances"}}; the next page is the same URL plus
	// &resume_token= (gopowermax v2.15.0 types/v100/volume.go VolumePaging).
	FaultUniPaging = "unisphere-paging"
	// FaultUniStrictSelect: the volumes list refuses (400, the vendor error
	// body) a select naming an attribute the 10.1-10.3 metadata does not
	// list (allocated_percent is not one), answers only the attributes
	// selected, with effective_used_capacity_gb and no allocated_percent,
	// and serves /systems/volumes/metadata (PyU4V 10.3.0.0 VOLUMES_METADATA).
	FaultUniStrictSelect = "unisphere-strict-select"
)

func init() { FaultModes = append(FaultModes, FaultUniPaging, FaultUniStrictSelect) }

// uniVolumeAttrs are the top-level volume attributes of the enhanced API
// (PyU4V 10.1.0.2..10.3.0.0 utils/constants.py VOLUMES_METADATA).
var uniVolumeAttrs = []string{"id", "resource_type", "type", "system", "emulation", "status", "identifier", "ssid", "nguid",
	"wwn", "effective_wwn", "has_effective_wwn", "mobility_id_enabled", "encapsulated", "snapvx_source", "snapvx_target",
	"num_of_storage_groups", "storage_groups", "num_of_masking_views", "masking_views", "uuid", "last_update_time_ms",
	"masking_view_last_update_time_ms", "num_of_initiators", "num_of_snapshots", "snapshots", "cap_gb", "tracks", "track_size",
	"num_of_clones", "clones", "num_of_rdf_infos", "rdf_infos", "cap_tb", "cap_mb", "cap_cyl", "unreducible_data_gb",
	"data_reduction_ratio_to_one", "data_reduction_enabled", "effective_used_capacity_gb", "srp"}

var uniListObjects = []string{"volumes", "storage-groups", "ports", "masking-views", "port-groups", "hosts", "host-groups"}

// uniInv3 wraps unisphere-1's handler (inner, or mux when inner is nil)
// for the modes above; nil when none applies.
func (e *Estate) uniInv3(idx int, inner, mux http.Handler) http.Handler {
	if idx != 0 || !e.Fault(FaultUniPaging) && !e.Fault(FaultUniStrictSelect) {
		return nil
	}
	next := mux
	if inner != nil {
		next = inner
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if e.Fault(FaultUniStrictSelect) && p == "/univmax/rest/v1/systems/volumes/metadata" {
			md := []any{}
			for _, a := range uniVolumeAttrs {
				md = append(md, map[string]any{"name": a, "type": "String", "required": a == "id"})
			}
			writeJSON(w, md)
			return
		}
		const pre = "/univmax/rest/v1/systems/"
		rest, isSys := strings.CutPrefix(p, pre)
		parts := strings.Split(rest, "/")
		if !isSys || r.Method != http.MethodGet || len(parts) != 2 || !slices.Contains(uniListObjects, parts[1]) {
			next.ServeHTTP(w, r)
			return
		}
		obj := parts[1]
		q := r.URL.Query()
		var sel []string
		if s := q.Get("select"); s != "" {
			sel = strings.Split(s, ",")
		}
		if e.Fault(FaultUniStrictSelect) && obj == "volumes" {
			for _, s := range sel {
				top, _, _ := strings.Cut(s, ".")
				if !slices.Contains(uniVolumeAttrs, top) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprintf(w, `{"message":"Invalid select attribute: %s (sansim unisphere-strict-select)","httpStatusCode":400,"errorCode":0}`, s)
					return
				}
			}
		}
		// Ask the inner server for the whole list, then shape and page it.
		r2 := r.Clone(r.Context())
		q2 := r2.URL.Query()
		q2.Del("resume_token")
		r2.URL.RawQuery = q2.Encode()
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r2)
		var body any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || strings.TrimSpace(rec.Body.String()) == "[]" {
			copyRec(w, rec, rec.Body.Bytes())
			return
		}
		key := strings.ReplaceAll(obj, "-", "_")
		var list []any
		switch t := body.(type) {
		case []any:
			list = t
		case map[string]any:
			for k, v := range t {
				if l, ok := v.([]any); ok {
					list, key = l, k
				}
			}
		}
		if e.Fault(FaultUniStrictSelect) && obj == "volumes" {
			for i, x := range list {
				it, ok := x.(map[string]any)
				if !ok {
					continue
				}
				if pct, ok := it["allocated_percent"].(float64); ok {
					if gb, ok := it["cap_gb"].(float64); ok {
						it["effective_used_capacity_gb"] = gb * pct / 100
					}
				}
				delete(it, "allocated_percent")
				if len(sel) > 0 {
					keep := map[string]any{}
					for _, s := range sel {
						top, _, _ := strings.Cut(s, ".")
						if v, ok := it[top]; ok {
							keep[top] = v
						}
					}
					list[i] = keep
				}
			}
		}
		if !e.Fault(FaultUniPaging) {
			writeJSON(w, map[string]any{key: list})
			return
		}
		size := min(max(len(list)/3+1, 1), 1000)
		off := 0
		if tok := q.Get("resume_token"); tok != "" {
			n, err := strconv.Atoi(strings.TrimPrefix(tok, "sim-"))
			if err != nil || n < 0 || n > len(list) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"message":"Invalid or expired resume_token (sansim unisphere-paging)","httpStatusCode":400,"errorCode":0}`)
				return
			}
			off = n
		}
		end := min(off+size, len(list))
		paging := map[string]any{"total_instances": len(list), "remaining_instances": len(list) - end}
		if end < len(list) {
			paging["resume_token"] = "sim-" + strconv.Itoa(end)
		}
		writeJSON(w, map[string]any{key: list[off:end], "paging": paging})
	})
}
