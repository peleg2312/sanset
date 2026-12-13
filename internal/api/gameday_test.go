package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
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
	t.Cleanup(snaps.Close)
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
	e, h, srv := gameDemo(t)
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
	unfit := e.Unfit() // VMs on a demo case's or a permanent fault's path (demo permanent.go)
	for _, sc := range gameday.All() {
		if !sc.HasSim {
			continue
		}
		t.Run(sc.ID, func(t *testing.T) {
			var vm demo.VMInfo
			tried := 0
			for _, v := range e.VMs {
				if v.Hot > 0 || v.OIO > 0 || v.Ready > 0 || busy[v.Array+"/"+v.Group] || unfit[v.VC+"/"+v.Name] != "" {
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
			full := view.Run.Vars // the player's view hides the root: read the stored run
			if runs, err := srv.games().runs(context.Background()); err == nil {
				for _, g := range runs {
					if g.ID == view.Run.ID {
						full = g.Vars
					}
				}
			}
			gameClues(t, h, sc, view, d, full)
			if runs, err := srv.games().runs(context.Background()); err == nil {
				for _, g := range runs {
					if g.ID == view.Run.ID {
						consistent(t, srv, sc, g)
					}
				}
			}
			if sc.ID == "busy-neighbour" {
				busyNeighbourVolumes(t, h, srv, sc, view, full)
			}
			pmaxGroupPage(t, h, sc, view, full)
			lunLatencyChart(t, h, sc, view, full)
			// The player's view names no answer (the network tab shows it all).
			if view.Run.Scenario == sc.ID || !strings.HasPrefix(view.Run.Scenario, "case-") || view.Run.NAA != "" || len(view.Run.Vars) > 3 {
				t.Errorf("%s: the player's run shows scenario %q, naa %q, vars %v", sc.ID, view.Run.Scenario, view.Run.NAA, view.Run.Vars)
			}
			// "What changed": the VM's latency rose at the game's start (an hour
			// before it, gameday.SimLead), and something besides it rose too.
			var rs VMRises
			if c := getH(t, h, "/api/vms/"+vm.VC+"/"+vm.Name+"/rises", map[string]string{practiceHeader: view.Run.ID}, &rs); c != 200 || rs.Began == 0 || len(rs.Changes) < 2 {
				t.Errorf("%s: rises %d, began %d, changes %+v", sc.ID, c, rs.Began, rs.Changes)
			}
			// The game's problem is new, not usual at this hour; its daily
			// routines (Rule.Daily) read as usual.
			for _, ch := range rs.Changes {
				if ch.Kind == "latency" && ch.IsUsual {
					t.Errorf("%s: the game's latency reads as usual at this hour", sc.ID)
				}
			}
			// A setting someone changed shows as one, with before and after.
			if want := map[string]string{"quiet-throttle": "QoS policy", "the-ceiling": "Host I/O limit", "narrow-door": "Device queue depth (DQLEN)"}[sc.ID]; want != "" {
				found := false
				for _, ch := range rs.Changes {
					found = found || ch.Kind == "config" && ch.What == want && ch.After != "" && ch.Before != ""
				}
				if !found {
					t.Errorf("%s: no %q setting change in %+v", sc.ID, want, rs.Changes)
				}
			}
			if sc.ID == "dirty-fibre" && !rs.UsualLoadNewHurt {
				t.Errorf("dirty-fibre: the VM's daily backup should read usual and the latency new: %+v", rs.Changes)
			}
			// The port card's "Who drives the load" names the VM that fills the port.
			if want := map[string]string{"narrow-pipe": vm.Name, "midnight-copy": full["root"]}[sc.ID]; want != "" {
				var pl PortLoad
				if c := getH(t, h, "/api/fabric/port-load?switch="+url.QueryEscape(full["switch"])+"&port="+url.QueryEscape(full["port"]), map[string]string{practiceHeader: view.Run.ID}, &pl); c != 200 || len(pl.VMs) == 0 || pl.VMs[0].VM != want {
					t.Errorf("%s: port-load %d, busiest VMs %+v, want %s first", sc.ID, c, pl.VMs, want)
				}
				if len(pl.Hosts) == 0 || pl.Hosts[0].MBps == nil || *pl.Hosts[0].MBps < 1000 {
					t.Errorf("%s: port-load hosts %+v, want the game host's HBA busiest", sc.ID, pl.Hosts)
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

// pmaxGroupPage: a host I/O limit game's storage group page shows the key
// clue, "Time over its host I/O limit", and the group's write response time
// as the VM page's storage group step does (max(...) of one group).
func pmaxGroupPage(t *testing.T, h http.Handler, sc gameday.Scenario, view gameView, full map[string]string) {
	t.Helper()
	want := map[string][2]float64{"the-ceiling": {88, 9}, "pm-greedy-device": {62, 10}}[sc.ID]
	if want[0] == 0 {
		return
	}
	var p ObjPage
	if c := getH(t, h, "/api/obj/pmax-sg?array="+url.QueryEscape(full["pmax_array"])+"&sg="+url.QueryEscape(full["pmax_sg"]), map[string]string{practiceHeader: view.Run.ID}, &p); c != 200 {
		t.Fatalf("%s: storage group page: %d", sc.ID, c)
	}
	if m := metricOf(p.Metrics, "over"); m == nil || m.Now == nil || *m.Now < want[0]-0.5 {
		t.Errorf("%s: Time over its host I/O limit %+v, want %.0f%% (not nodata)", sc.ID, m, want[0])
	}
	if m := metricOf(p.Metrics, "wrt"); m == nil || m.Now == nil || *m.Now < want[1]-0.5 {
		t.Errorf("%s: storage group write response time %+v, want %.0f ms", sc.ID, m, want[1])
	}
}

// lunLatencyChart: the LUN's latency chart (max(...) of one LUN) reads the
// game's LUN latency, as the diagnosis does.
func lunLatencyChart(t *testing.T, h http.Handler, sc gameday.Scenario, view gameView, full map[string]string) {
	t.Helper()
	if sc.ID != "quiet-throttle" {
		return
	}
	var resp struct{ Series map[string][]Series }
	if c := getH(t, h, "/api/luns/"+full["naa"]+"/latency", map[string]string{practiceHeader: view.Run.ID}, &resp); c != 200 {
		t.Fatalf("%s: LUN latency: %d", sc.ID, c)
	}
	w := resp.Series["write"]
	if len(w) == 0 || len(w[0].Points) == 0 || w[0].Points[len(w[0].Points)-1][1] < 20 {
		t.Errorf("%s: LUN latency chart write %+v, want the game's 21 ms", sc.ID, w)
	}
}

// busyNeighbourVolumes: on the aggregate's page the VM's volume is as slow as
// its LUN, the other volumes a little slower than usual, the writer stays low.
func busyNeighbourVolumes(t *testing.T, h http.Handler, srv *Server, sc gameday.Scenario, view gameView, full map[string]string) {
	t.Helper()
	// A rule on the aggregate becomes one per volume on it: VictoriaMetrics'
	// "max by (volume)" answers carry no aggr label (the demo's do).
	per := 0
	for _, r := range srv.spreadAggrVolRules(gameday.FillRules(sc.Sim, full)) {
		if isAggrVolRule(r) {
			t.Errorf("busy-neighbour: rule on the aggregate left: %+v", r)
		}
		if r.Metric == "volume_avg_latency" && slices.Contains(r.Query, `volume="`+r.Labels["volume"]+`"`) {
			per++
		}
	}
	if per < 3 {
		t.Errorf("busy-neighbour: %d volume latency rules after the spread, want one per volume on the aggregate", per)
	}
	var p ObjPage
	if c := getH(t, h, "/api/obj/netapp-aggr?cluster="+url.QueryEscape(full["na_cluster"])+"&aggr="+url.QueryEscape(full["na_aggr"]), map[string]string{practiceHeader: view.Run.ID}, &p); c != 200 {
		t.Fatalf("aggregate page: %d", c)
	}
	if m := metricOf(p.Metrics, "lat"); m == nil || m.Now == nil || *m.Now < 10 {
		t.Errorf("busy-neighbour: worst volume latency %+v, want the VM's volume (>= 10 ms)", m)
	}
	others := 0
	for _, tb := range p.Tables {
		if tb.Key != "volumes" {
			continue
		}
		for _, r := range tb.Rows {
			if len(r.Cells) < 6 || r.Cells[5].Num == nil {
				continue
			}
			lat := *r.Cells[5].Num
			switch name := r.Cells[0].Text; name {
			case full["na_volume"]:
				if lat < 10 {
					t.Errorf("busy-neighbour: the VM's volume %s at %.1f ms, its LUN at 15", name, lat)
				}
			case full["root"]:
				if lat > 2 {
					t.Errorf("busy-neighbour: the writer %s at %.1f ms, want low", name, lat)
				}
			default:
				others++
				if lat < 2 || lat >= 10 {
					t.Errorf("busy-neighbour: volume %s at %.1f ms, want a modest rise (2-10 ms)", name, lat)
				}
			}
		}
	}
	if others == 0 {
		t.Errorf("busy-neighbour: no other volume on the aggregate's page")
	}
	// The VM's volume's own page reads the same.
	var vp ObjPage
	getH(t, h, "/api/obj/netapp-volume?cluster="+url.QueryEscape(full["na_cluster"])+"&svm="+url.QueryEscape(full["na_svm"])+"&volume="+url.QueryEscape(full["na_volume"]), map[string]string{practiceHeader: view.Run.ID}, &vp)
	if m := metricOf(vp.Metrics, "lat"); m == nil || m.Now == nil || *m.Now < 10 {
		t.Errorf("busy-neighbour: the VM's volume page latency %+v, want >= 10 ms", m)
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
		if v.Hot == 0 && get(t, h, "/api/gameday/plan?mode=lab&master=1&scenario=quiet-throttle&vm="+v.VC+"/"+v.Name, &p) == 200 && p.Fits {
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
	sc, _ := gameday.Get("one-eye-shut") // a case with no root: cause, where and fix make the whole score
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
	if len(fixOptions(sc, "y")) != 6 {
		t.Fatal("6 fix options")
	}
	// a cause next to the root (its symptom): half the cause points, no detective bonus
	near := scoreAnswer(sc, GameRun{ID: "x", Start: r.Start, Blind: true}, GameAnswer{Cause: sc.Accept[0], Where: sc.Where, Fix: fix, At: time.Now()})
	full := scoreAnswer(sc, GameRun{ID: "x", Start: r.Start, Blind: true}, GameAnswer{Cause: sc.Cause, Where: sc.Where, Fix: fix, At: time.Now()})
	if near.CauseOK || !near.CauseNear || full.Points-near.Points < 25+20 || !strings.Contains(strings.Join(near.Lines, "|"), "close:") {
		t.Fatalf("near %+v full %+v", near, full)
	}
	// a fix for a cause this case accepts is fair here too: never a decoy (docs/gamedays.md "Scoring")
	for _, seed := range []string{"a", "b", "c"} {
		var labels []string
		for _, o := range fixOptions(sc, seed) {
			labels = append(labels, o.Label)
		}
		for _, o := range gameday.All() {
			if o.Cause == sc.Accept[0] && o.Fix != sc.Fix && slices.Contains(labels, o.Fix) {
				t.Errorf("seed %s: the fix of %s (a near cause) is a decoy", seed, o.ID)
			}
		}
	}
}

func TestBlindObj(t *testing.T) {
	p := &ObjPage{Verdict: ObjVerdict{Tone: "crit", Title: "SG_X is over its host I/O limit"}, Problems: []ObjLine{{Text: "rebuilding"}},
		Metrics: []ObjMetric{{Key: "a", Note: "PowerMax holds its I/O back"}}}
	blindObj(p)
	if p.Verdict.Tone != "unknown" || strings.Contains(p.Verdict.Title, "limit") || p.Problems != nil || p.Metrics[0].Note != "" {
		t.Fatalf("%+v", p)
	}
}

// gameClues walks a game's clue path the way the player clicks it: each
// clue's number must show (bad or warn) in the practice view's "Why it is
// slow" step it names, and each page it links must answer in practice.
func gameClues(t *testing.T, h http.Handler, sc gameday.Scenario, view gameView, d Diagnosis, full map[string]string) {
	t.Helper()
	hdr := map[string]string{practiceHeader: view.Run.ID}
	if sc.Root != nil && len(view.Run.Roots) < 3 {
		t.Errorf("%s: the player picks the root from %d choices, want 3 or more", sc.ID, len(view.Run.Roots))
	}
	for i, c := range gameday.FillClues(sc.Clues, full) {
		if strings.Contains(c.Page, "<") {
			t.Errorf("%s clue %d: page link keeps a missing value: %s", sc.ID, i+1, c.Page)
		}
		if c.Hop != "" && !clueShows(d, c) {
			t.Errorf("%s clue %d: step %q shows no %q as bad or warn (%s)", sc.ID, i+1, c.Hop, c.Check, c.Look)
		}
		if c.API != "" {
			clueAPI(t, h, sc, view, i, c, full)
		}
		if host, ok := strings.CutPrefix(c.Page, "/events?host="); ok {
			var ev eventsResp
			if code := getH(t, h, "/api/events?host="+host+"&since=1h", hdr, &ev); code != 200 || ev.Lines == 0 {
				t.Errorf("%s clue %d: events page for %s: %d, %d lines", sc.ID, i+1, host, code, ev.Lines)
			}
		}
	}
	var gv gameView // hints hand out the clues one by one; the last keeps its answer
	for range sc.Clues {
		post(t, h, "/api/gameday/runs/"+view.Run.ID+"/hint", map[string]string{}, &gv)
	}
	if len(gv.Hints) != len(sc.Clues) || gv.Hints[0].Page == "" || gv.Hints[len(gv.Hints)-1].Means != "" {
		t.Errorf("%s: hints %+v", sc.ID, gv.Hints)
	}
}

// clueAPI reads a clue's API in the practice view: Want must be there, and
// a root must come before the other candidates the player picks from.
func clueAPI(t *testing.T, h http.Handler, sc gameday.Scenario, view gameView, i int, c gameday.Clue, runs map[string]string) {
	t.Helper()
	path, want := c.API, c.Want // filled by FillClues
	if strings.Contains(path+want, "<") {
		t.Errorf("%s clue %d: API %s / %s keeps a missing value", sc.ID, i+1, path, want)
		return
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set(practiceHeader, view.Run.ID)
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	at := strings.Index(body, want)
	if rec.Code != 200 || at < 0 {
		t.Errorf("%s clue %d: %s: %d, no %q in the answer", sc.ID, i+1, path, rec.Code, want)
		return
	}
	if want == runs["root"] {
		for _, o := range view.Run.Roots {
			if j := strings.Index(body, o.Value); o.Value != want && j >= 0 && j < at {
				t.Errorf("%s clue %d: %s lists %s before the root %s", sc.ID, i+1, path, o.Value, want)
			}
		}
	}
}

func clueShows(d Diagnosis, c gameday.Clue) bool {
	for _, hp := range d.Hops {
		if hp.Key != c.Hop {
			continue
		}
		for _, it := range hp.Items {
			if c.Item != "" && !strings.Contains(it.Name, c.Item) {
				continue
			}
			for _, x := range it.Checks {
				if strings.Contains(x.Label, c.Check) && (x.State == "bad" || x.State == "warn") {
					return true
				}
			}
		}
	}
	return false
}

// TestGameViewHides: what a player's running game sends names no answer
// (the browser's network tab shows it): a case id, no device, no values past
// the VM and its host. The master, and everyone after the end, see it whole.
func TestGameViewHides(t *testing.T) {
	s := &Server{}
	sc, _ := gameday.Get("busy-neighbour")
	if p := publicScenario(sc); p.ID != gameday.CaseID(sc.ID) || p.ID == sc.ID || p.Title != gameday.Codename(sc.ID) {
		t.Errorf("public scenario %q %q", p.ID, p.Title)
	}
	if g, ok := gameday.Get(gameday.CaseID(sc.ID)); !ok || g.ID != sc.ID {
		t.Errorf("case id does not map back: %q", g.ID)
	}
	vars := map[string]string{"vm": "vm1", "vc": "vc1", "host": "esx1", "naa": "naa.6", "na_volume": "vol9", "array_port": "0a", "root": "volX", "root_vm": "vmX"}
	r := GameRun{ID: "g1", Scenario: sc.ID, Mode: "sim", Player: "ann", VC: "vc1", VM: "vm1", NAA: "naa.6", Fabric: "A", Vars: vars,
		Objects: []string{"VM vm1", "host esx1", "volume vol9"}, Start: time.Now(), Status: "running"}
	v := s.gameViewOf(r, "ann")
	b, _ := json.Marshal(v)
	for _, leak := range []string{sc.ID, "naa.6", "vol9", "0a\"", "volX", "vmX", sc.Title} {
		if strings.Contains(string(b), leak) {
			t.Errorf("the player's view holds %q: %s", leak, b)
		}
	}
	if v.Run.Scenario != gameday.CaseID(sc.ID) || v.Run.Vars["vm"] != "vm1" || v.Run.Vars["host"] != "esx1" || !strings.Contains(v.Story, "vm1") {
		t.Errorf("player's view: %+v", v.Run)
	}
	if r.Vars["naa"] != "naa.6" || r.Scenario != sc.ID {
		t.Error("gameViewOf changed the stored run")
	}
	r.Master = "max"
	if m := s.gameViewOf(r, "max"); m.Run.Scenario != sc.ID || m.Run.NAA != "naa.6" || m.Run.Vars["root"] != "volX" || m.Reveal == nil {
		t.Errorf("master's view: %+v", m.Run)
	}
	end := time.Now()
	r.Master, r.End, r.Status = "", &end, "solved"
	if e := s.gameViewOf(r, "ann"); e.Run.Scenario != sc.ID || e.Run.Vars["na_volume"] != "vol9" || e.Reveal == nil || e.Reveal.Title != sc.Title {
		t.Errorf("ended view: %+v", e.Run)
	}
}
