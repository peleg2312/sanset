package sim

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
)

// FaultUniClassicOnly: unisphere-1 is a Unisphere 9.2 (version T9.2.1.6,
// api_version 92): no enhanced API (every /univmax/rest/v1 path answers 303
// with no Location), no sloprovisioning array list or detail (404; the list
// and detail are under system/symmetrix, PyU4V common.get_array_list), the
// devices and storage groups through the classic sloprovisioning API (volume
// list as an iterator, one GET per device, storagegroup id list), and the
// performance numbers through POST /performance/{Category}/keys and /metrics
// (PyU4V 9.2.1.6 performance.py).
const FaultUniClassicOnly = "unisphere-classic-only"

func init() { FaultModes = append(FaultModes, FaultUniClassicOnly) }

// uniClassicOnly wraps unisphere-1's base handler h.
func (e *Estate) uniClassicOnly(h http.Handler) http.Handler {
	ask := func(path string) (int, []byte) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code, w.Body.Bytes()
	}
	const (
		classic = "/univmax/restapi/92/"
		enh     = "/univmax/rest/v1/systems/"
		pageSz  = 100
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/univmax/restapi/version":
			writeJSON(w, map[string]any{"version": "T9.2.1.6", "api_version": "92", "supported_api_versions": []string{"92"}})
			return
		case strings.HasPrefix(p, "/univmax/rest/v1/"):
			w.WriteHeader(http.StatusSeeOther)
			w.Write([]byte("Couldn't find resource for full path: " + p))
			return
		case p == classic+"sloprovisioning/symmetrix", strings.Count(p, "/") == 6 && strings.HasPrefix(p, classic+"sloprovisioning/symmetrix/"):
			http.NotFound(w, r)
			return
		case p == classic+"system/symmetrix":
			r.URL.Path = "/univmax/restapi/101/sloprovisioning/symmetrix"
		case strings.HasPrefix(p, classic+"system/symmetrix/") && strings.Count(p, "/") == 6:
			r.URL.Path = "/univmax/restapi/101/sloprovisioning/symmetrix/" + strings.TrimPrefix(p, classic+"system/symmetrix/")
		case strings.HasPrefix(p, classic):
			r.URL.Path = "/univmax/restapi/101/" + strings.TrimPrefix(p, classic)
			p = r.URL.Path
			if id, tail, ok := strings.Cut(strings.TrimPrefix(p, "/univmax/restapi/101/sloprovisioning/symmetrix/"), "/"); ok && strings.HasPrefix(p, "/univmax/restapi/101/sloprovisioning/") {
				switch {
				case tail == "volume":
					code, b := ask(enh + id + "/volumes?select=id")
					var l struct {
						Volumes []map[string]any `json:"volumes"`
					}
					if code != 200 || json.Unmarshal(b, &l) != nil {
						w.WriteHeader(code)
						return
					}
					res := []map[string]any{}
					for _, v := range l.Volumes {
						res = append(res, map[string]any{"volumeId": v["id"]})
					}
					first := res[:min(pageSz, len(res))]
					writeJSON(w, map[string]any{"id": "uc-vol-" + id, "count": len(res), "maxPageSize": pageSz, "expirationTime": 1,
						"resultList": map[string]any{"result": first, "from": 1, "to": len(first)}})
					return
				case strings.HasPrefix(tail, "volume/"):
					code, b := ask(enh + id + "/volumes")
					var l struct {
						Volumes []map[string]any `json:"volumes"`
					}
					if code != 200 || json.Unmarshal(b, &l) != nil {
						w.WriteHeader(code)
						return
					}
					want := strings.TrimPrefix(tail, "volume/")
					for _, v := range l.Volumes {
						if v["id"] == want {
							var sgs []string
							if l, ok := v["storage_groups"].([]any); ok {
								for _, x := range l {
									if m, ok := x.(map[string]any); ok {
										sgs = append(sgs, m["id"].(string))
									}
								}
							}
							writeJSON(w, map[string]any{"volumeId": want, "type": "TDEV", "wwn": v["wwn"], "effective_wwn": v["effective_wwn"],
								"cap_gb": v["cap_gb"], "allocated_percent": v["allocated_percent"], "storageGroupId": sgs})
							return
						}
					}
					http.NotFound(w, r)
					return
				case tail == "storagegroup":
					code, b := ask(enh + id + "/storage-groups")
					var l []map[string]any
					if code != 200 || json.Unmarshal(b, &l) != nil {
						w.WriteHeader(code)
						return
					}
					ids := []string{}
					for _, s := range l {
						ids = append(ids, s["id"].(string))
					}
					writeJSON(w, map[string]any{"storageGroupId": ids})
					return
				}
			}
		case strings.HasPrefix(p, "/univmax/restapi/common/Iterator/") && strings.HasSuffix(p, "/page"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/univmax/restapi/common/Iterator/uc-vol-"), "/page")
			code, b := ask(enh + id + "/volumes?select=id")
			var l struct {
				Volumes []map[string]any `json:"volumes"`
			}
			if code != 200 || json.Unmarshal(b, &l) != nil {
				http.NotFound(w, r)
				return
			}
			from, _ := strconv.Atoi(r.URL.Query().Get("from"))
			to, _ := strconv.Atoi(r.URL.Query().Get("to"))
			res := []map[string]any{}
			for i := from; i <= to && i <= len(l.Volumes); i++ {
				res = append(res, map[string]any{"volumeId": l.Volumes[i-1]["id"]})
			}
			writeJSON(w, map[string]any{"result": res, "from": from, "to": to})
			return
		case strings.HasPrefix(p, "/univmax/restapi/performance/") && r.Method == http.MethodPost || p == "/univmax/restapi/performance/Array/keys":
			if e.uniClassicPerf(w, r, ask) {
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// uniClassicPerf answers the classic keys and metrics calls from the
// enhanced performance answer of the same base handler.
func (e *Estate) uniClassicPerf(w http.ResponseWriter, r *http.Request, ask func(string) (int, []byte)) bool {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/univmax/restapi/performance/"), "/")
	if len(parts) != 2 {
		return false
	}
	cat, what := parts[0], parts[1]
	var body map[string]any
	if r.Method == http.MethodPost {
		json.NewDecoder(r.Body).Decode(&body)
	}
	array := ""
	if s, ok := body["symmetrixId"].(string); ok {
		array = s
	} else if what == "keys" && cat == "Array" {
		array = e.ArrayIDs[0]
	}
	enhCat := func(filter string) []map[string]any {
		q := ""
		if filter != "" {
			q = "?filter=" + url.QueryEscape(filter)
		}
		code, b := ask("/univmax/rest/v1/systems/" + array + "/performance-categories/" + cat + q)
		var out struct {
			MI []map[string]any `json:"metric_instances"`
		}
		if code != 200 || json.Unmarshal(b, &out) != nil {
			return nil
		}
		return out.MI
	}
	key := map[string][2]string{"StorageGroup": {"storageGroupInfo", "storageGroupId"}, "FEDirector": {"feDirectorInfo", "directorId"},
		"FEPort": {"fePortInfo", "portId"}, "SRP": {"srpInfo", "srpId"}, "Array": {"arrayInfo", "symmetrixId"}}[cat]
	if key[0] == "" {
		http.NotFound(w, r)
		return true
	}
	switch what {
	case "keys":
		info := []map[string]any{}
		for _, in := range enhCat("") {
			id, _ := in["id"].(string)
			if cat == "FEPort" {
				d, port, _ := strings.Cut(id, ":")
				if d != body["directorId"] {
					continue
				}
				id = port
			}
			info = append(info, map[string]any{key[1]: id})
		}
		writeJSON(w, map[string]any{key[0]: info})
	case "metrics":
		id, _ := body[key[1]].(string)
		if cat == "FEPort" {
			id = body["directorId"].(string) + ":" + body["portId"].(string)
		}
		if cat == "Array" {
			id = array
		}
		var rows []any
		for _, in := range enhCat("id in (" + id + ")") {
			if m, ok := in["metrics"].([]any); ok {
				rows = append(rows, m...)
			}
		}
		writeJSON(w, map[string]any{"count": len(rows), "maxPageSize": len(rows) + 1, "id": "", "resultList": map[string]any{"result": rows, "from": 1, "to": len(rows)}})
	default:
		return false
	}
	return true
}
