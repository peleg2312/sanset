package sim

import (
	"strings"
	"testing"
)

func TestAriaSweepFaults(t *testing.T) {
	const get = "/suite-api/api/resources?resourceKind=VirtualMachine&page=0&pageSize=10"
	const post = "/suite-api/api/resources/query?page=0&pageSize=10"
	const body = `{"adapterKind":["VMWARE"],"resourceKind":["VirtualMachine"]}`
	for _, tc := range []struct {
		fault string
		code  int
		html  bool
	}{{FaultAriaListNoGet, 303, false}, {FaultAriaListHTML, 200, true}} {
		e := New(Small, 1)
		e.SetFaults(tc.fault)
		g := ariaCall(e.Aria(0), "GET", get, "")
		if g.Code != tc.code || strings.Contains(g.Body.String(), "resourceList") || (tc.html && !strings.Contains(g.Body.String(), "<html>")) {
			t.Errorf("%s: GET %d %.80s", tc.fault, g.Code, g.Body.String())
		}
		if g.Header().Get("Location") != "" {
			t.Errorf("%s: 303 carries a Location", tc.fault)
		}
		if p := ariaCall(e.Aria(0), "POST", post, body); p.Code != 200 || !strings.Contains(p.Body.String(), "resourceList") {
			t.Errorf("%s: POST %d %.80s", tc.fault, p.Code, p.Body.String())
		}
	}
	e := New(Small, 1)
	if w := ariaCall(e.Aria(0), "GET", "/suite-api/api/versions/current", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "releaseName") {
		t.Errorf("version: %d %s", w.Code, w.Body.String())
	}
	e.SetFaults(FaultAriaNoVersion)
	if w := ariaCall(e.Aria(0), "GET", "/suite-api/api/versions/current", ""); w.Code != 404 {
		t.Errorf("no-version: %d", w.Code)
	}
}
