package topology

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// Site shapes where part of the fabric data is old, missing or read from
// another switch: the path, the zoning and the issues must stay right.
// esx-a1 (vc-a, VM app01) has hba1 and hba2, esx-a2 has hba3, esx-b1 (vc-b) hbaB.
const (
	hba3    = "20:00:00:25:b5:aa:00:03"
	hbaB    = "20:00:00:25:b5:bb:00:01"
	target2 = "50:00:09:73:00:00:00:02"
	fiUp    = "20:01:00:de:fb:00:00:01" // FI-A NP uplink port pWWN
)

func buildPartial(t *testing.T, in Inputs) *Snapshot {
	t.Helper()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, in); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func pathOf(t *testing.T, s *Snapshot, wwpn string) PathRow {
	t.Helper()
	rows, err := s.VMPath(context.Background(), "vc-a", "app01")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.WWPN == wwpn {
			return r
		}
	}
	t.Fatalf("no path row for %s in %+v", wwpn, rows)
	return PathRow{}
}

func targetWWPNs(r PathRow) []string {
	var out []string
	for _, t := range r.Targets {
		out = append(out, t.WWPN)
	}
	slices.Sort(out)
	return out
}

// An HBA that moved to another switch while its old switch is unreachable:
// the old switch's saved FLOGI list still has it. The path, the hop and the
// switch impact follow the fresh switch, not the first by name.
func TestMovedHBAFollowsFreshSwitch(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	zone := mds.Zone{VSAN: 10, Name: "z1", Members: []string{hba1, target}}
	for _, tc := range []struct {
		name     string
		a1, a2   time.Time // Collected of mds-a1 (lists hba1 on fc1/1) and mds-a2 (on fc1/9)
		wantSw   string
		wantPort string
	}{
		{"old switch down for hours", at.Add(-5 * time.Hour), at.Add(-10 * time.Minute), "mds-a2", "fc1/9"},
		{"both fresh: first by name", at.Add(-20 * time.Minute), at.Add(-10 * time.Minute), "mds-a1", "fc1/1"},
		{"both stale: first by name", at.Add(-9 * time.Hour), at.Add(-5 * time.Hour), "mds-a1", "fc1/1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := buildPartial(t, Inputs{At: at, Fabric: []*mds.Inventory{
				{Switch: "mds-a1", Fabric: "A", Collected: tc.a1, ZonesRead: true, Zones: []mds.Zone{zone},
					Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}}},
				{Switch: "mds-a2", Fabric: "A", Collected: tc.a2, ZonesRead: true, Zones: []mds.Zone{zone},
					Logins: []mds.Login{{Port: "fc1/9", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 10, WWPN: target}}},
				{Switch: "mds-b1", Fabric: "B", Collected: at, Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hba2}}},
			}})
			r := pathOf(t, s, hba1)
			if r.Switch != tc.wantSw || r.SwitchPort != tc.wantPort {
				t.Errorf("path hop %s %s, want %s %s", r.Switch, r.SwitchPort, tc.wantSw, tc.wantPort)
			}
			sw, _ := s.Switches(context.Background())
			for _, x := range sw {
				if want := x.Name == "mds-a1" && at.Sub(tc.a1) > MDSMaxAge || x.Name == "mds-a2" && at.Sub(tc.a2) > MDSMaxAge; x.Stale != want {
					t.Errorf("%s stale %v, want %v", x.Name, x.Stale, want)
				}
			}
			im, err := s.Impact(context.Background(), "switch", tc.wantSw)
			if err != nil {
				t.Fatal(err)
			}
			if len(im.LoseRedundancy)+len(im.LoseAccess) == 0 {
				t.Errorf("rebooting %s (where hba1 is) touches no VM", tc.wantSw)
			}
		})
	}
}

