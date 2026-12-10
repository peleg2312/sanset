package sim

// Unisphere 10.5 mode (docs/powermax-105.md): servers chosen by
// Estate.UniVersion answer version V10.5, serve the bulk performance read
// (several categories, or every device, of one array in one call) and the
// array's FPIN notifications. The bulk answer is built from the same
// per-category and per-device answers the older path reads, so both paths
// carry identical numbers (the equality test relies on it).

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

// Uni105 says whether Unisphere server idx answers as 10.5.
func (e *Estate) Uni105(idx int) bool {
	switch e.UniVersion {
	case "10.5", "all":
		return true
	case "some", "mixed":
		return idx%2 == 1
	}
	return false
}

// uni105Wrap serves the 10.5 calls in front of the server's other routes.
func (e *Estate) uni105Wrap(idx int, inner http.Handler) http.Handler {
	if !e.Uni105(idx) {
		return inner
	}
	var arrays []int
	for a := range e.ArrayIDs {
		if a%e.Scale.Unispheres == idx {
			arrays = append(arrays, a)
		}
	}
	byID := map[string]int{}
	for _, a := range arrays {
		byID[e.ArrayIDs[a]] = a
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/univmax/restapi/version":
			writeJSON(w, map[string]any{"version": "V10.5.0.12", "api_version": "105",
				"supported_api_versions": []string{"105", "104", "103", "102", "101", "100"}})
			return
		case strings.HasPrefix(p, "/univmax/restapi/105/"):
			// The classic routes of this fake are registered under 101.
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/univmax/restapi/101/" + strings.TrimPrefix(p, "/univmax/restapi/105/")
			r2.URL.RawPath = ""
			inner.ServeHTTP(w, r2)
			return
		}
		if id, ok := strings.CutPrefix(p, "/univmax/rest/v1/systems/"); ok && r.Method == http.MethodGet {
			id, rest, _ := strings.Cut(id, "/")
			a, known := byID[id]
			switch rest {
			case "performance-categories":
				if !known {
					http.NotFound(w, r)
					return
				}
				e.uniBulk(w, r, inner, a)
				return
			case "fabric-notifications":
				if !known {
					http.NotFound(w, r)
					return
				}
				e.uniFPIN(w, r, a)
				return
			}
		}
		inner.ServeHTTP(w, r)
	})
}

// uniBulk answers several categories of one array: each item is what the
// per-category call answers (same filter and metric_type), or its error.
func (e *Estate) uniBulk(w http.ResponseWriter, r *http.Request, inner http.Handler, a int) {
	q := r.URL.Query()
	cats := strings.Split(q.Get("categories"), ",")
	if q.Get("categories") == "" {
		// The bare path lists the categories, as 10.1-10.4 do.
		writeJSON(w, map[string]any{"categoryName": []string{"Array", "FEDirector", "FEPort", "SRP", "StorageGroup"}})
		return
	}
	id := e.ArrayIDs[a]
	var items []any
	for _, cat := range cats {
		cat = strings.TrimSpace(cat)
		if cat == "Volume" {
			it, err := e.uniBulkVolumes(inner, id, q.Get("filter"))
			if err != nil {
				items = append(items, map[string]any{"id": cat, "error": map[string]any{"status": 400, "message": err.Error()}})
				continue
			}
			items = append(items, it)
			continue
		}
		v := map[string][]string{}
		for _, k := range []string{"filter", "metric_type"} {
			if x := q.Get(k); x != "" {
				v[k] = []string{x}
			}
		}
		u := "/univmax/rest/v1/systems/" + id + "/performance-categories/" + cat
		if enc := encodeQ(v); enc != "" {
			u += "?" + enc
		}
		rec := httptest.NewRecorder()
		inner.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u, nil).WithContext(r.Context()))
		if rec.Code != http.StatusOK {
			items = append(items, map[string]any{"id": cat, "error": map[string]any{"status": rec.Code, "message": strings.TrimSpace(rec.Body.String())}})
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(rec.Body.Bytes(), &m) != nil {
			items = append(items, map[string]any{"id": cat, "error": map[string]any{"status": 500, "message": "not JSON"}})
			continue
		}
		it := map[string]any{"id": cat}
		if mi, ok := m["metric_instances"]; ok {
			it["metric_instances"] = mi
		} else {
			it["metric_instances"] = []any{}
		}
		if msg, ok := m["message"]; ok {
			it["message"] = msg
		}
		items = append(items, it)
	}
	writeJSON(w, map[string]any{"system": id, "resource_type": "performance-categories", "categories": items})
}

