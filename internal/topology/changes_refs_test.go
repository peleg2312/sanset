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
