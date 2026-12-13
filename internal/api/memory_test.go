package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/memory"
	"github.com/peleg2312/sanset/internal/topology"
)

// memServer is a server with two closed director incidents on one array,
// one open, and no snapshot.
func memServer(t *testing.T) (*Server, *incidents.Engine) {
	t.Helper()
	now := time.Now()
	ie := &incidents.Engine{Store: &MemStore{}, Self: "api-0", ReadEvery: time.Nanosecond}
	dir := func(id string, start time.Time, open bool) *incidents.Incident {
		in := &incidents.Incident{ID: id, Title: "Busy FE directors on 0123", Element: "director:0123/FA-1D", Severity: "crit", Start: start,
			Shared: []string{"array:0123", "director:0123/FA-1D"},
			Members: []incidents.Signal{{Key: "rc:director:0123", Source: "rootcause", Element: "director:0123/FA-1D", Start: start,
				Subjects: []string{"director:0123/FA-1D", "array:0123"}}}}
		if !open {
			end := start.Add(45 * time.Minute)
			in.End = &end
		}
		return in
	}
	_, err := ie.Update(context.Background(), func(st *incidents.State) (bool, error) {
		st.Incidents = []*incidents.Incident{dir("INC-open", now.Add(-20*time.Minute), true), dir("INC-b", now.Add(-48*time.Hour), false), dir("INC-a", now.Add(-96*time.Hour), false)}
		st.Computed = now
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{Snaps: &Snapshots{}, Incidents: &IncidentConf{Engine: ie},
		Memory: &MemoryConf{Engine: &memory.Engine{Store: &MemStore{}, ReadEvery: time.Nanosecond}}}
	return srv, ie
}

func do(t *testing.T, srv *Server, method, path, body string, out any) int {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	srv.Handler().ServeHTTP(rec, req)
	if out != nil && rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return rec.Code
}

func TestMemoryEndpoints(t *testing.T) {
	srv, ie := memServer(t)
	ctx := context.Background()
	st, _ := ie.Get(ctx)
	srv.recordClosed(ctx, st, time.Now())
	ms, _ := srv.Memory.Engine.Get(ctx)
	if len(ms.Records) != 2 || ms.Find("INC-open") != nil {
		t.Fatalf("records after close: %d", len(ms.Records))
	}

	// Close out both closed incidents with one fix; the open one refuses.
	for _, id := range []string{"INC-a", "INC-b"} {
		var r memory.Record
		if code := do(t, srv, "POST", "/api/incidents/"+id+"/closeout", `{"Confirmed":"yes","Fix":"Rebalanced ports across directors","Links":["CHG-1"]}`, &r); code != 200 || r.ClosedBy != "anonymous" {
			t.Fatalf("closeout %s: %d %+v", id, code, r)
		}
	}
	if code := do(t, srv, "POST", "/api/incidents/INC-open/closeout", `{"Confirmed":"yes"}`, nil); code != 409 {
		t.Errorf("open closeout: %d", code)
	}
	if code := do(t, srv, "POST", "/api/incidents/INC-a/closeout", `{"Confirmed":"perhaps"}`, nil); code != 400 {
		t.Errorf("bad closeout: %d", code)
	}
	if code := do(t, srv, "POST", "/api/incidents/INC-none/closeout", `{"Confirmed":"yes"}`, nil); code != 404 {
		t.Errorf("unknown closeout: %d", code)
	}

	// Seen before on the open incident.
	var sim similarResp
	if code := do(t, srv, "GET", "/api/memory/similar?incident=INC-open", "", &sim); code != 200 || len(sim.Matches) != 2 || sim.SeenBefore == nil {
		t.Fatalf("similar: %d %+v", code, sim)
	}
	if !strings.HasPrefix(sim.SeenBefore.Text, "Seen before: 2 times on this director, fixed by Rebalanced ports across directors (") {
		t.Errorf("seen before: %q", sim.SeenBefore.Text)
	}
	// By element and cause code (no snapshot needed).
	if code := do(t, srv, "GET", "/api/memory/similar?element=director:0123/FA-1D&causes=rc:director", "", &sim); code != 200 || len(sim.Matches) != 2 {
		t.Errorf("similar by element: %d %d", code, len(sim.Matches))
	}
	if code := do(t, srv, "GET", "/api/memory/similar", "", nil); code != 400 {
		t.Errorf("similar without query: %d", code)
	}

	// Notes: add, list by object and words, refuse bad ones, delete.
	var n memory.Note
	if code := do(t, srv, "POST", "/api/memory/notes", `{"Object":"array:0123","Text":"Backups run through FA-1D at night"}`, &n); code != 200 || n.By != "anonymous" {
		t.Fatalf("add note: %d %+v", code, n)
	}
	if code := do(t, srv, "POST", "/api/memory/notes", `{"Object":"rm -rf","Text":"x"}`, nil); code != 400 {
		t.Errorf("bad note: %d", code)
	}
	var nl notesResp
	if do(t, srv, "GET", "/api/memory/notes?object=array:0123", "", &nl); nl.Total != 1 {
		t.Errorf("notes by object: %+v", nl)
	}
	if do(t, srv, "GET", "/api/memory/notes?q=backups+fa-1d", "", &nl); nl.Total != 1 {
		t.Errorf("notes by words: %+v", nl)
	}
	if do(t, srv, "GET", "/api/memory/notes?q=nothing", "", &nl); nl.Total != 0 {
		t.Errorf("notes by other words: %+v", nl)
	}
	if ctx := srv.MemoryContext(ctx, []string{"array:0123"}, &sim.Query); !strings.Contains(ctx, "Backups run through FA-1D") || !strings.Contains(ctx, "Seen before") {
		t.Errorf("context pack: %q", ctx)
	}

	// Runbook: two confirmed with one fix.
	var rbs struct{ Runbooks []runbookRow }
	if do(t, srv, "GET", "/api/memory/runbooks", "", &rbs); len(rbs.Runbooks) != 1 {
		t.Fatalf("runbooks: %+v", rbs)
	}
	var rb runbookResp
	if code := do(t, srv, "GET", "/api/memory/runbooks/"+rbs.Runbooks[0].Key+"?draft=model", "", &rb); code != 200 || rb.By != "template" || rb.Note == "" || !strings.Contains(rb.Markdown, "## Rollback") {
		t.Errorf("runbook: %d %+v", code, rb)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/memory/runbooks/"+rb.Key+"?format=md", nil))
	if !strings.Contains(rec.Header().Get("Content-Disposition"), ".md") || !strings.HasPrefix(rec.Body.String(), "---\nname: ") {
		t.Errorf("download: %v %q", rec.Header(), rec.Body.String()[:40])
	}
	if code := do(t, srv, "GET", "/api/memory/runbooks/RB-none", "", nil); code != 404 {
		t.Errorf("unknown runbook: %d", code)
	}

	// The MCP tools.
	txt, isErr, err := srv.RunTool(ctx, "similar_incidents", map[string]any{"incident": "INC-open"})
	if err != nil || isErr || !strings.Contains(txt, "Seen before") {
		t.Errorf("similar_incidents: %v %v %.200s", err, isErr, txt)
	}
	txt, isErr, _ = srv.RunTool(ctx, "object_notes", map[string]any{"element": "array:0123"})
	if isErr || !strings.Contains(txt, "FA-1D at night") {
		t.Errorf("object_notes: %v %.200s", isErr, txt)
	}

	// Delete, and the audit says who wrote what.
	if code := do(t, srv, "DELETE", "/api/memory/notes/"+n.ID, "", nil); code != 200 {
		t.Errorf("delete: %d", code)
	}
	var ov memOverviewResp
	if do(t, srv, "GET", "/api/memory", "", &ov); ov.Records != 2 || ov.Closed != 2 || ov.Notes != 0 || len(ov.Audit) != 6 || len(ov.Runbooks) != 1 {
		t.Errorf("overview: %+v", ov)
	}
}

// TestMemoryDemo: the browser demo's memory shows "Seen before" on an
// open incident and a runbook draft.
func TestMemoryDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, NoBaselines: true}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL},
		Incidents: &IncidentConf{Engine: &incidents.Engine{Store: &MemStore{}, Self: "demo", ReadEvery: time.Nanosecond}, Seed: e.IncidentHistory(time.Now())},
		Memory:    &MemoryConf{Engine: &memory.Engine{Store: &MemStore{}, ReadEvery: time.Nanosecond}, Seed: demo.MemoryHistory}}
	if err := srv.incidentCycle(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	var ov memOverviewResp
	if code := do(t, srv, "GET", "/api/memory", "", &ov); code != 200 || len(ov.Runbooks) == 0 || ov.Notes == 0 {
		t.Fatalf("overview: %d %+v", code, ov)
	}
	var list incidentsResp
	do(t, srv, "GET", "/api/incidents?state=open", "", &list)
	seen := 0
	for _, r := range list.Incidents {
		var sim similarResp
		do(t, srv, "GET", "/api/memory/similar?incident="+r.ID, "", &sim)
		if sim.SeenBefore != nil && strings.Contains(sim.SeenBefore.Text, "fixed by") {
			seen++
		}
	}
	if seen == 0 {
		t.Errorf("no open incident shows Seen before: %+v", list.Incidents)
	}
}

// A note written at 23:30 UTC on 4 Dec is 01:30 on 5 Dec in Jerusalem: the
// context pack gives the site's date, not the UTC one.
func TestMemoryContextNoteDateLocal(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Skip("no tz database")
	}
	old := time.Local
	time.Local = loc
	defer func() { time.Local = old }()
	at := time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC)
	srv := &Server{Memory: &MemoryConf{Engine: &memory.Engine{Store: &MemStore{}, ReadEvery: time.Nanosecond, Now: func() time.Time { return at }}}}
	if _, err := srv.Memory.Engine.AddNote(t.Context(), memory.NoteIn{Object: "array:0123", Text: "Backups at night"}, "me"); err != nil {
		t.Fatal(err)
	}
	if got := srv.MemoryContext(t.Context(), []string{"array:0123"}, nil); !strings.Contains(got, "2026-12-05") || strings.Contains(got, "2026-12-04") {
		t.Errorf("note date: %q", got)
	}
}
