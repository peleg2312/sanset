package mds

import (
	"strings"
	"testing"
)

// parseQuery finds the analytics JSON however the switch wraps it: a warning
// with a brace before it, text after it, an empty object first.
func TestParseQueryWrapped(t *testing.T) {
	const js = `{ "values": { "1": { "port": "fc1/1", "read_io_rate": "10" }, "2": { "port": "fc1/2", "read_io_rate": "20" } } }`
	tests := []struct {
		name, text string
		rows       int
		err        string
	}{
		{"plain", js, 2, ""},
		{"warning with a brace before", "Warning: query {fc-scsi.scsi_initiator_itl_flow} truncated\n" + js, 2, ""},
		{"brace mid-line in a warning, JSON indented", "Note: field {x} ignored\n   " + js + "\n", 2, ""},
		{"trailing text with a brace", js + "\nTotal {2} rows\n", 2, ""},
		{"empty object before", "{}\n" + js, 2, ""},
		{"table is empty", "Table is empty", 0, ""},
		{"text only", "Invalid query", 0, "text, not JSON"},
		{"broken JSON", `{ "values": { "1": `, 0, "analytics answer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := parseQuery(tc.text)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || len(rows) != tc.rows {
				t.Fatalf("%d rows, err %v", len(rows), err)
			}
			if tc.rows > 0 && rows[0]["port"] != "fc1/1" {
				t.Fatalf("row order %v", rows)
			}
		})
	}
}
