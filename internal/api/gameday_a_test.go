package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/topology"
)

// A detective game keeps the values of text checks (multipathing) and the
// object a number belongs to, and drops SANset's explanation.
func TestBlindKeepsValues(t *testing.T) {
	d := &Diagnosis{Hops: []DiagHop{{Key: "host-mp", Status: "cause", Why: "MRU", Items: []DiagItem{{Name: "esx1", Checks: []Check{
		{Label: "Path policy", Unit: "text", Note: "MRU: one path carries all I/O"},
		{Label: "Paths", Unit: "text", Note: "4 active"},
		{Label: "Queue depth", Unit: "text", Note: "64"},
		{Label: "FC target port queue full", Unit: "per s", Note: "port 0e: more commands outstanding than it takes, so hosts are told to wait"},
		{Label: "FC target port utilisation", Unit: "%", Note: "busiest port 0f"},
		{Label: "CRC", Unit: "count", Note: "bad optic or cable: frames are resent"},
		{Label: "Top VM", Unit: "iops", Note: "app-1485: 35k IOPS of 40k on the port"},
	}}}}}}
	b := blinded(d)
	want := []string{"MRU", "4 active", "64", "port 0e", "port 0f", "", ""}
	for i, c := range b.Hops[0].Items[0].Checks {
		if c.Note != want[i] {
			t.Errorf("%s: note %q, want %q", c.Label, c.Note, want[i])
		}
	}
	if d.Hops[0].Items[0].Checks[0].Note != "MRU: one path carries all I/O" {
		t.Error("blinded changed the diagnosis it was given")
	}
}

func hdrReq(method, path string, body any, hdr map[string]string) *http.Request {
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return r
}

// Two browser tabs (client ids) play two simulated games at once; a third
// start in the same tab is refused with the blocking game; My games lists
// the tab's own runs; another tab's practice view answers 403; the plan
// without master=1 names nothing past the VM.
func TestGameDayClientsAndPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e, h, _ := gameDemo(t)
	sc, _ := gameday.Get("narrow-pipe")
	vmArg := ""
	for _, v := range e.VMs {
		var p gamePlan
		if v.Hot == 0 && get(t, h, "/api/gameday/plan?mode=sim&scenario="+sc.ID+"&vm="+v.VC+"/"+v.Name, &p) == 200 && p.Fits {
			vmArg = v.VC + "/" + v.Name
			if len(p.Vars) > 0 {
				t.Errorf("sim plan holds vars %v", p.Vars)
			}
			break
		}
	}
	if vmArg == "" {
		t.Fatal("no VM fits")
	}
	var lab, master gamePlan
	get(t, h, "/api/gameday/plan?mode=lab&scenario=quiet-throttle&vm="+vmArg, &lab)
	if len(lab.Vars) > 0 || lab.Lab != nil && (len(lab.Lab.Do) > 0 || len(lab.Lab.Undo) > 0 || len(lab.Lab.Before) > 0) {
		t.Errorf("a plan without master=1 names the answer: vars %v lab %+v", lab.Vars, lab.Lab)
	}
	get(t, h, "/api/gameday/plan?mode=lab&master=1&scenario=quiet-throttle&vm="+vmArg, &master)
	start := func(client string) (*httptest.ResponseRecorder, gameView) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, hdrReq("POST", "/api/gameday/runs", startReq{Scenario: sc.ID, Mode: "sim", VM: vmArg}, map[string]string{clientHeader: client}))
		var v gameView
		_ = json.Unmarshal(rec.Body.Bytes(), &v)
		return rec, v
	}
	ra, a := start("tabaaaaaaaaa")
	rb, b := start("tabbbbbbbbbb")
	if ra.Code != 200 || rb.Code != 200 || a.Run.ID == b.Run.ID {
		t.Fatalf("two tabs: %d %d", ra.Code, rb.Code)
	}
	if a.Run.Client != "tabaaaaaaaaa" || !strings.Contains(a.Run.Player, "#") {
		t.Errorf("run client %q player %q", a.Run.Client, a.Run.Player)
	}
	r3, _ := start("tabaaaaaaaaa")
	var busy map[string]any
	_ = json.Unmarshal(r3.Body.Bytes(), &busy)
	if r3.Code != http.StatusConflict || busy["run"] != a.Run.ID || busy["start"] == nil || busy["player"] == "" {
		t.Errorf("second game in one tab: %d %v", r3.Code, busy)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, hdrReq("GET", "/api/gameday", nil, map[string]string{clientHeader: "tabbbbbbbbbb"}))
	var home struct {
		Runs   []gameView
		Causes []causeOut
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &home)
	if len(home.Runs) != 1 || home.Runs[0].Run.ID != b.Run.ID {
		t.Errorf("tab b's games: %+v", home.Runs)
	}
	layered := 0
	for _, c := range home.Causes {
		if c.Layer != "" {
			layered++
		}
	}
	if layered < len(home.Causes)/2 {
		t.Errorf("causes without a layer: %+v", home.Causes)
	}
	// tab b asks with tab a's game: refused, not the normal numbers
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, hdrReq("GET", "/api/vms/"+vmArg+"/diagnosis", nil, map[string]string{clientHeader: "tabbbbbbbbbb", practiceHeader: a.Run.ID}))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "belongs to") {
		t.Errorf("another tab's game: %d %s", rec.Code, rec.Body.String())
	}
	// its own: the practice view
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, hdrReq("GET", "/api/vms/"+vmArg+"/diagnosis", nil, map[string]string{clientHeader: "tabaaaaaaaaa", practiceHeader: a.Run.ID}))
	if rec.Code != 200 || rec.Header().Get(practiceHeader) != "on" {
		t.Errorf("own game: %d %q", rec.Code, rec.Header().Get(practiceHeader))
	}
	// a running sim of the scenario: no lab plan, even with master=1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, hdrReq("GET", "/api/gameday/plan?mode=lab&master=1&scenario="+sc.ID+"&vm="+vmArg, nil, map[string]string{clientHeader: "tabaaaaaaaaa"}))
	var p gamePlan
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	if len(p.Vars) > 0 {
		t.Errorf("lab plan while playing it: %v", p.Vars)
	}
	// memory reads answer in the practice view (they answered 503)
	for _, id := range []string{a.Run.ID, b.Run.ID} {
		cl := map[string]string{a.Run.ID: "tabaaaaaaaaa", b.Run.ID: "tabbbbbbbbbb"}[id]
		h.ServeHTTP(httptest.NewRecorder(), hdrReq("POST", "/api/gameday/runs/"+id+"/stop", map[string]string{"status": "stopped"}, map[string]string{clientHeader: cl}))
	}
}

