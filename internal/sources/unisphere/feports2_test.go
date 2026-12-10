package unisphere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Site 2026-12-10 (v1.0.9): enhanced ports 404, classic director list 404
// under the server's own REST version: every FE port address failed and the
// miss was learned for the whole server for an hour. Each other way must be
// tried, the addresses listed, and one miss must not block the next read.
func TestFEPortsEveryAddress(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	const arr = "000120000001"
	detail := `{"symmetrixPort":{"symmetrixPortKey":{"directorId":"OR-3C","portId":"4"},"identifier":"5000097300a03c04","type":"FibreChannel"}}`
	for _, tc := range []struct {
		name  string
		serve map[string]string // path -> body; every other path 404
		from  string
	}{
		{"other REST version", map[string]string{
			"/univmax/restapi/100/system/symmetrix/" + arr + "/director":              `{"directorId":["OR-3C","DF-1C"]}`,
			"/univmax/restapi/100/system/symmetrix/" + arr + "/director/OR-3C/port":   `{"symmetrixPortKey":[{"directorId":"OR-3C","portId":"4"}]}`,
			"/univmax/restapi/100/system/symmetrix/" + arr + "/director/OR-3C/port/4": detail,
		}, "100/system/symmetrix/" + arr + "/director + /director/{dir}/port"},
		{"9.x sloprovisioning director list", map[string]string{
			"/univmax/restapi/101/sloprovisioning/symmetrix/" + arr + "/director":              `{"directorId":["OR-3C"]}`,
			"/univmax/restapi/101/sloprovisioning/symmetrix/" + arr + "/director/OR-3C/port":   `{"symmetrixPortKey":[{"directorId":"OR-3C","portId":"4"}]}`,
			"/univmax/restapi/101/sloprovisioning/symmetrix/" + arr + "/director/OR-3C/port/4": detail,
		}, "sloprovisioning/symmetrix/" + arr + "/director"},
		{"port groups only", map[string]string{
			"/univmax/restapi/101/sloprovisioning/symmetrix/" + arr + "/portgroup":        `{"portGroupId":["PG_ESX"]}`,
			"/univmax/restapi/101/sloprovisioning/symmetrix/" + arr + "/portgroup/PG_ESX": `{"portGroup":[{"portGroupId":"PG_ESX","symmetrixPortKey":[{"directorId":"OR-3C","portId":"4"}]}]}`,
			"/univmax/restapi/100/system/symmetrix/" + arr + "/director/OR-3C/port/4":     detail,
		}, "/portgroup + /portgroup/{pg}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fail bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/univmax/restapi/version" {
					w.Write([]byte(`{"version":"T10.1.0.468","api_version":"101","supported_api_versions":["101","100"]}`))
					return
				}
				if b, ok := tc.serve[r.URL.Path]; ok && !fail {
					w.Write([]byte(b))
					return
				}
				http.Error(w, `{"message":"HTTP 404 Not Found"}`, http.StatusNotFound)
			}))
			defer srv.Close()
			src := testSource(srv.URL)
			src.Budget.Retries = new(int)
			c, err := New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.GetVersion(context.Background()); err != nil {
				t.Fatal(err)
			}
			// First a read where nothing answers (a passing fault): the
			// addresses are listed and the next read still tries them all.
			fail = true
			_, info, _ := c.FEPorts(context.Background(), "101", arr)
			if !strings.Contains(info, "tried:") {
				t.Errorf("failed read does not list the addresses tried: %q", info)
			}
			fail = false
			ps, info, err := c.FEPorts(context.Background(), "101", arr)
			if err != nil || len(ps) != 1 || ps[0].ID != "OR-3C:4" || ps[0].WWPN != "50:00:09:73:00:a0:3c:04" {
				t.Fatalf("ports %+v err %v (%s)", ps, err, info)
			}
			if !strings.Contains(info, tc.from) {
				t.Errorf("info %q, want %q", info, tc.from)
			}
		})
	}
}

func TestLearnedNeedsTwoMisses(t *testing.T) {
	var l learned
	if l.missed("k") || l.has("k") {
		t.Fatal("one miss learned")
	}
	if !l.missed("k") || !l.has("k") {
		t.Fatal("two misses not learned")
	}
	l.forget("k")
	if l.has("k") {
		t.Fatal("forget kept it")
	}
}
