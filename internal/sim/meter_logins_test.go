package sim

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// NX-API logins are counted per switch: a call with basic auth (no
// nxapi_auth cookie) is a login, a call that sends the cookie is not.
func TestMeterCountsNXAPILogins(t *testing.T) {
	m := NewMeter()
	h := m.Wrap("mds-a1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for _, tc := range []struct{ basic, cookie bool }{{true, false}, {false, true}, {false, true}, {true, false}} {
		r := httptest.NewRequest(http.MethodPost, "/ins", nil)
		if tc.basic {
			r.SetBasicAuth("sim", "x")
		}
		if tc.cookie {
			r.AddCookie(&http.Cookie{Name: "nxapi_auth", Value: "v"})
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	rep := m.Report(false)
	if len(rep) != 1 || rep[0].Calls != 4 || rep[0].Logins != 2 || rep[0].LoginsPerHour != 120 {
		t.Fatalf("%+v", rep)
	}
}
