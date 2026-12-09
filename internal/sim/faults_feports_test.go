package sim

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Each front-end port mode changes the fake answer it names.
func TestFEPortFaultModes(t *testing.T) {
	get := func(h http.Handler, path string) (int, string) {
		r := httptest.NewRequest("GET", path, nil)
		r.SetBasicAuth("sim", "x")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		b, _ := io.ReadAll(w.Body)
		return w.Code, string(b)
	}
	for _, tc := range []struct {
		mode  string
		check func(t *testing.T, e *Estate)
	}{
		{FaultUniPortsShape, func(t *testing.T, e *Estate) {
			code, body := get(e.Unisphere(0), "/univmax/rest/v1/systems/"+e.ArrayIDs[0]+"/ports")
			if code != 200 || !strings.Contains(body, `"director_id":"FA-1D"`) || !strings.Contains(body, "wwn_port_name") || strings.Contains(body, `"id":`) {
				t.Errorf("%d %s", code, body)
			}
		}},
		{FaultUniPortsClassic, func(t *testing.T, e *Estate) {
			if code, _ := get(e.Unisphere(0), "/univmax/rest/v1/systems/"+e.ArrayIDs[0]+"/ports"); code != 404 {
				t.Errorf("enhanced ports %d, want 404", code)
			}
			code, body := get(e.Unisphere(0), "/univmax/restapi/101/sloprovisioning/symmetrix/"+e.ArrayIDs[0]+"/port")
			if code != 200 || !strings.Contains(body, "symmetrixPortKey") {
				t.Errorf("classic list %d %s", code, body)
			}
			code, body = get(e.Unisphere(0), "/univmax/restapi/101/sloprovisioning/symmetrix/"+e.ArrayIDs[0]+"/director/FA-1D/port/4")
			if code != 200 || !strings.Contains(body, `"identifier"`) {
				t.Errorf("classic port %d %s", code, body)
			}
		}},
		{FaultONTAPNoLIFTemplate, func(t *testing.T, e *Estate) {
			_, b0 := get(e.Harvest(0), "/metrics")
			if strings.Contains(b0, "fc_lif_labels{") || !strings.Contains(b0, "fcp_lif_total_ops{") {
				t.Error("ntap-01 still has fc_lif_labels or no fcp_lif_total_ops")
			}
			_, b1 := get(e.Harvest(1), "/metrics")
			if !strings.Contains(b1, "fc_lif_labels{") || !strings.Contains(b1, `port_address="`) || !strings.Contains(b1, `vserver="`) {
				t.Error("ntap-02 fc_lif_labels not renamed")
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
	// Without the modes the default answers stay.
	e := New(Small, 1)
	if _, body := get(e.Unisphere(0), "/univmax/rest/v1/systems/"+e.ArrayIDs[0]+"/ports"); !strings.Contains(body, `"id":"FA-1D:4"`) {
		t.Errorf("default ports changed: %s", body)
	}
	if _, body := get(e.Harvest(0), "/metrics"); !strings.Contains(body, "fc_lif_labels{") {
		t.Error("default fc_lif_labels gone")
	}
}
