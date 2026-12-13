package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// migDemo is a demo estate with its week of history and the demo's migration.
func migDemo(t *testing.T) (*Server, http.Handler, demo.SampleMigration) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a demo estate with history")
	}
	sc := demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400}
	db := filepath.Join(t.TempDir(), "topology.db")
	now := time.Now().Truncate(time.Minute)
	ctx := context.Background()
	for _, p := range demo.Past(now) {
		past := demo.Build(sc)
		p.Shape(past)
		past.Inputs.At = p.At
		if _, err := topology.Build(ctx, db, past.Exports, past.Inputs); err != nil {
			t.Fatal(err)
		}
	}
	e := demo.Build(sc)
	e.Inputs.At = now
	if _, err := topology.Build(ctx, db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	sm, ok := e.SampleMigration(now)
	if !ok {
		t.Fatal("the demo has no migration case")
	}
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: "http://metrics.test", Direct: &demo.Metrics{E: e}}}
	s.SetMigrations(&MigrationBook{Store: &MemStore{}, Seed: func() []Migration {
		return []Migration{{ID: "demo-web", Name: sm.Name, Old: []MigArray{{"powermax", sm.Old}}, New: []MigArray{{"powermax", sm.New}}, Created: sm.Created}}
	}})
	return s, s.Handler(), sm
}

func getJSON(t *testing.T, h http.Handler, path string, v any) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if rec.Code == 200 && v != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	return rec.Code
}

