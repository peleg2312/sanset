package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/vcenter/vcevents"
)

// vCenter events land in the change history at their own time, once each,
// touching the VM and both hosts, so the VM's and the hosts' What changed
// show them; a file of a source no longer configured leaves the build.
func TestVCEventChanges(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rec := vcevents.Event{Key: 11, At: t0.Add(25 * time.Minute), Kind: vcevents.KindReconfigure, Type: "VmReconfiguredEvent", VM: "app-2272",
		User: `CORP\jdoe`, Host: "esx-r35-16", Changes: []vcevents.Change{{What: "disk scsi0:1 IOPS limit", From: "unlimited", To: "150", Disk: "scsi0:1"}}}
	mv := vcevents.Event{Key: 12, At: t0.Add(40 * time.Minute), Kind: vcevents.KindVMotion, Type: "DrsVmMigratedEvent", VM: "app-2272",
		Host: "esx-r35-16", FromHost: "esx-r35-11"}
	file := func(evs ...vcevents.Event) []*vcevents.File {
		return []*vcevents.File{{Source: "vc01-direct", VC: "vc01", ReadTo: t0.Add(time.Hour), Events: evs}}
	}
	build := func(at time.Time, fs []*vcevents.File) Stats {
		e := smallEstate()
		e.in.At, e.in.VCEvents = at, fs
		st, err := Build(ctx, path, e.ex, e.in)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// The first build keeps them too (they carry their own time).
	if st := build(t0, file(rec)); st.Changes != 0 {
		t.Fatalf("first build: %d changes (the event is after the build)", st.Changes)
	}
	if st := build(t0.Add(time.Hour), file(rec, mv)); st.Changes != 2 {
		t.Fatalf("second build: %d changes, want 2", st.Changes)
	}
	if st := build(t0.Add(2*time.Hour), file(rec, mv)); st.Changes != 0 {
		t.Fatalf("same events again: %d changes", st.Changes)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pg, err := s.Changes(ctx, ChangeQuery{Refs: []string{"vm:vc01/app-2272"}}, Page{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if pg.Total != 2 || pg.Kinds[ChangeVCEvent] != 2 {
		t.Fatalf("VM history: %+v kinds %v", pg.Rows, pg.Kinds)
	}
	r := pg.Rows[1]
	if r.At != "2026-12-01T10:25:00Z" || r.Action != "reconfigured" || r.Detail != `Reconfigure VM by CORP\jdoe: disk scsi0:1 IOPS limit unlimited → 150` {
		t.Errorf("reconfigure row %+v", r)
	}
	pg, _ = s.Changes(ctx, ChangeQuery{Refs: []string{"host:vc01/esx-r35-11"}}, Page{Limit: 10})
	if pg.Total != 1 || !strings.Contains(pg.Rows[0].Detail, "vMotion by DRS: host esx-r35-11 → esx-r35-16") {
		t.Errorf("source host history: %+v", pg.Rows)
	}
	in := Inputs{VCEvents: file(rec)}
	if got := in.Only(map[string]bool{"other": true}).VCEvents; len(got) != 0 {
		t.Errorf("a removed source's events kept: %v", got)
	}
}
