package api

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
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
		_, _, err = srv.pickGameVM(context.Background(), ref.Snap, sc, "sim", srv.gamePicker(httptest.NewRequest("GET", "/api/gameday/plan", nil)), nil, pickBudget)
		ref.Release()
		if err != nil {
			t.Fatalf("%s: pick: %v", id, err)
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
	// A lab game never lands on a production-looking VM.
	var lp gamePlan
	if c := get(t, h, "/api/gameday/plan?mode=lab&master=1&scenario=case-01", &lp); c == 200 && lp.VM != "" {
		vc, name, _ := vmArg(lp.VM)
		if !gameday.TestNames(name) && !gameday.TestNames(vc) {
			t.Errorf("lab pick %s does not look like test gear", lp.VM)
		}
	}
}
