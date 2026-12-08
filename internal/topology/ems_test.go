package topology

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// EMS events land in the change history at their own time, once each; a
// bookend clear read later adds only the clear row.
func TestEMSChanges(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	naa := "naa.600a098038304b733030313530303030"
	ev := ontap.Event{Name: "LUN.offline", Category: "lun", Severity: "error", Cluster: "ntap-11", Volume: "v1", LUN: "/vol/v1/l1",
		At: t0.Add(30 * time.Minute), NAAs: []string{naa}, Active: true}
	before := ontap.Event{Name: "wafl.vol.full", Category: "space", Cluster: "ntap-11", Volume: "v2", At: t0.Add(-time.Hour), Before: true}

	build := func(at time.Time, es ...ontap.Event) Stats {
		e := smallEstate()
		e.in.At, e.in.EMS = at, es
		st, err := Build(ctx, path, e.ex, e.in)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	build(t0)
	if st := build(t0.Add(time.Hour), ev, before); st.Changes != 1 {
		t.Fatalf("second build: %d changes, want the raise only", st.Changes)
	}
	if st := build(t0.Add(2*time.Hour), ev, before); st.Changes != 0 {
		t.Fatalf("same events again: %d changes", st.Changes)
	}
	ev.Active, ev.Cleared = false, t0.Add(100*time.Minute)
	before.Cleared = t0.Add(110 * time.Minute)
	if st := build(t0.Add(3*time.Hour), ev, before); st.Changes != 2 {
		t.Fatalf("clears: %d changes, want 2", st.Changes)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pg, err := s.Changes(ctx, ChangeQuery{Kinds: []string{ChangeEMS}, Refs: []string{"lun:" + naa}}, Page{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if pg.Total != 2 || pg.Rows[0].Action != "cleared" || pg.Rows[0].At != "2026-12-01T11:40:00Z" || pg.Rows[1].At != "2026-12-01T10:30:00Z" {
		t.Fatalf("history: %+v", pg.Rows)
	}
}

// When the previous snapshot cannot be compared (corrupt), the build starts
// the history again but keeps this build's EMS events.
func TestEMSKeptWhenHistoryRestarts(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	naa := "naa.600a098038304b733030313530303030"
	ev := ontap.Event{Name: "LUN.offline", Category: "lun", Severity: "error", Cluster: "ntap-11", Volume: "v1", LUN: "/vol/v1/l1",
		At: t0.Add(30 * time.Minute), NAAs: []string{naa}, Active: true}
	e := smallEstate()
	e.in.At = t0
	if _, err := Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not a database"), 0o644); err != nil { // previous snapshot unreadable
		t.Fatal(err)
	}
	e = smallEstate()
	e.in.At, e.in.EMS = t0.Add(time.Hour), []ontap.Event{ev}
	st, err := Build(ctx, path, e.ex, e.in)
	if err != nil {
		t.Fatal(err)
	}
	if st.Changes != 1 {
		t.Fatalf("changes %d, want the EMS event", st.Changes)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pg, err := s.Changes(ctx, ChangeQuery{Kinds: []string{ChangeEMS}, Refs: []string{"lun:" + naa}}, Page{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if pg.Total != 1 {
		t.Fatalf("EMS history: %+v", pg.Rows)
	}
}
