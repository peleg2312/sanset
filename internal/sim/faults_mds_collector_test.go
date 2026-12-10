package sim

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// What an operator sees for each switch-level failure: the collector's
// Pull says OK or not and why (the Sources page line).
func TestFaultMDSCollector(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultMDSAuth + "," + FaultMDSFLOGIFail); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sw     int
		ok     bool
		reason string
	}{
		{1, true, ""},
		{2, false, "login refused (HTTP 401)"},
		{3, true, "no logins yet: show flogi database: command refused"},
	} {
		srv := httptest.NewServer(e.MDS(tc.sw))
		col := mdsCollector(t, srv.URL)
		r, _ := col.Cycle(context.Background(), time.Now())
		srv.Close()
		if r.Pull.OK != tc.ok || tc.reason == "" && r.Pull.Reason != "" || !strings.Contains(r.Pull.Reason, tc.reason) {
			t.Errorf("switch %d: ok %v reason %q, want %v %q", tc.sw, r.Pull.OK, r.Pull.Reason, tc.ok, tc.reason)
		}
		if tc.sw == 3 && (r.Inventory == nil || r.Inventory.FlogiState != "refused") {
			t.Errorf("switch 3: inventory %+v, want FlogiState refused", r.Inventory)
		}
		if tc.ok && len(r.Samples) == 0 {
			t.Errorf("switch %d: no counters", tc.sw)
		}
	}
}
