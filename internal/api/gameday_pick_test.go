package api

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/topology"
)

// SANset picks the test VM itself: a plan with no vm names a VM the case
// fits, the same VM again for the same tab, and a start with no vm (a case
// or "Surprise me") runs on a VM it picked.
func TestGameDayAutoPick(t *testing.T) {
	_, h, srv := gameDemo(t)
	old := pickBudget
	pickBudget = 60 * time.Second // -race runs the plans many times slower; the answer limit is not under test here
	t.Cleanup(func() { pickBudget = old })
	for _, id := range []string{"quiet-throttle", "the-ceiling", "rebuild", "queue-jam"} {
		sc, _ := gameday.Get(id)
		// The pick itself, with no 10 s answer limit (slow under -race); the
		// plan below then reads the VM kept for this player and tab.
		ref, err := srv.Snaps.Acquire()
		if err != nil {
			t.Fatal(err)
		}
		d, pp, err := srv.pickGameVM(context.Background(), ref.Snap, sc, "sim", srv.gamePicker(httptest.NewRequest("GET", "/api/gameday/plan", nil)), nil, pickBudget, pickWhere{})
		ref.Release()
		if err != nil {
			t.Fatalf("%s: pick: %v", id, err)
		}
		// The game's device is on the case's platform (a NetApp case on a NetApp disk).
		if want := platformDevice(sc, d); want != "" && pp.NAA != want {
			t.Errorf("%s: game device %s, want the VM's %v disk %s", id, pp.NAA, sc.Platforms, want)
		}
		on := false
		for _, r := range d.Paths {
			if r.NAA == pp.NAA && (id == "quiet-throttle" && r.NetApp != nil || id == "the-ceiling" && len(r.StorageGroups) > 0 || id == "rebuild" && r.PFVolume != "" || id == "queue-jam") {
				on = true
			}
		}
		if !on {
			t.Errorf("%s: picked %s/%s, device %s is not on the case's platform", id, d.VC, d.Name, pp.NAA)
		}
		var p gamePlan
		if c := get(t, h, "/api/gameday/plan?mode=sim&scenario="+gameday.CaseID(sc.ID), &p); c != 200 || !p.Fits || p.VM == "" {
			t.Fatalf("%s: plan with no vm: %d fits=%v vm=%q why=%q", id, c, p.Fits, p.VM, p.Why)
		}
		var again gamePlan
		if get(t, h, "/api/gameday/plan?mode=sim&scenario="+gameday.CaseID(sc.ID), &again); again.VM != p.VM {
			t.Errorf("%s: picked %s then %s", id, p.VM, again.VM)
		}
	}
	// A VM chosen by hand with no NetApp disk does not fit a NetApp case.
	var pm gamePlan
	scPM, _ := gameday.Get("the-ceiling")
	get(t, h, "/api/gameday/plan?mode=sim&scenario="+gameday.CaseID(scPM.ID), &pm)
	if vc, name, ok := vmArg(pm.VM); ok {
		ref, _ := srv.Snaps.Acquire()
		d, _ := ref.Snap.VM(context.Background(), vc, name)
		ref.Release()
		if d != nil && !slices.ContainsFunc(d.Paths, func(r topology.PathRow) bool { return r.NetApp != nil }) {
			scNA, _ := gameday.Get("quiet-throttle")
			var np gamePlan
			if get(t, h, "/api/gameday/plan?mode=sim&scenario="+gameday.CaseID(scNA.ID)+"&vm="+pm.VM, &np); np.Fits {
				t.Errorf("NetApp case on %s (no NetApp disk) fits", pm.VM)
			}
		}
	}
	var view gameView
	if c := post(t, h, "/api/gameday/runs", startReq{Scenario: "case-01", Mode: "sim"}, &view); c != 200 || view.Run.VM == "" {
		t.Fatalf("start with no vm: %d %+v", c, view.Run)
	}
	post(t, h, "/api/gameday/runs/"+view.Run.ID+"/stop", map[string]string{"status": "stopped"}, nil)
	var rv gameView
	if c := post(t, h, "/api/gameday/runs", startReq{Scenario: "random", Mode: "sim"}, &rv); c != 200 || rv.Run.VM == "" {
		t.Fatalf("surprise with no vm: %d %+v", c, rv.Run)
	}
	post(t, h, "/api/gameday/runs/"+rv.Run.ID+"/stop", map[string]string{"status": "stopped"}, nil)
	// Narrowed to a vCenter: the pick stays in it.
	var vp gamePlan
	if c := get(t, h, "/api/gameday/plan?mode=sim&scenario=case-09&vc=vcsa-prod-02", &vp); c == 200 && !strings.HasPrefix(vp.VM, "vcsa-prod-02/") {
		t.Errorf("vc=vcsa-prod-02 picked %s", vp.VM)
	}
	// A lab game never lands on a production-looking VM.
	var lp gamePlan
	if c := get(t, h, "/api/gameday/plan?mode=lab&master=1&scenario=case-01", &lp); c == 200 && lp.VM != "" {
		vc, name, _ := vmArg(lp.VM)
		if !gameday.TestNames(name) && !gameday.TestNames(vc) {
			t.Errorf("lab pick %s does not look like test gear", lp.VM)
		}
	}
}
