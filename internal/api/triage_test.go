package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestApplyTriage(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	key := "check:host_single_hba|vc1/esx1"
	cases := []struct {
		name    string
		in      triageReq
		bad     bool
		marks   int
		windows int
		check   func(*testing.T, config.Triage)
	}{
		{"ack with note", triageReq{Action: "ack", Key: key, Note: "HBA ordered"}, false, 1, 0, func(t *testing.T, tr config.Triage) {
			m := tr.Marks[0]
			if !m.Ack || m.AckBy != "ana" || m.Note != "HBA ordered" || m.AckAt != "2026-12-08T10:00:00Z" {
				t.Errorf("mark %+v", m)
			}
		}},
		{"assign", triageReq{Action: "assign", Key: key, Assignee: " compute team "}, false, 1, 0, func(t *testing.T, tr config.Triage) {
			if tr.Marks[0].Assignee != "compute team" || !tr.Marks[0].Ack {
				t.Errorf("mark %+v", tr.Marks[0])
			}
		}},
		{"snooze to a date", triageReq{Action: "snooze", Key: key, Until: "2026-12-20"}, false, 1, 0, func(t *testing.T, tr config.Triage) {
			if want := time.Date(2026, 12, 20, 23, 59, 59, 0, time.Local).UTC().Format(time.RFC3339); tr.Marks[0].SnoozeUntil != want {
				t.Errorf("until %q", tr.Marks[0].SnoozeUntil)
			}
		}},
		{"snooze in the past", triageReq{Action: "snooze", Key: key, Until: "2026-12-01"}, true, 1, 0, nil},
		{"unknown action", triageReq{Action: "delete", Key: key}, true, 1, 0, nil},
		{"no key", triageReq{Action: "ack"}, true, 1, 0, nil},
		{"window", triageReq{Action: "window", ID: "w1", Object: "mds-b1", From: "2026-12-08T09:00", To: "2026-12-08T13:00", Reason: "NX-OS"}, false, 1, 1, nil},
		{"window ends first", triageReq{Action: "window", Object: "mds-b1", From: "2026-12-09", To: "2026-12-08"}, true, 1, 1, nil},
		{"window without object", triageReq{Action: "window", From: "2026-12-08", To: "2026-12-09"}, true, 1, 1, nil},
		{"take everything back: the mark goes", triageReq{Action: "unack", Key: key}, false, 1, 1, nil},
		{"unassign", triageReq{Action: "assign", Key: key}, false, 1, 1, nil},
		{"unsnooze", triageReq{Action: "unsnooze", Key: key}, false, 1, 1, nil},
		{"note cleared", triageReq{Action: "note", Key: key}, false, 0, 1, nil},
		{"unwindow", triageReq{Action: "unwindow", ID: "w1"}, false, 0, 0, nil},
		{"unwindow unknown", triageReq{Action: "unwindow", ID: "w9"}, true, 0, 0, nil},
	}
	var tr config.Triage
	audits := 0
	for _, c := range cases {
		cp := tr
		cp.Marks = append([]config.TriageMark(nil), tr.Marks...)
		cp.Windows = append([]config.MaintWindow(nil), tr.Windows...)
		_, err := applyTriage(&cp, c.in, "ana", now)
		if (err != nil) != c.bad {
			t.Fatalf("%s: err %v", c.name, err)
		}
		if err == nil {
			tr = cp
			audits++
			if len(tr.Audit) != audits {
				t.Fatalf("%s: audit has %d lines, want %d", c.name, len(tr.Audit), audits)
			}
		}
		if len(tr.Marks) != c.marks || len(tr.Windows) != c.windows {
			t.Fatalf("%s: %d marks %d windows, want %d %d (%+v)", c.name, len(tr.Marks), len(tr.Windows), c.marks, c.windows, tr.Marks)
		}
		if c.check != nil {
			c.check(t, tr)
		}
	}
}

func TestTriageState(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	x := newTriageIdx(config.Triage{
		Marks: []config.TriageMark{
			{Key: "check:a|vc1/esx1", Ack: true, AckBy: "ana"},
			{Key: "check:a|vc1/esx2", SnoozeUntil: "2026-12-09T00:00:00Z"},
			{Key: "check:a|vc1/esx3", SnoozeUntil: "2026-12-01T00:00:00Z"},
			{Key: "cause:pool:pf1/p1", Assignee: "storage"},
		},
		Windows: []config.MaintWindow{
			{ID: "1", Object: "MDS-B*", From: "2026-12-08T09:00:00Z", To: "2026-12-08T11:00:00Z"},
			{ID: "2", Object: "000197900412", From: "2026-12-09T09:00:00Z", To: "2026-12-09T11:00:00Z"},
		},
	})
	f := func(obj string, refs ...string) *TriageState {
		fd := topology.Finding{Check: "a", Object: obj, Refs: refs}
		return x.state(findingKey(fd.Check, fd.Object), findingObjects(fd), now)
	}
	for _, c := range []struct {
		name         string
		st           *TriageState
		acked, muted bool
	}{
		{"acked counts", f("vc1/esx1"), true, false},
		{"snoozed", f("vc1/esx2"), false, true},
		{"snooze over", f("vc1/esx3"), false, false},
		{"nothing said", f("vc1/esx4"), false, false},
		{"switch in a window by ref", f("zone_x", "switch:mds-b1"), false, true},
		{"switch in a window by object part", f("mds-b2/fc1/4"), false, true},
		{"planned window does not count yet", f("000197900412/SG_A"), false, false},
	} {
		if c.st.Acked() != c.acked || c.st.Muted() != c.muted {
			t.Errorf("%s: %+v", c.name, c.st)
		}
	}
	c := &Cause{Key: "pool:pf1/p1", Kind: "pool", Array: "pf1", Group: "p1"}
	if st := x.state(causeTriageKey(c.Key), causeObjects(c), now); st == nil || st.Assignee != "storage" || st.Muted() {
		t.Errorf("cause %+v", st)
	}
	c2 := &Cause{Key: "fabric:slow-drain", Kind: "fabric", Members: []string{"mds-b1/fc1/7"}}
	if st := x.state(causeTriageKey(c2.Key), causeObjects(c2), now); !st.Muted() {
		t.Errorf("fabric cause on a switch in maintenance not muted: %+v", st)
	}
}

