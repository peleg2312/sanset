package sim

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Each third-pass Unisphere mode changes the fake answer it names.
func TestUnisphereFaultModes3(t *testing.T) {
	old := UniSlowAll
	UniSlowAll = 300 * time.Millisecond
	t.Cleanup(func() { UniSlowAll = old })
	do := func(h http.Handler, method, path, body string) (string, time.Duration) {
		r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		r.SetBasicAuth("sim", "x")
		w := httptest.NewRecorder()
		t0 := time.Now()
		h.ServeHTTP(w, r)
		return w.Body.String(), time.Since(t0)
	}
	cat := func(first, c, q string) string {
		return "/univmax/rest/v1/systems/" + first + "/performance-categories/" + c + q
	}
	for _, tc := range []struct {
		mode  string
		check func(t *testing.T, h http.Handler, first string)
	}{
		{"", func(t *testing.T, h http.Handler, first string) {
			if b, _ := do(h, "GET", "/univmax/restapi/performance/Array/registrationdetails/"+first, ""); !strings.Contains(b, `"diagnostic":true`) {
				t.Errorf("registration %.200s", b)
			}
		}},
		{FaultUniVolumeNested, func(t *testing.T, h http.Handler, first string) {
			b, _ := do(h, "POST", "/univmax/restapi/performance/Volume/metrics", `{"systemId":"`+first+`","volumeStartRange":"00000","volumeEndRange":"FFFFF","startDate":1765000000000,"endDate":1765000900000}`)
			if !strings.Contains(b, `"volumeResult":[{`) || !strings.Contains(b, `"volumeId":"`) {
				t.Errorf("devices %.300s", b)
			}
		}},
		{FaultUniFEPortNames, func(t *testing.T, h http.Handler, first string) {
			if b, _ := do(h, "GET", cat(first, "FEPort", ""), ""); !strings.Contains(b, `"IOs":`) || strings.Contains(b, `"HostIOs"`) {
				t.Errorf("feport %.300s", b)
			}
		}},
		{FaultUniSlowAll, func(t *testing.T, h http.Handler, first string) {
			if b, took := do(h, "GET", cat(first, "StorageGroup", "?metric_type=All"), ""); took < UniSlowAll || !strings.Contains(b, "AllocatedCapacity") {
				t.Errorf("All took %v: %.200s", took, b)
			}
			if b, took := do(h, "GET", cat(first, "StorageGroup", ""), ""); took >= UniSlowAll || strings.Contains(b, "AllocatedCapacity") || !strings.Contains(b, "HostIOs") {
				t.Errorf("KPI took %v: %.200s", took, b)
			}
		}},
		{FaultUniNotRegistered, func(t *testing.T, h http.Handler, first string) {
			if b, _ := do(h, "GET", "/univmax/restapi/performance/Array/registrationdetails/"+first, ""); !strings.Contains(b, `"diagnostic":false`) {
				t.Errorf("registration %.200s", b)
			}
			if b, _ := do(h, "GET", cat(first, "StorageGroup", ""), ""); !strings.Contains(b, `"metric_instances":[]`) {
				t.Errorf("perf %.200s", b)
			}
		}},
		{FaultUniNumericIDs, func(t *testing.T, h http.Handler, first string) {
			if b, _ := do(h, "GET", cat(first, "RDFS", ""), ""); !strings.Contains(b, `"id":10`) {
				t.Errorf("rdfs %.200s", b)
			}
		}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e := New(Small, 1)
			if tc.mode != "" {
				if err := e.SetFaults(tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			first := ""
			for a := range e.ArrayIDs {
				if a%e.Scale.Unispheres == 0 {
					first = e.ArrayIDs[a]
					break
				}
			}
			tc.check(t, e.Unisphere(0), first)
		})
	}
}