func encodeQ(v map[string][]string) string {
	var parts []string
	for _, k := range []string{"filter", "metric_type"} {
		for _, x := range v[k] {
			parts = append(parts, k+"="+urlEscape(x))
		}
	}
	return strings.Join(parts, "&")
}

func urlEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// uniBulkVolumes answers the Volume category from the per-device route
// (every device of the array, the same rows the ranged call gives), as
// metric instances. At most one hour, like the device route.
func (e *Estate) uniBulkVolumes(inner http.Handler, id, filter string) (map[string]any, error) {
	hours := 0
	if v, ok := strings.CutPrefix(strings.TrimSpace(filter), "time_range eq "); ok {
		hours, _ = strconv.Atoi(v)
	}
	if hours > 1 {
		return nil, fmt.Errorf("Volume: time_range above 1 hour is not served")
	}
	end := time.Now()
	start := end.Add(-step)
	if hours == 1 {
		start = end.Add(-time.Hour)
	}
	body, _ := json.Marshal(map[string]any{"systemId": id, "volumeStartRange": "00000", "volumeEndRange": "FFFFF",
		"startDate": start.UnixMilli(), "endDate": end.UnixMilli(), "dataFormat": "Average"})
	rec := httptest.NewRecorder()
	inner.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/univmax/restapi/performance/Volume/metrics", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		return nil, fmt.Errorf("Volume: %d %s", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	var ans struct {
		ResultList struct {
			Result []map[string]any `json:"result"`
		} `json:"resultList"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
		return nil, err
	}
	by := map[string][]any{}
	var order []string
	for _, row := range ans.ResultList.Result {
		dev, _ := row["volumeId"].(string)
		delete(row, "volumeId")
		if ts, ok := row["timestamp"]; ok {
			row["Timestamp"] = ts
			delete(row, "timestamp")
		}
		if _, ok := by[dev]; !ok {
			order = append(order, dev)
		}
		by[dev] = append(by[dev], row)
	}
	inst := make([]any, 0, len(order))
	for _, d := range order {
		inst = append(inst, map[string]any{"id": d, "metrics": by[d]})
	}
	return map[string]any{"id": "Volume", "metric_instances": inst}, nil
}

// FPINHost is the host whose fabric-A HBA the array of index a logs FPIN
// congestion notices about (the first host on that array), nil when none.
func (e *Estate) FPINHost(a int) *Host {
	for _, h := range e.Hosts {
		if h.Array == a && h.HBA[0] != "" {
			return h
		}
	}
	return nil
}

// uniFPIN lists the array's notifications in the asked window: a
// congestion notice about one host's fabric-A HBA every 5 minutes (3 of
// them, warning) and a link-integrity notice about its fabric-B HBA once an
// hour. Times are fixed on the 5-minute grid, so every read agrees.
func (e *Estate) uniFPIN(w http.ResponseWriter, r *http.Request, a int) {
	hours := 1
	if v, ok := strings.CutPrefix(r.URL.Query().Get("filter"), "time_range eq "); ok {
		hours, _ = strconv.Atoi(v)
	}
	h := e.FPINHost(a)
	list := []any{}
	if h != nil {
		last := time.Now().Add(-time.Minute).Truncate(step)
		for t := last.Add(-time.Duration(hours) * time.Hour).Add(step); !t.After(last); t = t.Add(step) {
			list = append(list, map[string]any{"timestamp": t.UnixMilli(), "event_type": "Congestion", "severity": "Warning",
				"attached_port_name": strings.ReplaceAll(h.HBA[0], ":", ""), "detecting_port_name": fmt.Sprintf("20:%02x:00:3a:9c:00:00:01", a%256),
				"director": "FA-1D", "port": 4, "count": 3, "reason": "Credit Stall"})
			if t.Minute() == 0 && h.HBA[1] != "" {
				list = append(list, map[string]any{"timestamp": t.UnixMilli(), "event_type": "Link Integrity",
					"attached_port_name": h.HBA[1], "detecting_port_name": fmt.Sprintf("20:%02x:00:3a:9c:00:00:02", a%256),
					"director": "FA-2D", "port": 5, "reason": "Invalid CRC"})
			}
		}
	}
	writeJSON(w, map[string]any{"fabric_notifications": list, "paging": map[string]any{"total_instances": len(list), "remaining_instances": 0}})
}
