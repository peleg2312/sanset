package api

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseAt(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	tests := []struct {
		in   string
		ok   bool
		want time.Time
	}{
		{"2026-12-08T03:12:00+02:00", true, time.Date(2026, 12, 8, 1, 12, 0, 0, time.UTC)},
		{"1765000000", true, time.Unix(1765000000, 0)},
		{"", false, time.Time{}},
		{"yesterday", false, time.Time{}},
		{"2026-12-11T00:00:00Z", false, time.Time{}}, // future
	}
	for _, tc := range tests {
		got, err := parseAt(tc.in, now)
		if (err == nil) != tc.ok || (tc.ok && !got.Equal(tc.want)) {
			t.Errorf("%q: %v %v", tc.in, got, err)
		}
	}
	for _, c := range [][3]string{{"vm", "vc/x", ""}, {"vm", "x", "e"}, {"lun", "", "e"}, {"switch", "a", "e"}, {"host", "vc/", "e"}} {
		if err := tmKindOK(c[0], c[1]); (err != nil) != (c[2] == "e") {
			t.Errorf("%v: %v", c, err)
		}
	}
}

// The demo's sql-prd-03 lost its host's fabric A login 30 h ago (back 28 h
// ago) and one of its devices moved storage group 10 h ago: the time machine
// shows both, then vs now, and nothing changed in between.
func TestTimeMachineDemo(t *testing.T) {
	s, h := followDemo(t)
	vc, name, err := s.resolve(context.Background(), "vm", "", "sql-prd-03")
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/timemachine/vm/" + url.PathEscape(vc) + "/" + url.PathEscape(name)
	now := time.Now()
	read := func(ago time.Duration) timeMachineResp {
		var out timeMachineResp
		at := now.Add(-ago).Format(time.RFC3339)
		t0 := time.Now()
		if code := get(t, h, path+"?at="+url.QueryEscape(at), &out); code != 200 {
			t.Fatalf("%s at %s: %d", path, at, code)
		}
		t.Logf("at -%v: %v", ago, time.Since(t0).Round(time.Millisecond))
		return out
	}
	changed := func(r timeMachineResp, kind, prefix string) []string {
		var out []string
		for _, sec := range r.Sections {
			for _, f := range sec.Fields {
				if sec.Kind == kind && strings.HasPrefix(f.Field, prefix) && f.Changed {
					out = append(out, f.Field+": "+f.Then+" -> "+f.Now)
				}
			}
		}
		return out
	}

	lost := read(29 * time.Hour)
	if lost.BeforeHistory || !lost.Kept {
		t.Errorf("history from %s, before %v", lost.HistoryFrom, lost.BeforeHistory)
	}
	if len(lost.Sections) < 3 || lost.Sections[1].Kind != "host" {
		t.Fatalf("sections: %+v", lost.Sections)
	}
	logins := changed(lost, "host", "login ")
	if len(logins) != 1 || !strings.Contains(logins[0], "not logged in ->") {
		t.Errorf("29 h ago: want one HBA not logged in then, got %v", logins)
	}
	if sgs := changed(lost, "lun", "storage groups"); len(sgs) != 1 || !strings.Contains(sgs[0], "SG_SQL_STAGE -> SG_SQL_PRD") {
		t.Errorf("29 h ago: storage group move %v", sgs)
	}
	var sawLogout bool
	for _, c := range lost.ChangesBefore {
		sawLogout = sawLogout || c.Kind == "login"
	}
	if !sawLogout {
		t.Errorf("29 h ago: the logout is not among the changes before: %+v", lost.ChangesBefore)
	}
	if lost.Latency == nil || len(lost.Latency.Series["write"]) == 0 {
		t.Errorf("29 h ago: no latency around T: %+v", lost.Latency)
	}

	// After the login came back, before the group move: only the move differs.
	mid := read(20 * time.Hour)
	if l := changed(mid, "host", "login "); len(l) != 0 {
		t.Errorf("20 h ago: logins differ %v", l)
	}
	if sgs := changed(mid, "lun", "storage groups"); len(sgs) != 1 {
		t.Errorf("20 h ago: storage group move %v", sgs)
	}
	// Now-ish: nothing differs.
	recent := read(time.Hour)
	for _, sec := range recent.Sections {
		for _, f := range sec.Fields {
			if f.Changed {
				t.Errorf("1 h ago: %s %s changed %q -> %q", sec.Title, f.Field, f.Then, f.Now)
			}
		}
	}
	// Before the history: said so.
	if old := read(29 * 24 * time.Hour); !old.BeforeHistory {
		t.Errorf("29 days ago: before history not flagged (from %s)", old.HistoryFrom)
	}
	// Bad asks.
	for _, p := range []string{path, path + "?at=soon", "/api/timemachine/switch/x?at=" + url.QueryEscape(now.Format(time.RFC3339))} {
		if code := get(t, h, p, nil); code != 400 {
			t.Errorf("%s: %d, want 400", p, code)
		}
	}
	// The host and the device pages answer too.
	if code := get(t, h, "/api/timemachine/host/"+url.PathEscape(vc)+"/"+url.PathEscape(lost.Sections[1].Key[len(vc)+1:])+"?at="+url.QueryEscape(now.Add(-29*time.Hour).Format(time.RFC3339)), nil); code != 200 {
		t.Errorf("host: %d", code)
	}
	if code := get(t, h, "/api/timemachine/lun/"+lost.Sections[2].Key+"?at="+url.QueryEscape(now.Add(-29*time.Hour).Format(time.RFC3339)), nil); code != 200 {
		t.Errorf("lun: %d", code)
	}
	// The MCP tool.
	txt, isErr, err := s.RunTool(context.Background(), "as_of", map[string]any{"vm": "sql-prd-03", "at": now.Add(-29 * time.Hour).Format(time.RFC3339)})
	if err != nil || isErr || !strings.Contains(txt, "SG_SQL_STAGE") {
		t.Errorf("as_of tool: %v %v %.300s", err, isErr, txt)
	}
}
