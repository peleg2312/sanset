package sim

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Each second-pass Unisphere fault mode changes the fake answer it names.
func TestUnisphereFaultModes2(t *testing.T) {
	do := func(h http.Handler, method, path, body string) string {
		r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		r.SetBasicAuth("sim", "x")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Body.String()
	}
	for _, tc := range []struct {
		mode  string
		check func(t *testing.T, e *Estate, h http.Handler, first string)
	}{
		{FaultUniEmptySG, func(t *testing.T, e *Estate, h http.Handler, first string) {
			if b := do(h, "GET", "/univmax/rest/v1/systems/"+first+"/storage-groups", ""); !strings.Contains(b, SimEmptySG) {
				t.Errorf("storage groups %.200s", b)
			}
		}},
		{FaultUniPerfMessage, func(t *testing.T, e *Estate, h http.Handler, first string) {
			b := do(h, "GET", "/univmax/rest/v1/systems/"+first+"/performance-categories/StorageGroup", "")
			if !strings.Contains(b, `"message"`) || strings.Contains(b, "metric_instances") {
				t.Errorf("perf %.200s", b)
			}
		}},
		{FaultUniDeviceOdd, func(t *testing.T, e *Estate, h http.Handler, first string) {
			b := do(h, "POST", "/univmax/restapi/performance/Volume/metrics", `{"systemId":"`+first+`","volumeStartRange":"00000","volumeEndRange":"FFFFF","startDate":1765000000000,"endDate":1765000900000}`)
			if !strings.Contains(b, `"ResponseTime":"NaN"`) || !strings.Contains(b, `"IoRate":-1`) || !strings.Contains(b, `"timestamp":"`) || !strings.Contains(b, `"HostMBs":99999`) {
				t.Errorf("devices %.300s", b)
			}
		}},
		{FaultUniMaskingForms, func(t *testing.T, e *Estate, h http.Handler, first string) {
			if b := do(h, "GET", "/univmax/rest/v1/systems/"+first+"/masking-views", ""); !strings.Contains(b, `"host_id":""`) {
				t.Errorf("views %.200s", b)
			}
			if b := do(h, "GET", "/univmax/rest/v1/systems/"+first+"/hosts", ""); !strings.Contains(b, "nqn.2014-08") || !strings.Contains(b, "iqn.1998") {
				t.Errorf("hosts %.200s", b)
			}
		}},
		{FaultUniRepForms, func(t *testing.T, e *Estate, h http.Handler, first string) {
			b := do(h, "GET", "/univmax/restapi/101/replication/symmetrix/"+first+"/rdf_group/10", "")
			if !strings.Contains(b, `"numDevices":"24"`) || strings.Contains(b, `"remoteSymmetrix":"`) {
				t.Errorf("rdf group %.300s", b)
			}
		}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e := New(Small, 1)
			if err := e.SetFaults(tc.mode); err != nil {
				t.Fatal(err)
			}
			first := ""
			for a := range e.ArrayIDs {
				if a%e.Scale.Unispheres == 0 {
					first = e.ArrayIDs[a]
					break
				}
			}
			tc.check(t, e, e.Unisphere(0), first)
		})
	}
}
