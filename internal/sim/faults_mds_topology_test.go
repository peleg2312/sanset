package sim

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFaultMDSFLOGIEmpty(t *testing.T) {
	e := New(Small, 1)
	last := e.Scale.Switches - 1
	srv := httptest.NewServer(e.MDS(last))
	defer srv.Close()
	col := mdsCollector(t, srv.URL)
	now := time.Now().UTC().Truncate(time.Minute)
	r, err := col.Cycle(context.Background(), now)
	if err != nil || r.Inventory == nil || len(r.Inventory.Logins) == 0 {
		t.Fatalf("healthy read: %v, %+v", err, r.Inventory)
	}
	want := len(r.Inventory.Logins)
	if err := e.SetFaults(FaultMDSFLOGIEmpty); err != nil {
		t.Fatal(err)
	}
	if b := string(mdsAsk(t, e.MDS(last), "cli_show", "show flogi database")); strings.Contains(b, "port_name") {
		t.Fatal("fault did not empty the FLOGI answer")
	}
	if b := string(mdsAsk(t, e.MDS(0), "cli_show", "show flogi database")); !strings.Contains(b, "port_name") {
		t.Fatal("fault emptied another switch's FLOGI answer")
	}
	r, err = col.Cycle(context.Background(), now.Add(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "no login read") {
		t.Errorf("err %v, want it to say no login was read", err)
	}
	if r.Inventory != nil && len(r.Inventory.Logins) != want {
		t.Errorf("inventory with %d logins reported, want the last %d kept", len(r.Inventory.Logins), want)
	}
}