// Over HTTP: an acknowledged finding shows who; a snoozed one leaves the
// open count and shows under ?muted=1; GET /api/triage has the audit.
func TestTriageEndToEnd(t *testing.T) {
	s, _ := settingsServer(t, config.EditorsEveryone)
	s.Snaps = &Snapshots{}
	if err := s.Snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Snaps.Close)
	h := s.Handler()
	var a checksResp
	if code := get(t, h, "/api/checks", &a); code != 200 {
		t.Fatalf("checks %d", code)
	}
	var id string
	for _, c := range a.Checks {
		if c.Open >= 2 {
			id = c.ID
			break
		}
	}
	if id == "" {
		t.Skip("fixture has no check with two findings")
	}
	var fs struct{ Rows []findingRow }
	get(t, h, "/api/checks/"+id, &fs)
	f0, f1 := fs.Rows[0], fs.Rows[1]
	var tr triageResp
	if code := post(t, h, "/api/triage", triageReq{Action: "ack", Key: f0.Key, Note: "on it"}, &tr); code != 200 {
		t.Fatalf("ack: %d", code)
	}
	until := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	if code := post(t, h, "/api/triage", triageReq{Action: "snooze", Key: f1.Key, Until: until}, &tr); code != 200 {
		t.Fatalf("snooze: %d", code)
	}
	if len(tr.Audit) != 2 || len(tr.Marks) != 2 {
		t.Fatalf("triage %+v", tr)
	}
	var b checksResp
	get(t, h, "/api/checks", &b)
	if b.Open != a.Open-1 || b.Muted != a.Muted+1 || b.Acked != a.Acked+1 {
		t.Fatalf("after: open %d muted %d acked %d, was %d %d %d", b.Open, b.Muted, b.Acked, a.Open, a.Muted, a.Acked)
	}
	get(t, h, "/api/checks/"+id+"?unacked=1", &fs)
	for _, r := range fs.Rows {
		if r.Key == f0.Key || r.Key == f1.Key {
			t.Errorf("unacked=1 lists %s", r.Key)
		}
	}
	get(t, h, "/api/checks/"+id+"?muted=1", &fs)
	if len(fs.Rows) != 1 || fs.Rows[0].Key != f1.Key || !fs.Rows[0].Triage.Snoozed {
		t.Fatalf("muted rows %+v", fs.Rows)
	}
	get(t, h, fmt.Sprintf("/api/checks/%s?q=%s", id, "on%20it"), &fs)
	if len(fs.Rows) != 1 || fs.Rows[0].Triage == nil || fs.Rows[0].Triage.AckBy == "" {
		t.Fatalf("search by note: %+v", fs.Rows)
	}
	// Another replica reading the same overlay sees the same state.
	_, t2 := s.triageNow()
	if len(t2.Marks) != 2 {
		t.Fatalf("server state %+v", t2)
	}
}

// TestNormTimeSiteDay: a date or a datetime-local is site time (Israel),
// not UTC, also on the DST change days.
func TestNormTimeSiteDay(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Skip("no zone data")
	}
	cases := []struct {
		in   string
		end  bool
		want string
	}{
		{"2026-12-20", true, "2026-12-20T21:59:59Z"},
		{"2026-12-20", false, "2026-12-19T22:00:00Z"},
		{"2026-12-08T09:00", false, "2026-12-08T07:00:00Z"},
		{"2027-03-26", true, "2027-03-26T20:59:59Z"},  // summer time from 02:00
		{"2027-10-31", true, "2027-10-31T21:59:59Z"},  // winter time from 02:00
		{"2027-10-31", false, "2027-10-30T21:00:00Z"}, // still summer time at midnight
		{"2026-12-20T10:00:00Z", true, "2026-12-20T10:00:00Z"},
	}
	for _, c := range cases {
		if got := normTimeIn(c.in, c.end, loc); got != c.want {
			t.Errorf("normTime(%q, %v) = %s, want %s", c.in, c.end, got, c.want)
		}
	}
}
