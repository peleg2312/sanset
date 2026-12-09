package sim

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Each Unisphere fault mode changes the fake answer it names.
func TestUnisphereFaultModes(t *testing.T) {
	get := func(h http.Handler, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.SetBasicAuth("sim", "x")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	arraysOf := func(e *Estate, idx int) []string {
		var out []string
		for a := range e.ArrayIDs {
			if a%e.Scale.Unispheres == idx {
				out = append(out, e.ArrayIDs[a])
			}
		}
		return out
	}
	perfPath := func(id, cat, filter string) string {
		p := "/univmax/rest/v1/systems/" + id + "/performance-categories/" + cat
		if filter != "" {
			p += "?filter=" + url.QueryEscape(filter)
		}
		return p
	}
	for _, tc := range []struct {
		mode  string
		check func(t *testing.T, e *Estate)
	}{
		{FaultUniPerfNA, func(t *testing.T, e *Estate) {
			b := get(e.Unisphere(0), perfPath(arraysOf(e, 0)[0], "StorageGroup", "")).Body.String()
			if !strings.Contains(b, `"ResponseTime":"NaN"`) || !strings.Contains(b, `"HostMBs":-1`) || !strings.Contains(b, `"HostIOs":"`) {
				t.Errorf("perf answer %.200s", b)
			}
		}},
		{FaultUniStringSizes, func(t *testing.T, e *Estate) {
			b := get(e.Unisphere(0), "/univmax/rest/v1/systems/"+arraysOf(e, 0)[0]+"/volumes").Body.String()
			if !strings.Contains(b, `"cap_gb":"N/A"`) || !strings.Contains(b, `"cap_gb":"`) {
				t.Errorf("volumes %.200s", b)
			}
			s := get(e.Unisphere(0), "/univmax/restapi/101/sloprovisioning/symmetrix/"+arraysOf(e, 0)[0]+"/srp/SRP_1").Body.String()
			if !strings.Contains(s, `"usable_total_tb":"`) {
				t.Errorf("srp %s", s)
			}
		}},
		{FaultUniArray503, func(t *testing.T, e *Estate) {
			as := arraysOf(e, 0)
			if w := get(e.Unisphere(0), perfPath(as[len(as)-1], "StorageGroup", "")); w.Code != 503 {
				t.Errorf("faulted array: %d", w.Code)
			}
			if w := get(e.Unisphere(0), "/univmax/rest/v1/systems/"+as[len(as)-1]+"/volumes"); w.Code != 503 {
				t.Errorf("faulted array volumes: %d", w.Code)
			}
			if w := get(e.Unisphere(0), perfPath(as[0], "StorageGroup", "")); w.Code != 200 {
				t.Errorf("other array: %d", w.Code)
			}
		}},
		{FaultUniPerfRefused, func(t *testing.T, e *Estate) {
			last := 0
			if w := get(e.Unisphere(last), perfPath(arraysOf(e, last)[0], "FEPort", "")); w.Code != 400 {
				t.Errorf("refused array: %d", w.Code)
			}
			if w := get(e.Unisphere(last), "/univmax/rest/v1/systems/"+arraysOf(e, last)[0]+"/volumes"); w.Code != 200 {
				t.Errorf("refused array volumes: %d", w.Code)
			}
		}},
		{FaultUniSGGone, func(t *testing.T, e *Estate) {
			id := arraysOf(e, 0)[0]
			var sgs []map[string]any
			json.Unmarshal(get(e.Unisphere(0), "/univmax/rest/v1/systems/"+id+"/storage-groups").Body.Bytes(), &sgs)
			if len(sgs) == 0 || sgs[len(sgs)-1]["id"] != SimGoneSG {
				t.Errorf("storage groups %v", sgs)
			}
			first := sortedKeys(e.SGs[0])[0]
			if b := get(e.Unisphere(0), perfPath(id, "StorageGroup", "")).Body.String(); strings.Contains(b, `"id":"`+first+`"`) {
				t.Errorf("bulk answer still has %s", first)
			}
			if w := get(e.Unisphere(0), perfPath(id, "StorageGroup", "id in ("+first+";"+SimGoneSG+")")); w.Code != 400 {
				t.Errorf("re-fetch naming the gone group: %d", w.Code)
			}
			if b := get(e.Unisphere(0), perfPath(id, "StorageGroup", "id in ("+first+")")).Body.String(); !strings.Contains(b, `"id":"`+first+`"`) {
				t.Errorf("re-fetch by id %.200s", b)
			}
		}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e := New(Small, 1)
			if err := e.SetFaults(tc.mode); err != nil {
				t.Fatal(err)
			}
			tc.check(t, e)
		})
	}
	// Off, the answers are the tidy ones.
	e := New(Small, 1)
	id := arraysOf(e, 0)[0]
	if b := get(e.Unisphere(0), perfPath(id, "StorageGroup", "")).Body.String(); strings.Contains(b, "NaN") || strings.Contains(b, SimGoneSG) {
		t.Errorf("no fault: %.200s", b)
	}
	if w := get(e.Unisphere(0), perfPath(id, "StorageGroup", "id in ("+SimGoneSG+")")); w.Code != 200 {
		t.Errorf("no fault: re-fetch %d", w.Code)
	}
}