// The active zoneset is fabric-wide: each switch's copy is the same, but a
// switch whose zone read keeps failing (or that is down) keeps an old copy.
// The freshest copy decides a zone's members, and a zone that only an old
// copy lists was deleted. A switch that read no zones does not make the
// fabric's HBAs "not zoned".
func TestZonesetFromFreshestSwitch(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	old := []mds.Zone{
		{VSAN: 10, Name: "z1", Members: []string{hba1, target2}},     // since re-zoned to target
		{VSAN: 10, Name: "z_gone", Members: []string{hba3, target2}}, // deleted since
	}
	fresh := []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{hba1, target}}}
	logins := []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 10, WWPN: target},
		{Port: "fc1/3", VSAN: 10, WWPN: target2}, {Port: "fc1/4", VSAN: 10, WWPN: hba3}}
	for _, tc := range []struct {
		name        string
		a1, a2      *mds.Inventory // mds-a1 sorts first and used to win
		wantTargets []string
		wantGone    bool // z_gone still stored
		notZoned    int
	}{
		{"stale copy on the first switch", &mds.Inventory{ZonesRead: true, Zones: old, ZonesAt: at.Add(-30 * time.Hour)},
			&mds.Inventory{ZonesRead: true, Zones: fresh, ZonesAt: at.Add(-5 * time.Minute)}, []string{target}, false, 1},
		{"old file without zones_at: collected stands in", &mds.Inventory{ZonesRead: true, Zones: old, Collected: at.Add(-30 * time.Hour)},
			&mds.Inventory{ZonesRead: true, Zones: fresh, Collected: at.Add(-5 * time.Minute)}, []string{target}, false, 1},
		{"two fresh copies differ (segmented fabric): merged", &mds.Inventory{ZonesRead: true, Zones: old, ZonesAt: at.Add(-40 * time.Minute)},
			&mds.Inventory{ZonesRead: true, Zones: fresh, ZonesAt: at.Add(-5 * time.Minute)}, []string{target}, true, 0},
		{"zone read failed on the switch the HBA is on", &mds.Inventory{ZonesRead: false},
			&mds.Inventory{ZonesRead: true, Zones: fresh, ZonesAt: at.Add(-5 * time.Minute)}, []string{target}, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a1, a2 := *tc.a1, *tc.a2
			a1.Switch, a1.Fabric, a1.Logins = "mds-a1", "A", logins
			if a1.Collected.IsZero() {
				a1.Collected = at.Add(-10 * time.Minute)
			}
			a2.Switch, a2.Fabric = "mds-a2", "A"
			if a2.Collected.IsZero() {
				a2.Collected = at.Add(-5 * time.Minute)
			}
			s := buildPartial(t, Inputs{At: at, Fabric: []*mds.Inventory{&a1, &a2,
				{Switch: "mds-b1", Fabric: "B", Collected: at, Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hba2}}}}})
			if got := targetWWPNs(pathOf(t, s, hba1)); !slices.Equal(got, tc.wantTargets) {
				t.Errorf("hba1 targets %v, want %v", got, tc.wantTargets)
			}
			var n int
			if err := s.db.QueryRowContext(context.Background(), "SELECT count(*) FROM zones WHERE name = 'z_gone'").Scan(&n); err != nil {
				t.Fatal(err)
			}
			if (n == 1) != tc.wantGone {
				t.Errorf("z_gone stored %v, want %v", n == 1, tc.wantGone)
			}
			issues, _ := s.IssueCounts(context.Background())
			if issues["hba_not_zoned"] != tc.notZoned { // hba3 (esx-a2) when z_gone is gone
				t.Errorf("hba_not_zoned %d, want %d", issues["hba_not_zoned"], tc.notZoned)
			}
		})
	}
}

