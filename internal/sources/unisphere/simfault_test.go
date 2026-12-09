package unisphere

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

// The collector against sansim's Unisphere fault modes: every mode leaves
// the arrays it does not hit fully read, and never fails the server.
func TestCycleSimFaults(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	for _, tc := range []struct {
		mode string
		idx  func(e *sim.Estate) int
		// check gets the arrays with StorageGroup samples and the result.
		check func(t *testing.T, e *sim.Estate, col *Collector, r Result, sgArrays map[string]int)
	}{
		{sim.FaultUniPerfNA, func(*sim.Estate) int { return 0 }, func(t *testing.T, e *sim.Estate, col *Collector, r Result, sg map[string]int) {
			n := 0
			for _, s := range r.Samples {
				if s.Name == "sanset_powermax_storage_group_host_ios" {
					n++
				}
				if s.Name == "sanset_powermax_storage_group_response_time" || s.Value < 0 {
					t.Errorf("unreadable value stored: %s %v", s.Name, s.Value)
				}
			}
			if n == 0 {
				t.Error("text HostIOs not read")
			}
		}},
		{sim.FaultUniStringSizes, func(*sim.Estate) int { return 0 }, func(t *testing.T, e *sim.Estate, col *Collector, r Result, sg map[string]int) {
			for a, ai := range col.good {
				sized := 0
				for _, v := range ai.Volumes {
					if v.SizeBytes > 0 {
						sized++
					}
				}
				if sized < len(ai.Volumes)*9/10 {
					t.Errorf("array %s: %d of %d volumes with a size", a, sized, len(ai.Volumes))
				}
			}
			for a, s := range col.srps {
				if len(s) == 0 || !s[0].HaveTotal || s[0].Total <= 0 {
					t.Errorf("array %s srp %+v", a, s)
				}
			}
		}},
		{sim.FaultUniArray503, func(*sim.Estate) int { return 0 }, nil},
		{sim.FaultUniPerfRefused, func(*sim.Estate) int { return 0 }, nil},
		{sim.FaultUniSGGone, func(*sim.Estate) int { return 0 }, func(t *testing.T, e *sim.Estate, col *Collector, r Result, sg map[string]int) {
			for _, s := range r.State {
				if s.Name == "sanset_pull_missing_objects" && s.Value > 1 {
					t.Errorf("missing %v: the real group was not re-fetched", s.Value)
				}
			}
		}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e := sim.New(sim.Small, 1)
			if err := e.SetFaults(tc.mode); err != nil {
				t.Fatal(err)
			}
			idx := tc.idx(e)
			srv := httptest.NewServer(e.Unisphere(idx))
			defer srv.Close()
			src := testSource(srv.URL)
			src.Budget.Retries = new(int)
			src.Unisphere.Categories = []string{"StorageGroup", "FEPort"}
			c, err := New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			col := NewCollector(c)
			r, err := col.Cycle(context.Background(), time.Now())
			if err != nil && !sched.IsPartial(err) {
				t.Fatalf("cycle: %v (a fault on one array must not fail the server)", err)
			}
			sgArrays := map[string]int{}
			for _, s := range r.Samples {
				if strings.HasPrefix(s.Name, "sanset_powermax_storage_group_") {
					for _, l := range s.Labels {
						if l.Name == "array" {
							sgArrays[l.Value]++
						}
					}
				}
			}
			if len(sgArrays) == 0 {
				t.Fatal("no storage group samples at all")
			}
			if tc.check != nil {
				tc.check(t, e, col, r, sgArrays)
			}
		})
	}
}

// sansim unisphere-slow-sg: StorageGroup answers slow in proportion to the
// window and one array's volume list slow. NAAs are saved in the first
// cycle; after a 6-hour gap the cycle times out at most twice, then is
// clean again (the old code asked a bigger window every cycle, for ever).
func TestCycleSimSlowSG(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	shrinkTimeouts(t)
	defer func(h, v time.Duration) { sim.UniSlowPerHour, sim.UniSlowVolumes = h, v }(sim.UniSlowPerHour, sim.UniSlowVolumes)
	sim.UniSlowPerHour, sim.UniSlowVolumes = 1200*time.Millisecond, 1400*time.Millisecond // 20 s and 40 s per 3 min, scaled to 3 s
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultUniSlowSG); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.Unisphere(0))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	src.Unisphere.Categories = []string{"StorageGroup"}
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	col.Dir = t.TempDir()
	r, err, took := cycle(col, time.Now(), 3*time.Second)
	r.Commit()
	invs, _ := LoadDir(col.Dir)
	if len(invs) != 1 || len(invs[0].Arrays) == 0 || len(invs[0].Arrays[0].Volumes) == 0 || invs[0].Arrays[0].Volumes[0].NAA == "" {
		t.Fatalf("first cycle (%v, err %v): no NAAs saved", took, err)
	}
	col.RefillFrom(time.Now().Add(-6 * time.Hour))
	clean, bad := 0, 0
	for i := range 5 {
		r, err, took := cycle(col, time.Now(), 3*time.Second)
		r.Commit()
		t.Logf("cycle %d after the gap: %v, err %v", i+1, took.Round(10*time.Millisecond), err)
		if took > 3*time.Second {
			t.Errorf("cycle %d took %v", i+1, took)
		}
		if err == nil {
			clean++
		} else if bad++; !sched.IsPartial(err) {
			t.Errorf("cycle %d: %v, want partial", i+1, err)
		}
	}
	if bad > 2 || clean < 3 {
		t.Errorf("%d partial and %d clean cycles of 5: did not recover", bad, clean)
	}
}
