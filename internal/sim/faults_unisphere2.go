package sim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
)

// Unisphere fault modes, second real-site pass (docs/simulation.md). All hit
// unisphere-1; the -sg and -message modes only its first array.
const (
	// FaultUniEmptySG: the first array lists a storage group with no
	// devices (SimEmptySG); like a real Unisphere it never reports numbers.
	FaultUniEmptySG = "unisphere-empty-sg"
	// FaultUniPerfMessage: the first array's StorageGroup answer is 200
	// {"message": "..."} with no metric_instances (performance not ready).
	FaultUniPerfMessage = "unisphere-perf-message"
	// FaultUniDeviceOdd: ranged per-device answers name devices in lower
	// case without leading zeros ("a1f"), send every third timestamp as text,
	// IoRate -1 and ResponseTime "NaN", and end with a summary row that
	// names no device.
	FaultUniDeviceOdd = "unisphere-device-odd"
	// FaultUniMaskingForms: views on a host group carry "host_id": "" before
	// host_group_id; every host has an NVMe NQN (uuid) and an iSCSI IQN next
	// to its FC WWPNs.
	FaultUniMaskingForms = "unisphere-masking-forms"
	// FaultUniRepForms: SRDF group numDevices as text, remoteSymmetrix as a
	// number (leading zeros lost); storage group "rdf" as "true"/"false" and
	// numSnapVXSnapshots as text.
	FaultUniRepForms = "unisphere-rep-forms"
)

// SimEmptySG is the storage group unisphere-empty-sg lists with no devices.
const SimEmptySG = "SG_EMPTY_SIM"

func init() {
	FaultModes = append(FaultModes, FaultUniEmptySG, FaultUniPerfMessage, FaultUniDeviceOdd, FaultUniMaskingForms, FaultUniRepForms)
}

// uniHunt2 wraps unisphere-1's handler when one of the modes above is on,
// rewriting the answers they name; nil when none applies.
func (e *Estate) uniHunt2(idx int, arrays []int, next http.Handler) http.Handler {
	on := false
	for _, m := range []string{FaultUniEmptySG, FaultUniPerfMessage, FaultUniDeviceOdd, FaultUniMaskingForms, FaultUniRepForms} {
		on = on || e.Fault(m)
	}
	if !on || idx != 0 || len(arrays) == 0 {
		return nil
	}
	first := e.ArrayIDs[arrays[0]]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if e.Fault(FaultUniPerfMessage) && strings.HasPrefix(p, "/univmax/rest/v1/systems/"+first+"/performance-categories/StorageGroup") {
			writeJSON(w, map[string]any{"message": "No performance data available for symmetrix " + first + " (sansim unisphere-perf-message)"})
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		var body any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			copyRec(w, rec, rec.Body.Bytes())
			return
		}
		switch {
		case e.Fault(FaultUniEmptySG) && p == "/univmax/rest/v1/systems/"+first+"/storage-groups":
			if l, ok := body.([]any); ok {
				body = append(l, map[string]any{"id": SimEmptySG})
			}
		case e.Fault(FaultUniDeviceOdd) && p == "/univmax/restapi/performance/Volume/metrics":
			body = uniDeviceOdd(body)
		case e.Fault(FaultUniMaskingForms) && strings.HasSuffix(p, "/masking-views"):
			eachItem(body, func(it map[string]any) {
				if _, ok := it["host_group_id"]; ok {
					it["host_id"] = ""
				}
			})
		case e.Fault(FaultUniMaskingForms) && strings.HasSuffix(p, "/hosts"):
			eachItem(body, func(it map[string]any) {
				if l, ok := it["initiators"].([]any); ok {
					it["initiators"] = append(l, "nqn.2014-08.org.nvmexpress:uuid:4c4c4544-0044-4b10-8052-b4c04f4e4d32", "iqn.1998-01.com.vmware:esx-5c3f0a1b2c3d4e5f")
				}
			})
		case e.Fault(FaultUniRepForms) && strings.Contains(p, "/replication/symmetrix/"):
			if m, ok := body.(map[string]any); ok {
				if v, ok := m["numDevices"].(float64); ok {
					m["numDevices"] = fmt.Sprint(v)
				}
				if s, ok := m["remoteSymmetrix"].(string); ok {
					var n json.Number = json.Number(strings.TrimLeft(s, "0"))
					m["remoteSymmetrix"] = n
				}
				if v, ok := m["rdf"].(bool); ok {
					m["rdf"] = fmt.Sprint(v)
				}
				if v, ok := m["numSnapVXSnapshots"].(float64); ok {
					m["numSnapVXSnapshots"] = fmt.Sprint(v)
				}
			}
		}
		b, _ := json.Marshal(body)
		copyRec(w, rec, b)
	})
}

func copyRec(w http.ResponseWriter, rec *httptest.ResponseRecorder, b []byte) {
	for k, v := range rec.Header() {
		w.Header()[k] = v
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(rec.Code)
	w.Write(bytes.TrimSpace(b))
}

// eachItem calls f on every object of a list answer ({"result": [...]} or [...]).
func eachItem(body any, f func(map[string]any)) {
	var list []any
	switch t := body.(type) {
	case []any:
		list = t
	case map[string]any:
		for _, v := range t {
			if l, ok := v.([]any); ok {
				list = l
			}
		}
	}
	for _, x := range list {
		if it, ok := x.(map[string]any); ok {
			f(it)
		}
	}
}

func uniDeviceOdd(body any) any {
	m, ok := body.(map[string]any)
	if !ok {
		return body
	}
	rl, _ := m["resultList"].(map[string]any)
	res, _ := rl["result"].([]any)
	if len(res) == 0 {
		return body
	}
	ranged := false
	for i, x := range res {
		row, ok := x.(map[string]any)
		if !ok {
			continue
		}
		if id, ok := row["volumeId"].(string); ok {
			ranged = true
			row["volumeId"] = strings.ToLower(strings.TrimLeft(id, "0"))
		}
		if i%3 == 0 {
			row["timestamp"] = fmt.Sprintf("%.0f", row["timestamp"])
		}
		if i%4 == 0 {
			row["IoRate"] = -1
		}
		row["ResponseTime"] = "NaN"
	}
	if ranged {
		last, _ := res[len(res)-1].(map[string]any)
		res = append(res, map[string]any{"timestamp": last["timestamp"], "IoRate": 99999.0, "HostMBs": 99999.0})
		rl["result"] = res
		m["count"] = len(res)
		m["maxPageSize"] = len(res) + 1
	}
	return m
}