// A configured switch with no inventory yet (never answered, or its file
// was lost), or only one fabric polled: an HBA logged in nowhere SANset read
// may be logged in there. Not a critical "not logged in", not a host on one
// fabric, and switch impact says those lanes are not judged.
func TestLoginUnknownWhileSwitchUnread(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	zA := mds.Zone{VSAN: 10, Name: "zA", Members: []string{hba1, target}}
	a1 := &mds.Inventory{Switch: "mds-a1", Fabric: "A", Collected: at, ZonesRead: true, Zones: []mds.Zone{zA},
		Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 10, WWPN: target}, {Port: "fc1/3", VSAN: 10, WWPN: hba3}}}
	b1 := &mds.Inventory{Switch: "mds-b1", Fabric: "B", Collected: at, ZonesRead: true, Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hbaB}}}
	for _, tc := range []struct {
		name               string
		fabric             []*mds.Inventory
		expected           []string
		notLogged, unknown int
		oneFabric          int // host_one_fabric findings (esx-a2 and esx-b1 have one HBA each)
	}{
		// hba2 (esx-a1, fabric B) logs in to mds-b2, which is unread.
		{"switch unread", []*mds.Inventory{a1, b1}, []string{"mds-a1", "mds-b1", "mds-b2"}, 0, 1, 2},
		{"all read: really logged out", []*mds.Inventory{a1, b1}, []string{"mds-a1", "mds-b1"}, 1, 0, 3},
		{"no expected list (older callers)", []*mds.Inventory{a1, b1}, nil, 1, 0, 3},
		{"only fabric A polled", []*mds.Inventory{a1}, []string{"mds-a1"}, 0, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := buildPartial(t, Inputs{At: at, Fabric: tc.fabric, MDSExpected: tc.expected})
			ctx := context.Background()
			issues, _ := s.IssueCounts(ctx)
			if issues["hba_not_logged_in"] != tc.notLogged || issues["hba_login_unknown"] != tc.unknown {
				t.Errorf("not logged in %d unknown %d, want %d %d", issues["hba_not_logged_in"], issues["hba_login_unknown"], tc.notLogged, tc.unknown)
			}
			// The path row says the same: an HBA whose login is unknown is no "not logged in" (FabricPolled false).
			rows, err := s.VMPath(ctx, "vc-a", "app01")
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.WWPN == hba2 && r.Switch == "" && r.FabricPolled != (tc.notLogged > 0) {
					t.Errorf("hba2 path FabricPolled %v, want %v (unknown %d, not logged in %d)", r.FabricPolled, tc.notLogged > 0, tc.unknown, tc.notLogged)
				}
			}
			sym, err := s.Symmetry(ctx)
			if err != nil || sym.HBAsNotLoggedIn != tc.notLogged {
				t.Errorf("symmetry HBAs not logged in %d (%v), want %d", sym.HBAsNotLoggedIn, err, tc.notLogged)
			}
			res, _ := s.CheckResults(ctx)
			for _, r := range res {
				if r.ID == "host_one_fabric" && r.Findings != tc.oneFabric {
					t.Errorf("host_one_fabric %d, want %d", r.Findings, tc.oneFabric)
				}
			}
			if fs, _ := s.Findings(ctx, "vm_one_fabric"); tc.unknown > 0 {
				for _, f := range fs {
					if f.Object == "vc-a/app01" {
						t.Errorf("app01 called one-fabric while hba2's login is unknown")
					}
				}
			}
			if len(tc.fabric) == 2 {
				im, err := s.Impact(ctx, "switch", "mds-a1")
				if err != nil {
					t.Fatal(err)
				}
				if (im.Unknown > 0) != (tc.unknown > 0) {
					t.Errorf("switch impact unknown %d (%s), want >0: %v", im.Unknown, im.UnknownWhy, tc.unknown > 0)
				}
			}
		})
	}
}

