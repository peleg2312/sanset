package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/topology"
)

func gameDemo(t *testing.T) (*demo.Estate, http.Handler, *Server) {
	t.Helper()
	e := demo.Build(demo.Scale{VCenters: 4, Hosts: 400, VMs: 6000})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Events: demo.Events(e)}
	return e, s.Handler(), s
}

func getH(t *testing.T, h http.Handler, path string, hdr map[string]string, out any) int {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	h.ServeHTTP(rec, req)
	if out != nil && rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	return rec.Code
}

// Every simulated scenario, played on a healthy VM of the demo estate:
// the player's practice view must name the scenario's cause, and everyone
// else (no header) must still see the VM healthy.
func TestGameDaySimulated(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e, h, _ := gameDemo(t)
	isClean := map[string]bool{}
	clean := func(vc, name string) bool {
		k := vc + "/" + name
		if v, ok := isClean[k]; ok {
			return v
		}
		var d Diagnosis
		ok := get(t, h, "/api/vms/"+vc+"/"+name+"/diagnosis", &d) == 200 && d.Verdict.State == "clean"
		isClean[k] = ok
		return ok
	}
	busy := map[string]bool{} // groups slow or above 2 ms: a slow VM would make them count
	for _, g := range e.Groups {
		if g.Hot > 0 || g.Base >= 1.8 || g.IOLimit > 0 {
			busy[g.Array+"/"+g.Name] = true
		}
	}
	for _, sc := range gameday.All() {
		if !sc.HasSim {
			continue
		}
		t.Run(sc.ID, func(t *testing.T) {
			var vm demo.VMInfo
			tried := 0
			for _, v := range e.VMs {
				if v.Hot > 0 || v.OIO > 0 || v.Ready > 0 || busy[v.Array+"/"+v.Group] {
					continue
				}
				tried++
				var p gamePlan
				if get(t, h, "/api/gameday/plan?mode=sim&scenario="+sc.ID+"&vm="+v.VC+"/"+v.Name, &p) != 200 || !p.Fits {
					continue
				}
				if strings.Contains(strings.Join(gameday.VarNames(sc.Story), " "), "fi") && !strings.Contains(p.Story, " ") {
					continue
				}
				if clean(v.VC, v.Name) {
					vm = v
					break
				}
			}
			if vm.Name == "" {
				t.Fatalf("no healthy VM fits %s", sc.ID)
			}
			var view gameView
			if c := post(t, h, "/api/gameday/runs", startReq{Scenario: sc.ID, Mode: "sim", VM: vm.VC + "/" + vm.Name}, &view); c != 200 {
				t.Fatalf("start: %d", c)
			}
			defer post(t, h, "/api/gameday/runs/"+view.Run.ID+"/stop", map[string]string{"status": "stopped"}, nil)
			var d Diagnosis
			if c := getH(t, h, "/api/vms/"+vm.VC+"/"+vm.Name+"/diagnosis", map[string]string{practiceHeader: view.Run.ID}, &d); c != 200 {
				t.Fatalf("practice diagnosis: %d", c)
			}
			if !sc.Detected(d.Verdict.Case) {
				t.Errorf("%s on %s: practice view says %q (%s), want %s", sc.ID, vm.Name, d.Verdict.Case, d.Verdict.Title, sc.Cause)
				for _, hp := range d.Hops {
					b, _ := json.Marshal(hp)
					t.Logf("hop %s", b)
				}
			}
			var real Diagnosis
			get(t, h, "/api/vms/"+vm.VC+"/"+vm.Name+"/diagnosis", &real)
			if real.Verdict.State != "clean" {
				t.Errorf("%s: the game leaked to the normal view: %q", sc.ID, real.Verdict.Case)
			}
			// Changes are off in the practice view.
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/api/plans", strings.NewReader("{}"))
			req.Header.Set(practiceHeader, view.Run.ID)
			req.Header.Set("Content-Type", "application/json")
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("POST in practice view: %d, want 403", rec.Code)
			}
		})
	}
}

func TestGameDayFlow(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e, h, _ := gameDemo(t)
	var vm demo.VMInfo
	for _, v := range e.VMs {
		var p gamePlan
		if v.Hot == 0 && get(t, h, "/api/gameday/plan?mode=lab&scenario=quiet-throttle&vm="+v.VC+"/"+v.Name, &p) == 200 && p.Fits {
			vm = v
			if len(p.Missing) > 0 {
				t.Fatalf("missing %v", p.Missing)
			}
			all := ""
			for _, s := range p.Lab.Do {
				all += s.Cmd + "\n"
			}
			if strings.Contains(all, "{{") || strings.Contains(all, "<") || !strings.Contains(all, "lun modify -vserver ") {
				t.Fatalf("commands not filled: %s", all)
			}
			break
		}
	}
	if vm.Name == "" {
		t.Fatal("no NetApp VM")
	}
	var view gameView
	if c := post(t, h, "/api/gameday/runs", startReq{Scenario: "quiet-throttle", Mode: "lab", VM: vm.VC + "/" + vm.Name}, &view); c != 200 {
		t.Fatalf("start: %d", c)
	}
	if view.Reveal != nil {
		t.Fatal("answer shown while playing")
	}
	var notes struct{ Practice []practiceNote }
	get(t, h, "/api/gameday/notes", &notes)
	if len(notes.Practice) != 1 || !strings.Contains(strings.Join(notes.Practice[0].Objects, " "), vm.Name) {
		t.Fatalf("practice note: %+v", notes)
	}
	post(t, h, "/api/gameday/runs/"+view.Run.ID+"/hint", nil, &view)
	if len(view.Hints) != 1 {
		t.Fatalf("hints: %v", view.Hints)
	}
	right := ""
	for _, o := range view.FixOpts {
		if strings.HasPrefix(o.Label, "Take the QoS policy off") {
			right = o.Value
		}
	}
	post(t, h, "/api/gameday/runs/"+view.Run.ID+"/answer", GameAnswer{Cause: "na-throttle", Where: "array", Fix: right}, &view)
	if view.Run.Score == nil || view.Run.Score.Points < 90 || view.Reveal == nil || view.Run.Status != "solved" {
		t.Fatalf("score: %+v", view.Run.Score)
	}
	var ck gameCheck
	if c := get(t, h, "/api/gameday/runs/"+view.Run.ID+"/check", &ck); c != 200 || len(ck.Points) == 0 {
		t.Fatalf("check: %d %+v", c, ck)
	}
	// Replay of the last hour.
	var rp struct{ Points []gamePoint }
	now := time.Now().UTC()
	if c := get(t, h, "/api/gameday/replay?vm="+vm.VC+"/"+vm.Name+"&from="+now.Add(-time.Hour).Format(time.RFC3339)+"&to="+now.Format(time.RFC3339), &rp); c != 200 || len(rp.Points) == 0 {
		t.Fatalf("replay: %d", c)
	}
}

func TestGameScore(t *testing.T) {
	sc, _ := gameday.Get("narrow-pipe")
	r := GameRun{ID: "x", Start: time.Now().Add(-5 * time.Minute), Hints: 1}
	var fix string
	for _, o := range fixOptions(sc, r.ID) {
		if o.Label == sc.Fix {
			fix = o.Value
		}
	}
	g := scoreAnswer(sc, r, GameAnswer{Cause: sc.Cause, Where: sc.Where, Fix: fix, At: time.Now()})
	if !g.CauseOK || !g.WhereOK || !g.FixOK || g.Points < 100 {
		t.Fatalf("%+v", g)
	}
	if len(fixOptions(sc, "y")) != 4 {
		t.Fatal("4 fix options")
	}
}
