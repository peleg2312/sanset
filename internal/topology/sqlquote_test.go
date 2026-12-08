package topology

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

// A quoted value reads back as itself, also with quotes and a NUL (SQLite
// ends statement text at a NUL: a raw one made "unrecognized token").
func TestSQLQuote(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, v := range []string{"", "SG_DB01", "o'brien", "a\x00b", "\x00", "שלום'\x00--"} {
		var got string
		if err := db.QueryRow("SELECT " + sqlQuote(v)).Scan(&got); err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if got != v {
			t.Errorf("%q read back as %q", v, got)
		}
	}
}