// UCS blades behind an FI in NPV mode: the vHBA's FDISC comes in on the
// FI's NP uplink port, next to the FI uplink's own FLOGI. The path's MDS
// port is that uplink port, and the FI uplink is found from the logins.
func TestNPVvHBABehindFIUplink(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	inv := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", Collected: at, ZonesRead: true,
			Zones: []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{hba1, target}}},
			Ports: []mds.Port{{Name: "fc1/5", VSAN: 10, State: "up", Mode: "F"}},
			Logins: []mds.Login{{Port: "fc1/5", VSAN: 10, WWPN: fiUp}, {Port: "fc1/5", VSAN: 10, WWPN: hba1},
				{Port: "fc1/5", VSAN: 10, WWPN: hba3}, {Port: "fc1/2", VSAN: 10, WWPN: target}}},
		{Switch: "mds-b1", Fabric: "B", Collected: at, Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hba2}}},
	}
	dom := &ucs.Inventory{Domain: "ucs1", VHBAs: []ucs.VHBA{{WWPN: hba1, FI: "A"}, {WWPN: hba3, FI: "A"}, {WWPN: hba2, FI: "B"}},
		Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: fiUp}, {FI: "A", Port: "1/2", State: "up", WWPN: "20:01:00:de:fb:00:00:02"}}}
	s := buildPartial(t, Inputs{At: at, Fabric: inv, UCS: []*ucs.Inventory{dom}})
	r := pathOf(t, s, hba1)
	if r.Switch != "mds-a1" || r.SwitchPort != "fc1/5" || r.UCSDomain != "ucs1" || r.FISide != "A" {
		t.Fatalf("NPV hop %+v", r)
	}
	if !slices.Equal(r.FIUplinks, []string{"1/1"}) || r.FIPinnedBy != "logins" {
		t.Errorf("FI uplinks %v by %q, want [1/1] by logins", r.FIUplinks, r.FIPinnedBy)
	}
	if got := targetWWPNs(r); !slices.Equal(got, []string{target}) {
		t.Errorf("targets %v", got)
	}
	// Rebooting the MDS port the FI uplink lands on cuts every vHBA behind it.
	im, err := s.Impact(context.Background(), "port", "mds-a1/fc1/5")
	if err != nil {
		t.Fatal(err)
	}
	if len(im.LoseRedundancy) == 0 {
		t.Errorf("FI uplink port impact empty: %+v", im)
	}
}

// An HBA logged in on no switch SANset read, while a switch is unread or has
// not answered for hours (its saved FLOGI list is old): its path row, host
// page hop and host list say "not known" with the reason, never "none" or
// "one fabric"; with every switch fresh and read it is really logged out.
func TestLoginUnknownReachesPathsAndHostList(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	zA := mds.Zone{VSAN: 10, Name: "zA", Members: []string{hba1, target}}
	mk := func(bAt time.Time) []*mds.Inventory {
		a1 := &mds.Inventory{Switch: "mds-a1", Fabric: "A", Collected: at, ZonesRead: true, Zones: []mds.Zone{zA},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 10, WWPN: target}, {Port: "fc1/3", VSAN: 10, WWPN: hba3}}}
		b1 := &mds.Inventory{Switch: "mds-b1", Fabric: "B", Collected: bAt, ZonesRead: true, Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hbaB}}}
		return []*mds.Inventory{a1, b1}
	}
	for _, tc := range []struct {
		name     string
		bAt      time.Time
		expected []string
		unknown  bool
	}{
		{"switch unread", at, []string{"mds-a1", "mds-b1", "mds-b2"}, true},
		{"switch not answering for 5 h", at.Add(-5 * time.Hour), nil, true},
		{"all fresh, really logged out", at, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := buildPartial(t, Inputs{At: at, Fabric: mk(tc.bAt), MDSExpected: tc.expected})
			ctx := context.Background()
			r := pathOf(t, s, hba2) // esx-a1's fabric B HBA: logged in nowhere
			if r.Switch != "" {
				t.Fatalf("hba2 has a login: %+v", r)
			}
			if tc.unknown != (r.LoginUnknown != "") || tc.unknown == r.FabricPolled {
				t.Errorf("path row: LoginUnknown %q FabricPolled %v, want unknown=%v", r.LoginUnknown, r.FabricPolled, tc.unknown)
			}
			h, err := s.Host(ctx, "vc-a", "esx-a1")
			if err != nil {
				t.Fatal(err)
			}
			for _, hop := range h.Fabric {
				if hop.WWPN == hba2 && tc.unknown != (hop.LoginUnknown != "") {
					t.Errorf("host hop: LoginUnknown %q, want unknown=%v", hop.LoginUnknown, tc.unknown)
				}
				if hop.WWPN == hba1 && hop.LoginUnknown != "" {
					t.Errorf("hba1 is logged in but LoginUnknown %q", hop.LoginUnknown)
				}
			}
			// esx-a1: HBA 1 works on fabric A, HBA 2 is logged in nowhere. One
			// fabric is real only when every switch was read.
			rows, _, err := s.ListHostsFilter(ctx, HostFilter{Q: "esx-a1"}, Page{})
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			want := PathsOne
			if tc.unknown {
				want = PathsUnknown
			}
			if got := rows[0].Paths.State; got != want {
				t.Errorf("esx-a1 path state %s, want %s", got, want)
			}
		})
	}
}
