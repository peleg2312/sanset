package topology

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// A switch that stopped answering keeps its logins on purpose; an impact
// answer must then say which switch is old, ask to check first, and never
// present an empty list as "no VM affected". A host-only window reads no
// logins and says nothing.
func TestImpactStaleSwitch(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	zone := mds.Zone{VSAN: 10, Name: "z1", Members: []string{hba1, target}}
	build := func(a1 time.Time) *Snapshot {
		return buildPartial(t, Inputs{At: at, Fabric: []*mds.Inventory{
			{Switch: "mds-a1", Fabric: "A", Collected: a1, ZonesRead: true, Zones: []mds.Zone{zone},
				Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}}},
			{Switch: "mds-a2", Fabric: "A", Collected: at, ZonesRead: true, Zones: []mds.Zone{zone},
				Logins: []mds.Login{{Port: "fc1/2", VSAN: 10, WWPN: target}}},
			{Switch: "mds-a3", Fabric: "A", Collected: at, ZonesRead: true, Zones: []mds.Zone{zone}},
			{Switch: "mds-b1", Fabric: "B", Collected: at, Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hba2}}},
		}})
	}
	for _, tc := range []struct {
		name      string
		a1        time.Time
		kind, val string
		want      bool
		empty     bool
	}{
		{"fresh switches", at.Add(-10 * time.Minute), "switch", "mds-a2", false, false},
		{"stale neighbour, switch window", at.Add(-5 * time.Hour), "switch", "mds-a2", true, false},
		{"stale switch itself", at.Add(-5 * time.Hour), "switch", "mds-a1", true, false},
		{"stale, nothing found on the window", at.Add(-5 * time.Hour), "switch", "mds-a3", true, true},
		{"stale, fabric window", at.Add(-5 * time.Hour), "fabric", "B", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			im, err := build(tc.a1).Impact(context.Background(), tc.kind, tc.val)
			if err != nil {
				t.Fatal(err)
			}
			if im.CheckFirst != tc.want {
				t.Fatalf("CheckFirst %v, want %v (note %q)", im.CheckFirst, tc.want, im.StaleNote)
			}
			if !tc.want {
				if im.StaleNote != "" || len(im.StaleSwitches) != 0 {
					t.Errorf("fresh answer carries a note: %q %v", im.StaleNote, im.StaleSwitches)
				}
				return
			}
			if len(im.StaleSwitches) != 1 || im.StaleSwitches[0] != "mds-a1" || !strings.Contains(im.StaleNote, "mds-a1") {
				t.Errorf("stale switches %v, note %q", im.StaleSwitches, im.StaleNote)
			}
			if empty := len(im.LoseAccess)+len(im.LoseRedundancy) == 0; empty != tc.empty {
				t.Logf("lists empty %v (want %v): %+v", empty, tc.empty, im)
			}
			if len(im.LoseAccess)+len(im.LoseRedundancy) == 0 && !strings.Contains(im.StaleNote, "not a safe answer") {
				t.Errorf("empty list on old data not called unsafe: %q", im.StaleNote)
			}
		})
	}
	// Host window: no login is read.
	s := build(at.Add(-5 * time.Hour))
	if im, err := s.Impact(context.Background(), "host", "vc-a/esx-a1"); err != nil || im.CheckFirst {
		t.Errorf("host window: %+v %v", im, err)
	}
}

// An FI of a UCS domain Central cannot see: the answer says so.
func TestImpactStaleUCSDomain(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	since := time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC)
	for _, stale := range []bool{false, true} {
		dom := &ucs.Inventory{Domain: "ucs1", Stale: stale, StaleReason: "domain not connected to UCS Central", StaleSince: since,
			VHBAs: []ucs.VHBA{{WWPN: hba1, FI: "A"}, {WWPN: hba2, FI: "B"}}}
		s := buildPartial(t, Inputs{At: at, UCS: []*ucs.Inventory{dom}, Fabric: []*mds.Inventory{
			{Switch: "mds-a1", Fabric: "A", Collected: at, ZonesRead: true, Zones: []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{hba1, target}}},
				Logins: []mds.Login{{Port: "fc1/5", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 10, WWPN: target}}},
			{Switch: "mds-b1", Fabric: "B", Collected: at, Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hba2}}},
		}})
		im, err := s.Impact(context.Background(), "fi", "ucs1/A")
		if err != nil {
			t.Fatal(err)
		}
		if im.CheckFirst != stale {
			t.Fatalf("stale=%v: CheckFirst %v note %q", stale, im.CheckFirst, im.StaleNote)
		}
		if stale && (len(im.StaleDomains) != 1 || !strings.Contains(im.StaleNote, "ucs1") || !strings.Contains(im.StaleNote, "not connected")) {
			t.Errorf("domains %v note %q", im.StaleDomains, im.StaleNote)
		}
	}
}

// 12 switches down at once: the note names three and counts the rest (it named all 12 with times).
func TestImpactStaleNoteFoldsManySwitches(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var fab []*mds.Inventory
	for i := 1; i <= 12; i++ {
		fab = append(fab, &mds.Inventory{Switch: "mds-a" + strconv.Itoa(i), Fabric: "A", Collected: at.Add(-5 * time.Hour)})
	}
	im, err := buildPartial(t, Inputs{At: at, Fabric: fab}).Impact(context.Background(), "switch", "mds-a1")
	if err != nil {
		t.Fatal(err)
	}
	if len(im.StaleSwitches) != 12 || !strings.Contains(im.StaleNote, "12 switches (") || !strings.Contains(im.StaleNote, "and 9 more") {
		t.Errorf("stale switches %d, note %q", len(im.StaleSwitches), im.StaleNote)
	}
	if strings.Count(im.StaleNote, "last read") != 0 || len(im.StaleNote) > 400 {
		t.Errorf("note not folded (%d chars): %q", len(im.StaleNote), im.StaleNote)
	}
}

// A switch port that is down already carries nothing, so an empty list for it
// is not "safe": the answer says the port is down and asks to check first.
func TestImpactPortAlreadyDown(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		state string
		want  bool
	}{{"up", false}, {"trunking", false}, {"down", true}} {
		s := buildPartial(t, Inputs{At: at, Fabric: []*mds.Inventory{
			{Switch: "mds-a1", Fabric: "A", Collected: at, ZonesRead: true, Logins: []mds.Login{{Port: "fc1/2", VSAN: 10, WWPN: hba1}},
				Ports: []mds.Port{{Name: "fc1/1", VSAN: 10, State: tc.state, Mode: "F"}}},
			{Switch: "mds-b1", Fabric: "B", Collected: at, ZonesRead: true, Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hba2}}},
		}})
		im, err := s.Impact(context.Background(), "port", "mds-a1/fc1/1")
		if err != nil {
			t.Fatal(tc.state, err)
		}
		if im.CheckFirst != tc.want || tc.want && !strings.Contains(im.StaleNote, "fc1/1 is down now") {
			t.Errorf("port %s: CheckFirst %v, note %q", tc.state, im.CheckFirst, im.StaleNote)
		}
	}
}
