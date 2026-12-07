package sim

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// The real Unisphere client reads the fake replication API and RDFA category.
func TestUnisphereReplication(t *testing.T) {
	e := New(Small, 1)
	srv := httptest.NewServer(e.Unisphere(0))
	defer srv.Close()
	t.Setenv("SANSET_TEST_SIM_PW", "pw")
	src := config.Source{Name: "u4p-sim", Type: config.TypeUnisphere, URL: srv.URL, Username: "monitor", PasswordEnv: "SANSET_TEST_SIM_PW"}
	src.Interval.Duration = 5 * time.Minute
	src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	c, err := unisphere.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := c.Replication(context.Background(), "101", e.ArrayIDs[0], unisphere.Replication{}, unisphere.MaxRepSGs)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]int{}
	for _, s := range rep.SRDF {
		states[s.State]++
	}
	if len(rep.Groups) != 3 || !rep.HasAsync() || states["Suspended"] != 1 || states["Synchronized"] != 2 || states["Consistent"] != 1 || rep.Failed != 0 {
		t.Errorf("groups %+v states %v failed %d", rep.Groups, states, rep.Failed)
	}
	most := 0
	for _, s := range rep.Snaps {
		most = max(most, s.Snapshots)
	}
	if most != 248 {
		t.Errorf("most snapshots %d, want 248", most)
	}
	m, err := c.Category(context.Background(), e.ArrayIDs[0], "RDFA")
	if err != nil || m.Instances() != 1 {
		t.Errorf("RDFA: %v %+v", err, m)
	}
}
