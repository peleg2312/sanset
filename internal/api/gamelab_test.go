package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/gamelab"
	"github.com/peleg2312/sanset/internal/sim"
)

func postH(t *testing.T, h http.Handler, path string, body any, out any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if out != nil && rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	if rec.Code != 200 {
		t.Logf("%s: %d %s", path, rec.Code, rec.Body.String())
	}
	return rec.Code
}

// Lab mode end to end on sansim's lab gear: preview, confirm by typing the
// system name, apply, rollback with the back-to-normal check, auto-undo on
// the timer, undo when the game stops, and who may apply.
func TestGameLab(t *testing.T) {
	gear, err := sim.StartLabGear(t.TempDir(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gear.Close()
	t.Setenv("SANSET_LAB_PW_T", sim.LabPassword)
	lab := config.GameLab{Systems: []config.LabSystem{
		{Name: "lab-ntap-01", Type: "ontap", URL: gear.ONTAPURL, Username: sim.LabUser, PasswordEnv: "SANSET_LAB_PW_T", Insecure: true},
		{Name: "lab-mds-01", Type: "mds", URL: gear.MDSURL, Username: sim.LabUser, PasswordEnv: "SANSET_LAB_PW_T", Insecure: true},
		{Name: "lab-vc-01", Type: "vcenter", URL: gear.VC.URL(), Username: sim.LabUser, PasswordEnv: "SANSET_LAB_PW_T", Insecure: true},
	}}
	if err := lab.Validate(nil); err != nil {
		t.Fatal(err)
	}
	NewLabExecutor = gamelab.New
	t.Cleanup(func() { NewLabExecutor = nil })
	s := &Server{Snaps: &Snapshots{}}
	h := s.Handler()
	s.SetGameLab(lab) // off
	ctx := context.Background()
	add := func(id, scenario, master string, vars map[string]string) {
		err := s.games().update(ctx, func(r []GameRun) ([]GameRun, error) {
			return append(r, GameRun{ID: id, Scenario: scenario, Mode: "lab", Player: "anonymous", Master: master, Vars: vars, Start: time.Now(), Status: "running"}), nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	add("g1", "quiet-throttle", "", map[string]string{"na_cluster": "lab-ntap-01", "na_svm": "svm_lab", "na_path": "/vol/lab_vol1/lun2", "na_volume": "lab_vol1", "test_dir": "/mnt/x"})

	var v labView
	if getH(t, h, "/api/gameday/runs/g1/lab", nil, &v) != 200 || v.Enabled || v.Why == "" {
		t.Fatalf("lab off: %+v", v)
	}
	if c := postH(t, h, "/api/gameday/runs/g1/lab/apply", map[string]any{"step": 1, "confirm": "lab-ntap-01"}, nil); c != http.StatusForbidden {
		t.Fatalf("apply with lab mode off: %d", c)
	}
	lab.Enabled = true
	s.SetGameLab(lab)
	getH(t, h, "/api/gameday/runs/g1/lab", nil, &v)
	if len(v.Steps) != 1 || v.Steps[0].Step != 1 || !v.Steps[0].Listed || v.Steps[0].Preview == nil || len(v.Steps[0].Preview.Calls) == 0 || v.Steps[0].Err != "" {
		t.Fatalf("steps: %+v", v.Steps)
	}
	if c := postH(t, h, "/api/gameday/runs/g1/lab/apply", map[string]any{"step": 1, "confirm": "lab-ntap"}, nil); c != http.StatusBadRequest {
		t.Fatalf("wrong confirm: %d", c)
	}
	if c := postH(t, h, "/api/gameday/runs/g1/lab/apply", map[string]any{"step": 2, "confirm": "lab-ntap-01"}, nil); c != http.StatusBadRequest {
		t.Fatalf("a load step: %d", c)
	}
	if c := postH(t, h, "/api/gameday/runs/g1/lab/apply", map[string]any{"step": 1, "confirm": "lab-ntap-01"}, &v); c != 200 {
		t.Fatalf("apply: %d", c)
	}
	if p := gear.ONTAP.LUNPolicy("/vol/lab_vol1/lun2"); p != "gd_pol_1" || v.Open != 1 || v.Run.UndoAt == nil || !v.Steps[0].Applied {
		t.Fatalf("after apply: policy %q, %+v", p, v)
	}
	if c := postH(t, h, "/api/gameday/runs/g1/lab/apply", map[string]any{"step": 1, "confirm": "lab-ntap-01"}, nil); c != http.StatusConflict {
		t.Fatalf("apply twice: %d", c)
	}
	if c := postH(t, h, "/api/gameday/runs/g1/lab/rollback", nil, &v); c != 200 {
		t.Fatalf("rollback: %d", c)
	}
	ch := v.Run.Changes[0]
	if p := gear.ONTAP.LUNPolicy("/vol/lab_vol1/lun2"); p != "pg_gold" || gear.ONTAP.HasPolicy("gd_pol_1") || v.Open != 0 || ch.Back == nil || !*ch.Back || ch.UndoErr != "" {
		t.Fatalf("after rollback: policy %q, game policy kept %v, %+v", p, gear.ONTAP.HasPolicy("gd_pol_1"), ch)
	}

	// Auto-undo: the timer passes, the loop puts it back.
	if c := postH(t, h, "/api/gameday/runs/g1/lab/apply", map[string]any{"step": 1, "confirm": "lab-ntap-01"}, &v); c != 200 {
		t.Fatalf("apply again: %d", c)
	}
	s.labUndoDue(ctx, "me", time.Now().Add(30*time.Minute))
	if p := gear.ONTAP.LUNPolicy("/vol/lab_vol1/lun2"); p != "gd_pol_1" {
		t.Fatalf("undone before its time: %q", p)
	}
	s.labUndoDue(ctx, "me", time.Now().Add(61*time.Minute))
	getH(t, h, "/api/gameday/runs/g1/lab", nil, &v)
	if p := gear.ONTAP.LUNPolicy("/vol/lab_vol1/lun2"); p != "pg_gold" || v.Open != 0 || v.Run.Changes[1].UndoBy != "auto-undo (the game's timer)" {
		t.Fatalf("auto-undo: policy %q, %+v", p, v.Run.Changes)
	}

	// Stopping a game undoes first.
	if c := postH(t, h, "/api/gameday/runs/g1/lab/apply", map[string]any{"step": 1, "confirm": "lab-ntap-01"}, nil); c != 200 {
		t.Fatal("apply 3")
	}
	if c := postH(t, h, "/api/gameday/runs/g1/stop", map[string]string{"status": "stopped"}, nil); c != 200 {
		t.Fatalf("stop: %d", c)
	}
	if p := gear.ONTAP.LUNPolicy("/vol/lab_vol1/lun2"); p != "pg_gold" {
		t.Fatalf("stop left the policy: %q", p)
	}
	if c := postH(t, h, "/api/gameday/runs/g1/lab/apply", map[string]any{"step": 1, "confirm": "lab-ntap-01"}, nil); c != http.StatusConflict {
		t.Fatalf("apply after the end: %d", c)
	}

	// A game set up by a master: the player neither applies nor sees the steps.
	add("g2", "ghost-path", "gm", map[string]string{"switch": "lab-mds-01", "zone": "lab_z_esx02", "vsan": "20", "zone_member": "member fcalias esx02_hba0", "zoneset": "lab_zs_b"})
	getH(t, h, "/api/gameday/runs/g2/lab", nil, &v)
	if len(v.Steps) != 0 || v.Why == "" {
		t.Fatalf("player sees master's steps: %+v", v)
	}
	if c := postH(t, h, "/api/gameday/runs/g2/lab/apply", map[string]any{"step": 0, "confirm": "lab-mds-01"}, nil); c != http.StatusForbidden {
		t.Fatalf("player applies a master's game: %d", c)
	}

	// MDS zoning and vCenter, through the same API, with no master.
	for _, tc := range []struct {
		id, scenario, sys string
		vars              map[string]string
		changed, back     func() bool
	}{
		{"g3", "ghost-path", "lab-mds-01", map[string]string{"switch": "lab-mds-01", "zone": "lab_z_esx02", "vsan": "20", "zone_member": "member fcalias esx02_hba0", "zoneset": "lab_zs_b"},
			func() bool { return !slices.Contains(gear.MDS.Zone("lab_z_esx02", "20"), "member fcalias esx02_hba0") },
			func() bool { return slices.Contains(gear.MDS.Zone("lab_z_esx02", "20"), "member fcalias esx02_hba0") }},
		{"g4", "narrow-pipe", "lab-mds-01", map[string]string{"pc_switch": "lab-mds-01", "pc_member": "fc1/3", "slow_speed": "4000"},
			func() bool { sp, _ := gear.MDS.Port("fc1/3"); return sp == "4000" },
			func() bool { sp, _ := gear.MDS.Port("fc1/3"); return sp != "4000" }},
	} {
		add(tc.id, tc.scenario, "", tc.vars)
		getH(t, h, "/api/gameday/runs/"+tc.id+"/lab", nil, &v)
		if len(v.Steps) != 1 || v.Steps[0].Err != "" {
			t.Fatalf("%s steps: %+v", tc.id, v.Steps)
		}
		if c := postH(t, h, "/api/gameday/runs/"+tc.id+"/lab/apply", map[string]any{"step": v.Steps[0].Step, "confirm": tc.sys}, &v); c != 200 || !tc.changed() {
			t.Fatalf("%s apply: %d", tc.id, c)
		}
		if c := postH(t, h, "/api/gameday/runs/"+tc.id+"/lab/rollback", nil, &v); c != 200 || !tc.back() || v.Open != 0 {
			t.Fatalf("%s rollback: %d %+v", tc.id, c, v.Run)
		}
	}
	add("g5", "one-lane-road", "", map[string]string{"vc": "lab-vc-01", "vc_host": "x", "host": "DC0_C0_H0", "naa": sim.LabNAA})
	getH(t, h, "/api/gameday/runs/g5/lab", nil, &v)
	if len(v.Steps) != 1 || v.Steps[0].Err != "" || v.Steps[0].Type != "vcenter" {
		t.Fatalf("vc steps: %+v", v.Steps)
	}
	if c := postH(t, h, "/api/gameday/runs/g5/lab/apply", map[string]any{"step": v.Steps[0].Step, "confirm": "lab-vc-01"}, &v); c != 200 || v.Run.Changes[0].Before["policy"] == "" {
		t.Fatalf("vc apply: %d %+v", c, v.Run)
	}
	if c := postH(t, h, "/api/gameday/runs/g5/answer", map[string]string{"cause": "host-psp-not-rr", "where": "host", "fix": "x"}, nil); c != 200 {
		t.Fatalf("answer: %d", c)
	}
	getH(t, h, "/api/gameday/runs/g5/lab", nil, &v)
	if v.Open != 0 || v.Run.Changes[0].Back == nil || !*v.Run.Changes[0].Back {
		t.Fatalf("answer left the change: %+v", v.Run.Changes)
	}
}