func TestArrayLifeDemo(t *testing.T) {
	s, h, sm := migDemo(t)
	ctx := context.Background()

	// N1: the half-empty old array is not empty yet, and says why.
	var d DecomResp
	if code := getJSON(t, h, "/api/arrays/"+sm.Old+"/decommission", &d); code != 200 {
		t.Fatalf("decommission: %d", code)
	}
	if d.Verdict != "not_yet" || len(d.Missing) != 0 {
		t.Fatalf("verdict %s missing %v: %s", d.Verdict, d.Missing, d.Headline)
	}
	for _, k := range []string{"vms", "hosts", "masks", "zones", "replication", "snapshots", "devices", "io_busy", "io_quiet", "io_idle"} {
		if d.Counts[k] == 0 {
			t.Errorf("count %s is 0: %v", k, d.Counts)
		}
	}
	kinds := map[string]bool{}
	var quiet []string
	for _, o := range d.Owners {
		for _, it := range o.Items {
			kinds[it.Kind] = true
			if it.Kind == "devices" && strings.HasPrefix(it.Detail, "no I/O for") {
				quiet = append(quiet, it.Object+": "+it.Detail)
			}
		}
	}
	for _, k := range []string{"vm", "hosts", "mask", "zone", "replication", "snapshots", "devices"} {
		if !kinds[k] {
			t.Errorf("no %s item in the not-yet list", k)
		}
	}
	// Wave 1 left 4 days ago, wave 2 two days ago: their devices wait.
	joined := strings.Join(quiet, "\n")
	if !strings.Contains(joined, "SG_WEB_OLD_W1: no I/O for 4 days") || !strings.Contains(joined, "SG_WEB_OLD_W2: no I/O for 2 days") {
		t.Errorf("quiet devices:\n%s", joined)
	}
	idle := 0
	for _, x := range d.Devices {
		if slices.Contains(x.Groups, "SG_WEB_OLD_SPARE") {
			if x.IO != ioIdle || x.Masked != 0 {
				t.Errorf("spare device %s: %s masked %d", x.Ref, x.IO, x.Masked)
			}
			idle++
		}
	}
	if idle == 0 {
		t.Error("no spare idle device listed")
	}
	if code := getJSON(t, h, "/api/arrays/no-such-array/decommission", nil); code != 404 {
		t.Errorf("unknown array: %d", code)
	}

	// N2: the migration in progress, one VM slower after its move.
	var st MigStatus
	if code := getJSON(t, h, "/api/migrations/demo-web?limit=5", &st); code != 200 {
		t.Fatalf("migration: %d", code)
	}
	c := st.Counts
	if c.Moved == 0 || c.Old == 0 || c.Split != 1 || c.Slower != 1 || c.Moved+c.Old+c.Split+c.Gone != c.VMs || len(st.Rows) != 5 || st.Total != c.VMs {
		t.Fatalf("counts %+v rows %d total %d", c, len(st.Rows), st.Total)
	}
	if n := len(st.Progress); n < 3 || st.Progress[0].Moved >= st.Progress[n-1].Moved {
		t.Errorf("progress does not grow: %+v", st.Progress)
	}
	var slow MigStatus
	getJSON(t, h, "/api/migrations/demo-web?show=slower", &slow)
	if len(slow.Rows) != 1 || slow.Rows[0].VC+"/"+slow.Rows[0].Name != sm.Slow {
		t.Fatalf("slower rows %+v, want %s", slow.Rows, sm.Slow)
	}
	r := slow.Rows[0]
	if r.Layer != "array" || r.PathState != migPathOK || r.Before == nil || r.After == nil || r.After.Median-r.Before.Median < 2 {
		t.Errorf("slow VM %+v before %+v after %+v", r, r.Before, r.After)
	}
	var split MigStatus
	getJSON(t, h, "/api/migrations/demo-web?show=split", &split)
	if len(split.Rows) != 1 || split.Rows[0].VC+"/"+split.Rows[0].Name != sm.Split {
		t.Errorf("split rows %+v, want %s", split.Rows, sm.Split)
	}
	var moved MigStatus
	getJSON(t, h, "/api/migrations/demo-web?show=moved&limit=500", &moved)
	for _, r := range moved.Rows {
		if r.MovedAt == nil || r.PathState == "" {
			t.Errorf("moved VM %s without move time or path check", r.Name)
			break
		}
	}

	// CSV, list, create checks, delete.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/migrations/demo-web/csv", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "\uFEFF\"kind\"") || strings.Count(rec.Body.String(), "\r\n") < c.VMs {
		t.Errorf("csv %d: %.200s", rec.Code, rec.Body.String())
	}
	var list struct{ Migrations []MigRow }
	if getJSON(t, h, "/api/migrations", &list); len(list.Migrations) != 1 || list.Migrations[0].Counts.VMs != c.VMs {
		t.Errorf("list %+v", list)
	}
	post := func(body string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/migrations", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post(`{"Name":"x","Old":[{"Platform":"powermax","Name":"nope"}],"New":[{"Platform":"powermax","Name":"` + sm.New + `"}]}`); code != 400 {
		t.Errorf("unknown old array: %d", code)
	}
	if code := post(`{"Name":"x","Old":[{"Platform":"powermax","Name":"` + sm.New + `"}],"New":[{"Platform":"powermax","Name":"` + sm.New + `"}]}`); code != 400 {
		t.Errorf("same array old and new: %d", code)
	}
	if code := post(`{"Name":"second","Old":[{"Platform":"powermax","Name":"` + sm.Old + `"}],"New":[{"Platform":"powermax","Name":"` + sm.New + `"}]}`); code != 200 {
		t.Errorf("second migration: %d", code)
	}

	// MCP tools.
	txt, isErr, err := s.RunTool(ctx, "array_decommission", map[string]any{"array": sm.Old})
	if err != nil || isErr || !strings.Contains(txt, "not_yet") {
		t.Errorf("array_decommission: %v %v %.300s", err, isErr, txt)
	}
	txt, isErr, err = s.RunTool(ctx, "migration_status", map[string]any{"migration": "demo-web", "show": "slower"})
	if err != nil || isErr || !strings.Contains(txt, strings.SplitN(sm.Slow, "/", 2)[1]) {
		t.Errorf("migration_status: %v %v %.300s", err, isErr, txt)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("DELETE", "/api/migrations/demo-web", nil))
	if rec.Code != 200 || getJSON(t, h, "/api/migrations/demo-web", nil) != 404 {
		t.Errorf("delete: %d", rec.Code)
	}
}
