package demo

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The times a demo topology.db carries, as RFC 3339 UTC text: built_at and
// changes_from in meta, and these columns. TestRebase fails when a new column
// holds times and is not listed here.
var rebaseCols = []struct{ Table, Col string }{
	{"switches", "collected"},
	{"pflex_pools", "read_at"},
	{"pflex_mdm", "read_at"}, // MDM cluster state (topology/dell_extras.go)
	{"ocp_clusters", "collected"},
	{"changes", "at"},
	{"changes", "since"},
	{"check_findings", "first_seen"},
	{"switch_config_copies", "at"},
	{"switch_config_diffs", "at"},
	{"switch_config_diffs", "since"},
	{"switch_config_latest", "at"},
	{"obj_history", "since"},      // time machine (topology/timemachine.go)
	{"obj_history_gaps", "until"}, // time machine
	{"obj_history_gaps", "since"}, // time machine
}

// rebaseDays are the calendar-day columns (the UTC day of a time column).
var rebaseDays = []struct{ Table, Col, From string }{
	{"switch_config_copies", "day", "at"},
	{"switch_config_diffs", "day", "at"},
	{"switch_config_diffs", "prev_day", "since"},
	{"switch_config_latest", "day", "at"},
}

const isTime = " GLOB '[12][0-9][0-9][0-9]-[01][0-9]-[0-3][0-9]T*'"

// Rebase moves every time in a prebuilt demo topology.db by now minus its
// built_at, so a snapshot built days ago reads as built now. The browser demo
// (cmd/sanset-wasm) ships a topology.db made at build time while its metrics,
// incidents and events are made relative to the viewer's clock: without this,
// a demo published on Monday says "Data 57 h old" on Wednesday and its zoning
// and masking changes fall out of "the last 24 h". Returns the shift.
func Rebase(ctx context.Context, db *sql.DB, now time.Time) (time.Duration, error) {
	var at string
	if err := db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key='built_at'").Scan(&at); err != nil {
		return 0, fmt.Errorf("rebase: built_at: %w", err)
	}
	built, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return 0, fmt.Errorf("rebase: built_at %q: %w", at, err)
	}
	d := now.Truncate(time.Second).Sub(built)
	if d > -time.Minute && d < time.Minute {
		return 0, nil
	}
	shift := func(col string) string {
		return fmt.Sprintf("strftime('%%Y-%%m-%%dT%%H:%%M:%%SZ', %s, '%+d seconds')", col, int64(d/time.Second))
	}
	q := []string{"UPDATE meta SET value = " + shift("value") + " WHERE key IN ('built_at','changes_from','obj_history_from') AND value" + isTime}
	// The diff text names both days ("--- mds-a-01 2026-12-01"): rename them before the days move.
	q = append(q, "UPDATE switch_config_diffs SET diff = replace(replace(diff, '--- '||switch||' '||prev_day, '--- '||switch||' '||substr("+shift("since")+
		",1,10)), '+++ '||switch||' '||day, '+++ '||switch||' '||substr("+shift("at")+",1,10)) WHERE at"+isTime+" AND since"+isTime)
	for _, c := range rebaseCols {
		q = append(q, fmt.Sprintf("UPDATE %s SET %s = %s WHERE %s%s", c.Table, c.Col, shift(c.Col), c.Col, isTime))
	}
	// Days are keys (switch, day): a moved day may equal another row's old one, so park them first.
	for _, c := range rebaseDays {
		q = append(q, fmt.Sprintf("UPDATE %s SET %s = '~'||%s WHERE %s%s", c.Table, c.Col, c.Col, c.From, isTime),
			fmt.Sprintf("UPDATE %s SET %s = substr(%s,1,10) WHERE %s%s", c.Table, c.Col, c.From, c.From, isTime))
	}
	// obj_history.until is part of its key: parked as rebaseDays are.
	q = append(q, "UPDATE obj_history SET until = '~'||until WHERE until"+isTime,
		"UPDATE obj_history SET until = "+shift("substr(until,2)")+" WHERE until GLOB '~*'")
	for _, s := range q {
		if _, err := db.ExecContext(ctx, s); err != nil {
			return 0, fmt.Errorf("rebase: %s: %w", s, err)
		}
	}
	return d, nil
}
