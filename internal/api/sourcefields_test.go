package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestFieldsLine(t *testing.T) {
	checks := []FieldCheck{
		{Field: "a", Status: "found"},
		{Field: "b", Status: "found", Alt: true},
		{Field: "x", Status: "missing", Pages: []string{"VM page", "Latency diagnosis"}},
		{Field: "y", Status: "missing", Pages: []string{"VM page"}},
		{Field: "z", Status: "not checked"},
	}
	sf := summarize("unisphere", "u1", checks)
	want := "fields: 2 found, 2 missing (x, y): pages affected: VM page, Latency diagnosis; 1 read under another spelling"
	if sf.Line != want || sf.Not != 1 {
		t.Errorf("line %q (not %d)", sf.Line, sf.Not)
	}
	if got := summarize("aria", "a", []FieldCheck{{Field: "a", Status: "not checked"}}).Line; got != "fields: not checked yet" {
		t.Errorf("unchecked: %q", got)
	}
}

// The demo's planted fields show on /api/sources/fields; a missing field a
// main page needs (sansim drop-field) becomes a Problem.
func TestDemoSourceFields(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 80, VMs: 800})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, Sources: []demo.Source{{Type: "unisphere", Name: "unis03"}, {Type: "mds", Name: "mds-a1"}, {Type: "aria", Name: "aria"}}}
	vm := httptest.NewServer(dm)
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL},
		Sources: []config.Source{{Type: "unisphere", Name: "unis03"}, {Type: "mds", Name: "mds-a1"}, {Type: "aria", Name: "aria"}}}
	h := s.Handler()
	var got fieldsSet
	get(t, h, "/api/sources/fields?all=1", &got)
	by := map[string]SourceFields{}
	for _, sf := range got.Sources {
		by[sf.Source+"/"+sf.Instance] = sf
	}
	u := by["unisphere/unis03"]
	if u.Missing != 3 || !strings.Contains(u.Line, "FEPort PercentBusy") || !strings.Contains(u.Line, "Ransomware signals") {
		t.Errorf("unis03: %+v", u.Line)
	}
	if m := by["mds/mds-a1"]; m.Missing != 0 || m.Alternatives != 1 {
		t.Errorf("mds: %s", m.Line)
	}
	for k, sf := range by {
		for _, c := range sf.MissingFields {
			if len(c.Main) > 0 { // the demo's Harvest misses a few minor metrics, none a main page needs
				t.Errorf("demo %s: %s misses %s", k, sf.Line, c.Field)
			}
		}
	}
	// None of the planted ones is on a main page: no Problem.
	if ps := s.fieldProblems(context.Background()); len(ps) != 0 {
		t.Errorf("problems %+v", ps)
	}
	// A dropped StorageGroup WriteResponseTime (the drop-field fault) is one.
	demo.FieldCheckDemo["unis03"]["StorageGroup WriteResponseTime"] = "missing"
	defer delete(demo.FieldCheckDemo["unis03"], "StorageGroup WriteResponseTime")
	s.fieldsCache.reset()
	var pr problemsResp
	get(t, h, "/api/problems", &pr)
	found := false
	for _, p := range pr.Problems {
		if p.Rule == "source_field" {
			found = strings.Contains(p.Title, "WriteResponseTime") && strings.Contains(p.Title, "VM page") && p.Objects[0] == "unis03"
			t.Log(p.Title)
		}
	}
	if !found {
		t.Errorf("no source_field problem: %+v", pr.Problems)
	}
	// One source's every field.
	var one fieldsSet
	get(t, h, "/api/sources/fields?source=unisphere&instance=unis03", &one)
	if len(one.Sources) != 1 || len(one.Sources[0].Fields) < 40 {
		t.Errorf("one source: %d", len(one.Sources))
	}
}
