package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestQoSDemo: the QoS page at full scale lists the limits of every platform
// the demo has, the ones at their limit first, with the VMs behind them, and
// its filters and per-vCenter roll-up agree with the list.
func TestQoSDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var r QoSResp
	start := time.Now()
	if code := get(t, h, "/api/qos?limit=100000", &r); code != 200 {
		t.Fatalf("status %d", code)
	}
	cold := time.Since(start)
	start = time.Now()
	get(t, h, "/api/qos?state=held", &QoSResp{})
	warm := time.Since(start)
	t.Logf("cold %v, warm %v, %d rows, counts %+v", cold, warm, len(r.Rows), r.Counts)
	if warm > 300*time.Millisecond {
		t.Errorf("a filtered answer from the cache took %v", warm)
	}
	by := map[string]int{}
	held := map[string]int{}
	for _, x := range r.Rows {
		by[x.Platform]++
		if x.State == "held" {
			held[x.Platform]++
		}
		if x.State == "" || x.Why == "" || x.ID == "" {
			t.Errorf("row without state/why/id: %+v", x)
		}
		if x.Platform == "vmware" && x.System != demo.DirectVC {
			t.Errorf("VM disk limit outside the direct vCenter: %+v", x)
		}
	}
	for _, p := range []string{"ontap", "powermax", "powerflex", "vmware"} {
		if by[p] == 0 {
			t.Errorf("no %s limit (rows by platform %v)", p, by)
		}
	}
	for _, p := range []string{"ontap", "powermax", "vmware"} {
		if held[p] == 0 {
			t.Errorf("no %s limit holding back (held %v)", p, held)
		}
	}
	if r.Rows[0].State != "held" {
		t.Errorf("first row %s, want a held one first", r.Rows[0].State)
	}
	if r.Counts.Limits != len(r.Rows) || r.Counts.Held != held["ontap"]+held["powermax"]+held["powerflex"]+held["vmware"] {
		t.Errorf("counts %+v vs %d rows, held %v", r.Counts, len(r.Rows), held)
	}
	if r.Counts.VMsBehind == 0 {
		t.Error("no VM behind any limit")
	}
	// The NetApp throttle case: a policy holding I/O back with a throttle delay.
	var throttled bool
	for _, x := range r.Rows {
		if x.Platform == "ontap" && x.State == "held" && x.HeldUnit == "ms" && x.Held > 0.5 {
			throttled = true
		}
	}
	if !throttled {
		t.Error("no NetApp policy with a throttle delay")
	}
	// Per vCenter: every vCenter listed; the direct one has its disk limits read.
	if len(r.VCenters) < 10 {
		t.Errorf("%d vCenters", len(r.VCenters))
	}
	for _, v := range r.VCenters {
		if v.VC == demo.DirectVC && v.DiskLimits == 0 {
			t.Errorf("%s: no disk limits counted", v.VC)
		}
	}
	// vc filter: only rows touching that vCenter.
	var f QoSResp
	get(t, h, "/api/qos?vc="+demo.DirectVC+"&limit=100000", &f)
	for _, x := range f.Rows {
		ok := false
		for _, v := range x.VCs {
			ok = ok || v == demo.DirectVC
		}
		if !ok {
			t.Errorf("vc filter kept %+v", x)
		}
	}
	if len(f.Rows) == 0 || len(f.Rows) >= len(r.Rows) {
		t.Errorf("vc filter: %d of %d rows", len(f.Rows), len(r.Rows))
	}
	// platform + state filter.
	get(t, h, "/api/qos?platform=powermax&state=held", &f)
	for _, x := range f.Rows {
		if x.Platform != "powermax" || x.State != "held" {
			t.Errorf("platform/state filter kept %+v", x)
		}
	}
	if len(r.Checks) == 0 || r.Checks[0].Tone != "crit" {
		t.Errorf("checks %+v", r.Checks)
	}
	if len(r.Systems) == 0 || len(r.Levels) == 0 {
		t.Errorf("%d systems, %d service levels", len(r.Systems), len(r.Levels))
	}

	// The tier plan.
	var pl QoSPlanResp
	start = time.Now()
	if code := get(t, h, "/api/qos/plan", &pl); code != 200 {
		t.Fatalf("plan status %d", code)
	}
	t.Logf("plan cold %v: %d VMs, idle %d, tiers %+v, looks %v, notes %v", time.Since(start), pl.InScope, pl.Idle, pl.Tiers, pl.LookCount, pl.Notes)
	if len(pl.Tiers) != 4 {
		t.Errorf("%d tiers, want 4", len(pl.Tiers))
	}
	inTiers := 0
	for i, x := range pl.Tiers {
		inTiers += x.VMs
		if i > 0 && x.Limit <= pl.Tiers[i-1].Limit {
			t.Errorf("tier limits not rising: %+v", pl.Tiers)
		}
		if x.NeedMax > x.Limit*0.8+1e-6 {
			t.Errorf("tier %d: need %v over 80%% of %v", x.No, x.NeedMax, x.Limit)
		}
	}
	if inTiers != pl.InScope || pl.InScope < 30000 {
		t.Errorf("%d VMs in tiers, %d in scope", inTiers, pl.InScope)
	}
	for _, k := range []string{"shift", "peak", "over", "routine", "latency"} {
		if pl.LookCount[k] == 0 {
			t.Errorf("no VM with look %s: %v", k, pl.LookCount)
		}
	}
	if len(pl.VMs) != 50 && len(pl.VMs) != 25 || pl.Total != pl.InScope {
		t.Errorf("page %d rows of %d", len(pl.VMs), pl.Total)
	}
	start = time.Now()
	var pv QoSPlanResp
	get(t, h, "/api/qos/plan?vc="+demo.DirectVC+"&look=shift&tiers=3", &pv)
	t.Logf("plan warm, one vCenter: %v, %d VMs, %d shifted", time.Since(start), pv.InScope, pv.Total)
	if time.Since(start) > time.Second {
		t.Errorf("a scoped plan took %v", time.Since(start))
	}
	for _, v := range pv.VMs {
		if v.VC != demo.DirectVC || v.Shift == "" {
			t.Errorf("filter kept %+v", v)
		}
	}
	if len(pv.Tiers) != 3 || len(pv.ByVC) != 1 {
		t.Errorf("scoped: %d tiers, %d vCenters", len(pv.Tiers), len(pv.ByVC))
	}
	// Limits by hand: a VM above the top one has no tier.
	get(t, h, "/api/qos/plan?limits=500,1000&look=notier", &pv)
	if pv.Total == 0 || !pv.Manual {
		t.Errorf("hand limits: %d with no tier, manual %v", pv.Total, pv.Manual)
	}
	if len(pl.BySystem) == 0 || len(pl.ByCluster) == 0 {
		t.Errorf("%d systems, %d clusters", len(pl.BySystem), len(pl.ByCluster))
	}
}
