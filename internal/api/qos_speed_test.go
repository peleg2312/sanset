package api

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestQoSSpeedDirect times the plan on the browser demo's in-process metrics
// (no HTTP): the cold 30-day load and a settings change.
func TestQoSSpeedDirect(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: "http://metrics.demo", Direct: &demo.Metrics{E: e}}}
	h := s.Handler()
	for _, p := range []string{
		"/api/qos/plan/points?tiers=4&headroom=1.5&days=30&tzo=-120",
		"/api/qos/plan?tiers=4&headroom=1.5&days=30&tzo=-120&limit=25",
		"/api/qos/plan/points?tiers=3&headroom=1.5&days=30&tzo=-120",
		"/api/qos?limit=2000",
	} {
		t0 := time.Now()
		if code := get(t, h, p, nil); code != 200 {
			t.Fatalf("%s: %d", p, code)
		}
		t.Logf("%-70s %v", p, time.Since(t0).Round(time.Millisecond))
	}
	// A new topology snapshot (every few minutes on site) keeps the plan.
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	t0 := time.Now()
	get(t, h, "/api/qos/plan/points?tiers=4&headroom=1.5&days=30&tzo=-120", nil)
	if d := time.Since(t0); d > time.Second {
		t.Errorf("the plan after a snapshot swap took %v: reloaded", d)
	}
	// The editor (QosEditor.tsx tierOf and its legend) counts from the points
	// what the tier cards say: VMs per tier and how many went over.
	var pts QoSPoints
	var plan QoSPlanResp
	get(t, h, "/api/qos/plan/points?tiers=4&headroom=1.5&days=30&tzo=-120", &pts)
	get(t, h, "/api/qos/plan?tiers=4&headroom=1.5&days=30&tzo=-120&limit=1", &plan)
	c, over := make([]int, len(pts.Limits)+1), make([]int, len(pts.Limits)+1)
	for i := range pts.Need {
		tier := len(pts.Limits) // above every proposed tier: the top one
		if pts.Flags[i]&1 == 1 {
			tier = 1
		} else {
			for j, l := range pts.Limits {
				if l*pts.Fill >= pts.Need[i]-1e-9 {
					tier = j + 1
					break
				}
			}
		}
		c[tier]++
		if tier > 0 && pts.Over[i] > pts.Limits[tier-1] {
			over[tier]++
		}
	}
	for _, x := range plan.Tiers {
		if c[x.No] != x.VMs || over[x.No] != x.Over {
			t.Errorf("tier %d: editor %d VMs, %d over; cards %d VMs, %d over", x.No, c[x.No], over[x.No], x.VMs, x.Over)
		}
	}
	// Run the daily analysis again on demand: progress, then the new plan in use.
	t0 = time.Now()
	var st QoSRunStatus
	if code := post(t, h, "/api/qos/plan/run", nil, &st); code != 200 || !st.Running {
		t.Fatalf("run: %d %+v", code, st)
	}
	before := st.BuiltAt
	steps := map[int]bool{}
	for st.Running {
		time.Sleep(50 * time.Millisecond)
		get(t, h, "/api/qos/plan/run", &st)
		steps[st.Step] = true
	}
	t.Logf("run on demand %v (%d ms), %d progress values, %d VMs", time.Since(t0).Round(time.Millisecond), st.TookMs, len(steps), st.VMs)
	if st.Error != "" || st.VMs < 30000 || st.BuiltAt == "" || st.BuiltAt == before {
		t.Errorf("after the run %+v", st)
	}
	t0 = time.Now()
	get(t, h, "/api/qos/plan/points?tiers=4&headroom=1.5&days=30&tzo=-120", nil)
	if d := time.Since(t0); d > 300*time.Millisecond {
		t.Errorf("the plan right after a run took %v: not rebuilt by the run", d)
	}
	rec := s.qosRecent.list()
	if len(rec) != 2 || !strings.Contains(rec[1]+rec[0], "tzo=-120") {
		t.Errorf("recent plan settings %q", rec)
	}
}
