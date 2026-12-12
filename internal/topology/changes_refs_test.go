package topology

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

// A page's changes carry their first maxChangeRefs refs in order, also when
// a change touches thousands of objects and the page holds more changes
// than one refs query reads (refChunk).
func TestChangeRefsPerPage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "topology.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);" + changesSchema); err != nil {
		t.Fatal(err)
	}
	tx, _ := db.Begin()
	tx.Exec("INSERT INTO meta VALUES('schema_version', ?)", fmt.Sprint(SchemaVersion))
	const nChanges = 250
	want := map[int64][]string{}
	for id := int64(1); id <= nChanges; id++ {
		tx.Exec("INSERT INTO changes VALUES(?, ?, '', 'k', 'a', 'o', 'd')", id, fmt.Sprintf("2026-12-08T10:%02d:%02dZ", id/60, id%60))
		n := int(id % 7) // 0..6 refs; every 50th change touches 3,000
		if id%50 == 0 {
			n = 3000
		}
		var refs []string
		for r := 0; r < n; r++ {
			ref := fmt.Sprintf("host:vc/esx%05d", (r*7919)%10007) // inserted out of order
			tx.Exec("INSERT INTO change_refs VALUES(?, ?)", ref, id)
			refs = append(refs, ref)
		}
		slices.Sort(refs)
		want[id] = refs[:min(len(refs), maxChangeRefs)]
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pg, err := s.Changes(context.Background(), ChangeQuery{}, Page{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Rows) != nChanges || pg.Total != nChanges {
		t.Fatalf("rows %d total %d", len(pg.Rows), pg.Total)
	}
	for _, c := range pg.Rows {
		if !slices.Equal(c.Refs, want[c.ID]) {
			t.Errorf("change %d: %d refs %v, want %d", c.ID, len(c.Refs), c.Refs[:min(3, len(c.Refs))], len(want[c.ID]))
		}
	}
}

// TestChangesPathOnly: "what changed on its path" leaves out SANset's own
// knowledge (the estate-wide hba_login_unknown cleared once the switches are
// read at startup, as old history recorded it: with every host as a ref),
// and keeps real problems and changes on the same host.
func TestChangesPathOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "topology.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);" + changesSchema); err != nil {
		t.Fatal(err)
	}
	tx, _ := db.Begin()
	tx.Exec("INSERT INTO meta VALUES('schema_version', ?)", fmt.Sprint(SchemaVersion))
	rows := []struct{ kind, action, object, detail string }{
		{ChangeProblem, "cleared", "hba_login_unknown", "hba_login_unknown: 4,651 HBAs on 2,330 hosts cleared: esx01, esx02"},
		{ChangeProblem, "cleared", "esx01", "HBA login not known (switch unread) (esx01 in vc): logged in nowhere read"},
		{ChangeProblem, "appeared", "esx01", "HBA not logged in (esx01 in vc): 10:00:00:00:c9:00:00:01"},
		{"zone", "added", "z1", "zone z1 added"},
	}
	for i, r := range rows {
		tx.Exec("INSERT INTO changes VALUES(?, ?, '', ?, ?, ?, ?)", i+1, fmt.Sprintf("2026-12-08T10:0%dZ", i), r.kind, r.action, r.object, r.detail)
		tx.Exec("INSERT INTO change_refs VALUES('host:vc/esx01', ?)", i+1)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	q := ChangeQuery{Refs: []string{"host:vc/esx01"}}
	all, err := s.Changes(context.Background(), q, Page{})
	if err != nil || all.Total != 4 {
		t.Fatalf("all: %v %v", all, err)
	}
	q.PathOnly = true
	pg, err := s.Changes(context.Background(), q, Page{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range pg.Rows {
		got = append(got, c.Object+"/"+c.Action)
	}
	if pg.Total != 2 || len(got) != 2 || got[0] != "z1/added" || got[1] != "esx01/appeared" {
		t.Errorf("path changes %v (total %d), want the zone and the real problem", got, pg.Total)
	}
	if pg.Kinds[ChangeProblem] != 1 {
		t.Errorf("kind counts %v", pg.Kinds)
	}
}