// The inventory overlay: a zone member removed, a path policy, a queue
// depth, dead paths and a change row show in the game's view of the
// snapshot only.
func TestGameDayInventoryOverlay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e, h, srv := gameDemo(t)
	var vars map[string]string
	for _, v := range e.VMs {
		var p gamePlan
		if get(t, h, "/api/gameday/plan?mode=lab&master=1&scenario=narrow-pipe&vm="+v.VC+"/"+v.Name, &p) != 200 || !p.Fits {
			continue
		}
		vars = map[string]string{}
		for _, x := range p.Vars {
			vars[x.Key] = x.Value
		}
		if vars["zone"] != "" && vars["hba_wwpn"] != "" {
			break
		}
	}
	if vars["zone"] == "" {
		t.Fatal("no VM with a zone")
	}
	sc := gameday.Scenario{ID: "inv-test",
		Inv: []gameday.InvRule{
			{Kind: gameday.InvZoneMemberRemoved, Args: map[string]string{"zone": "{{zone}}", "wwpn": "{{hba_wwpn}}"}},
			{Kind: gameday.InvPSP, Args: map[string]string{"host": "{{host}}", "naa": "{{naa}}", "value": "VMW_PSP_MRU"}},
			{Kind: gameday.InvDQLEN, Args: map[string]string{"host": "{{host}}", "naa": "{{naa}}", "value": "16"}},
			{Kind: gameday.InvPathDead, Args: map[string]string{"host": "{{host}}", "wwpn": "{{hba_wwpn}}"}},
		},
		Changes: []gameday.ChangeRow{{At: 5 * time.Minute, Kind: "zone", Action: "changed", Object: "zone {{zone}}", Detail: "member {{hba_wwpn}} removed", Refs: []string{"host:{{vc}}/{{host}}"}}},
	}
	g := GameRun{ID: "invtest", Mode: "sim", Vars: vars, Start: time.Now()}
	snaps, err := srv.gameSnaps(g, sc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { c := snaps.cur.Load(); c.snap.Close() }()
	ctx := context.Background()
	ov, base := snaps.cur.Load().snap, srv.Snaps.cur.Load().snap
	count := func(s *topology.Snapshot, q string, args ...any) int64 {
		rows, err := s.Rows(ctx, q, args...)
		if err != nil || len(rows) == 0 {
			t.Fatalf("%s: %v", q, err)
		}
		return rowInt(rows[0], "n")
	}
	zq := `SELECT count(*) AS n FROM zone_members m JOIN zones z ON z.id = m.zone_id WHERE z.name = ? AND lower(m.wwpn) = ?`
	if b, o := count(base, zq, vars["zone"], vars["hba_wwpn"]), count(ov, zq, vars["zone"], vars["hba_wwpn"]); b == 0 || o != 0 {
		t.Errorf("zone member: base %d, game %d", b, o)
	}
	mq := `SELECT p.psp, p.qdepth, p.dead, p.active, p.paths, (SELECT count(*) FROM esx_its e WHERE e.host_id = h.id) AS its FROM host_luns hl JOIN hosts h ON h.id = hl.host_id JOIN luns l ON l.id = hl.lun_id
 JOIN mp_profiles p ON p.id = hl.mp WHERE h.name = ? AND l.naa = ?`
	brow, err1 := base.Rows(ctx, mq, vars["host"], vars["naa"])
	orow, err2 := ov.Rows(ctx, mq, vars["host"], vars["naa"])
	if err1 != nil || err2 != nil || len(brow) == 0 || len(orow) == 0 {
		t.Fatalf("multipathing: %v %v %d %d", err1, err2, len(brow), len(orow))
	}
	if rowStr(orow[0], "psp") != "VMW_PSP_MRU" || rowInt(orow[0], "qdepth") != 16 || rowInt(orow[0], "dead") <= rowInt(brow[0], "dead") {
		t.Errorf("multipathing: base %v, game %v", brow[0], orow[0])
	}
	if rowStr(brow[0], "psp") == "VMW_PSP_MRU" {
		t.Error("the base snapshot changed")
	}
	cp, err := ov.Changes(ctx, topology.ChangeQuery{Refs: []string{"host:" + vars["vc"] + "/" + vars["host"]}}, topology.Page{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range cp.Rows {
		found = found || strings.Contains(c.Detail, "removed") && c.Kind == "zone"
	}
	if !found {
		t.Errorf("no game change row: %+v", cp.Rows)
	}
	// the practice view reads it
	g.Vars = vars
	ent := srv.practice.entry(srv, g, sc)
	if ent.inv == nil || ent.srv.Snaps == srv.Snaps {
		t.Fatal("practice view without the overlay")
	}
	srv.practice.drop(g.ID)
}
