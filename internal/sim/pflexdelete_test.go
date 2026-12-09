package sim

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// -fault pflex-delete end to end on each gateway kind: volumes deleted after
// the inventory leave the source OK, all other volumes keep their numbers,
// and the inventory drops the deleted ones in the same cycle.
func TestSimPowerFlexDeletedVolumes(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	scale := Small
	scale.PFVolumes = 300
	for _, c := range []struct {
		name string
		idx  int
		gen2 string
	}{{"3.6 (leaves out)", 0, ""}, {"4.6 (HTTP 500)", 1, ""}, {"5.x (HTTP 400)", 1, "all"}} {
		e := New(scale, 1)
		e.PFGen2 = c.gen2
		if err := e.SetFaults(FaultPFlexDelete); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(e.PowerFlex(c.idx))
		src := config.Source{Name: "pf", Type: config.TypePowerFlex, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
		src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
		src.Interval.Duration = 5 * time.Minute
		cl, err := powerflex.New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		col := powerflex.NewCollector(cl, "")
		now := time.Now()
		r, err := col.Cycle(context.Background(), now)
		if err != nil || r.Inventory == nil {
			t.Fatalf("%s: first cycle: %v", c.name, err)
		}
		before := len(r.Inventory.Volumes)
		e.AgeFaults(time.Hour) // every volume of the fault is deleted now
		gone := 0
		for _, v := range r.Inventory.Volumes {
			if e.pfDeleted(v.ID) {
				gone++
			}
		}
		if gone == 0 {
			t.Fatalf("%s: the fault deleted nothing", c.name)
		}
		r, err = col.Cycle(context.Background(), now.Add(5*time.Minute))
		if err != nil || !r.Pull.OK || r.Pull.Progress != 1 {
			t.Fatalf("%s: cycle after %d deletes: err %v ok %v progress %v", c.name, gone, err, r.Pull.OK, r.Pull.Progress)
		}
		if r.Inventory == nil || len(r.Inventory.Volumes) != before-gone {
			t.Fatalf("%s: inventory not trimmed: %v (want %d volumes)", c.name, r.Inventory != nil, before-gone)
		}
		if r.Pull.Calls > 8 {
			t.Errorf("%s: %d calls in the cycle", c.name, r.Pull.Calls)
		}
		srv.Close()
	}
}
