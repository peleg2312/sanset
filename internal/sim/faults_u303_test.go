package sim

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Each 2026-12-10 site mode changes the answer it names, on unisphere-1's
// first array only.
func TestFaultsU303(t *testing.T) {
	ask := func(h http.Handler, p string) (int, string) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("GET", p, nil)
		r.SetBasicAuth("sim", "x")
		h.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	for _, tc := range []struct {
		mode, path string
		code       int
		body       string
	}{
		{FaultUni303Paths, "/univmax/rest/v1/systems/%s/ports", 303, "find resource"},
		{FaultUni303Paths, "/univmax/restapi/101/sloprovisioning/symmetrix/%s/port", 303, "find resource"},
		{FaultUni303Paths, "/univmax/restapi/101/system/symmetrix/%s/director", 200, "FA-1D"},
		{FaultUniRepl500, "/univmax/restapi/101/replication/symmetrix/%s/rdf_group", 500, "sansim"},
		{FaultUniRepl500, "/univmax/restapi/101/replication/symmetrix/%s/storagegroup", 500, "sansim"},
		{FaultUniRepl500All, "/univmax/restapi/101/replication/symmetrix/%s/rdf_group/10", 500, "sansim"},
		{FaultUniSelect400, "/univmax/rest/v1/systems/%s/storage-groups?select=id,unreducible_data_gb", 400, "unreducible_data_gb"},
		{FaultUniSelect400, "/univmax/rest/v1/systems/%s/ports?select=id,port_wwn", 400, "port_wwn"},
		{FaultUniSelect400Plain, "/univmax/rest/v1/systems/%s/volumes?select=id,effective_used_capacity_gb", 400, "Invalid select"},
	} {
		e := New(Small, 1)
		p := strings.ReplaceAll(tc.path, "%s", e.ArrayIDs[0])
		if c0, _ := ask(e.Unisphere(0), p); c0 == tc.code && tc.code != 200 {
			t.Errorf("%s: %s already %d before the mode", tc.mode, p, c0)
		}
		if err := e.SetFaults(tc.mode); err != nil {
			t.Fatal(err)
		}
		if c, b := ask(e.Unisphere(0), p); c != tc.code || !strings.Contains(b, tc.body) {
			t.Errorf("%s: %s -> %d %s", tc.mode, p, c, b)
		}
		// Other arrays are untouched.
		if c, _ := ask(e.Unisphere(0), strings.ReplaceAll(tc.path, "%s", e.ArrayIDs[2])); c == 303 || c == 500 || c == 400 {
			t.Errorf("%s: the other array changed too: %d", tc.mode, c)
		}
	}
}
