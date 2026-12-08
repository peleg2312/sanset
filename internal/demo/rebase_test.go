package demo_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// A prebuilt demo snapshot opened days later reads as built now: every time
// moves by the same amount, and the config days follow their times.
func TestRebase(t *testing.T) {
	ctx := context.Background()
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 64, VMs: 300})
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(ctx, path, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	// Every text column holding times must be one Rebase moves.
	times := timeCols(t, db)
	moved := map[string]bool{"meta.value": true, "switch_config_copies.day": true, "switch_config_diffs.day": true,
		"switch_config_diffs.prev_day": true, "switch_config_latest.day": true}
	for _, c := range demo.RebaseCols() {
		moved[c] = true
	}
	for c := range times {
		if !moved[c] {
			t.Errorf("%s holds times that Rebase does not move: add it to rebaseCols", c)
		}
	}
	if len(times) < 10 {
		t.Fatalf("too few time columns found: %v", times)
	}

	var builtS, latestDay, latestAt, diff, diffDay, prevDay string
	_ = db.QueryRow("SELECT value FROM meta WHERE key='built_at'").Scan(&builtS)
	built, err := time.Parse(time.RFC3339, builtS)
	if err != nil {
		t.Fatal(err)
	}
	maxBefore := maxTime(t, db, times)
	now := built.Add(57*time.Hour + 13*time.Minute) // shown two and a half days after the build, late at night
	d, err := demo.Rebase(ctx, db, now)
	if err != nil {
		t.Fatal(err)
	}
	if d != 57*time.Hour+13*time.Minute {
		t.Fatalf("shift %v", d)
	}
	_ = db.QueryRow("SELECT value FROM meta WHERE key='built_at'").Scan(&builtS)
	if builtS != now.UTC().Format(time.RFC3339) {
		t.Errorf("built_at %s, want %s", builtS, now.UTC().Format(time.RFC3339))
	}
	if got := maxTime(t, db, times); got != maxBefore.Add(d) {
		t.Errorf("newest time %v, want %v", got, maxBefore.Add(d))
	}
	_ = db.QueryRow("SELECT day, at FROM switch_config_latest LIMIT 1").Scan(&latestDay, &latestAt)
	if latestDay != latestAt[:10] {
		t.Errorf("latest config day %s for %s", latestDay, latestAt)
	}
	if err := db.QueryRow("SELECT day, prev_day, diff FROM switch_config_diffs LIMIT 1").Scan(&diffDay, &prevDay, &diff); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, " "+prevDay+"\n") || !strings.Contains(diff, " "+diffDay+"\n") {
		t.Errorf("diff header does not name %s and %s:\n%.120s", prevDay, diffDay, diff)
	}
	// The snapshot still opens and says it was built now.
	db.Close()
	snap, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	sum, err := snap.Summary(ctx)
	if err != nil || sum.BuiltAt != builtS {
		t.Errorf("summary built %q, %v", sum.BuiltAt, err)
	}
	// Opened again within a minute: nothing to move.
	db2, _ := sql.Open("sqlite", "file:"+path)
	defer db2.Close()
	if d, err := demo.Rebase(ctx, db2, now.Add(20*time.Second)); err != nil || d != 0 {
		t.Errorf("second rebase: %v %v", d, err)
	}
}

// timeCols lists table.column of every text column holding an RFC 3339 time.
func timeCols(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	var tables []string
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type='table' AND sql NOT LIKE '%VIRTUAL%' AND name NOT LIKE '%fts%'")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	out := map[string]bool{}
	for _, tb := range tables {
		var cols []string
		cr, err := db.Query(fmt.Sprintf("SELECT name FROM pragma_table_info('%s')", tb))
		if err != nil {
			continue
		}
		for cr.Next() {
			var c string
			_ = cr.Scan(&c)
			cols = append(cols, c)
		}
		cr.Close()
		for _, c := range cols {
			var n int
			if db.QueryRow(fmt.Sprintf(`SELECT count(*) FROM "%s" WHERE typeof("%s")='text' AND "%s" GLOB '[12][0-9][0-9][0-9]-[01][0-9]-[0-3][0-9]*'`, tb, c, c)).Scan(&n) == nil && n > 0 {
				out[tb+"."+c] = true
			}
		}
	}
	return out
}

func maxTime(t *testing.T, db *sql.DB, cols map[string]bool) time.Time {
	t.Helper()
	var best time.Time
	for c := range cols {
		tb, col, _ := strings.Cut(c, ".")
		var s sql.NullString
		_ = db.QueryRow(fmt.Sprintf(`SELECT max("%s") FROM "%s" WHERE "%s" GLOB '*T*Z'`, col, tb, col)).Scan(&s)
		if v, err := time.Parse(time.RFC3339, s.String); err == nil && v.After(best) {
			best = v
		}
	}
	return best
}
