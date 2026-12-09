package sim

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFaultsPmaxE2E3(t *testing.T) {
	ask := func(h http.Handler, p string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		return rec.Code, rec.Body.String()
	}
	for _, tc := range []struct{ mode, path string }{
		{FaultUniReplRefused, "/univmax/restapi/101/replication/symmetrix/%s/rdf_group"},
		{FaultUniPortsNone, "/univmax/rest/v1/systems/%s/ports"},
		{FaultUniPortsNone, "/univmax/restapi/101/sloprovisioning/symmetrix/%s/port"},
	} {
		e := New(Small, 1)
		first := e.ArrayIDs[0]
		p := strings.ReplaceAll(tc.path, "%s", first)
		c0, b0 := ask(e.Unisphere(0), p)
		if err := e.SetFaults(tc.mode); err != nil {
			t.Fatal(err)
		}
		c1, b1 := ask(e.Unisphere(0), p)
		if c0 == c1 && b0 == b1 {
			t.Errorf("%s: %s unchanged (%d)", tc.mode, p, c1)
		}
		if c2, b2 := ask(e.Unisphere(0), strings.ReplaceAll(tc.path, "%s", e.ArrayIDs[2])); c2 != 200 && !strings.Contains(tc.path, "/port") || strings.Contains(b2, "sansim") {
			t.Errorf("%s: the other array changed too: %d %s", tc.mode, c2, b2)
		}
		if tc.mode == FaultUniReplRefused && (c1 != 403 || !strings.Contains(b1, `"httpStatusCode":403`)) {
			t.Errorf("repl refused: %d %s", c1, b1)
		}
	}
}
