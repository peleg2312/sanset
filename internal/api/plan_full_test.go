package api

import (
	"context"
	"os"
	"sort"
	"testing"
	"time"
)

// TestPlanFullScale runs the change check on a full-scale topology (sansim): PLAN_DB=/path/topology.db.
func TestPlanFullScale(t *testing.T) {
	db := os.Getenv("PLAN_DB")
	if db == "" {
		t.Skip("set PLAN_DB")
	}
	s := &Server{Snaps: &Snapshots{}}
	if err := s.Snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Snaps.Close)
	s.Handler()
	ctx := context.Background()
	tt, _ := s.Snaps.Get()
	t0 := time.Now()
	n, err := tt.PlanNames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("names in %v: %d hosts, %d clusters, %d switches, %d domains, %d problem hosts", time.Since(t0), len(n.Hosts), len(n.Clusters), len(n.Switches), len(n.Domains), len(n.HostProblems))
	var sw, probs, doms []string
	for k := range n.Switches {
		sw = append(sw, k)
	}
	for k := range n.HostProblems {
		probs = append(probs, k)
	}
	for k := range n.Domains {
		doms = append(doms, k)
	}
	sort.Strings(sw)
	sort.Strings(probs)
	t.Logf("switches %v\nproblem hosts %v\ndomains %v", sw, probs[:min(5, len(probs))], doms[:min(3, len(doms))])
	if plan := os.Getenv("PLAN_TEXT"); plan != "" {
		for i := 0; i < 2; i++ {
			t0 = time.Now()
			out, err := s.CheckPlan(ctx, plan)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("run %d: %v", i, time.Since(t0))
			for _, c := range append(out.Steps, *orEmpty(out.Together)) {
				t.Logf("%d %s [%s] %s", c.N, c.Text, c.Verdict, c.Finding)
			}
			t.Logf("summary %q", out.Summary)
		}
	}
}

func orEmpty(c *PlanCheck) *PlanCheck {
	if c == nil {
		return &PlanCheck{}
	}
	return c
}
