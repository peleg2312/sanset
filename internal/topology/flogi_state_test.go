package topology

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// The collector says how FLOGI went per switch (mds.Inventory.FlogiState):
// HBAs logged in nowhere are "login not known" with that switch's reason when
// a switch did not read them, "not logged in" when every switch did, and the
// old guess (no logins, F ports up) applies only to inventories without it.
func TestLoginUnknownFromFlogiState(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	a1 := &mds.Inventory{Switch: "mds-a1", Fabric: "A", Collected: at, ZonesRead: true, FlogiState: mds.FlogiRead,
		Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}, {Port: "fc1/3", VSAN: 10, WWPN: hba3}}}
	b := func(state, why string) *mds.Inventory {
		return &mds.Inventory{Switch: "mds-b1", Fabric: "B", Collected: at, ZonesRead: state == mds.FlogiRefused || state == mds.FlogiRead || state == "",
			Ports: []mds.Port{{Name: "fc1/1", VSAN: 20, State: "up", Mode: "F"}}, FlogiState: state, FlogiWhy: why}
	}
	for _, tc := range []struct {
		name               string
		b                  *mds.Inventory
		notLogged, unknown int
		wantWhy            string
	}{
		{"npv", b(mds.FlogiNPV, "NPV mode: servers log in on the core"), 0, 2, "NPV mode: servers log in on the core"},
		{"refused", b(mds.FlogiRefused, "show flogi database: permission denied"), 0, 2, "permission denied"},
		{"failed", b(mds.FlogiFailed, "timeout"), 0, 2, "timeout"},
		{"read and empty: really logged out", b(mds.FlogiRead, ""), 2, 0, ""},
		{"old inventory: the guess (ports up, no logins)", b("", ""), 0, 2, "not read yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := buildPartial(t, Inputs{At: at, Fabric: []*mds.Inventory{a1, tc.b}, MDSExpected: []string{"mds-a1", "mds-b1"}})
			ctx := context.Background()
			issues, _ := s.IssueCounts(ctx)
			if issues["hba_not_logged_in"] != tc.notLogged || issues["hba_login_unknown"] != tc.unknown {
				t.Fatalf("not logged in %d unknown %d, want %d %d", issues["hba_not_logged_in"], issues["hba_login_unknown"], tc.notLogged, tc.unknown)
			}
			var why string
			_ = s.db.QueryRow(`SELECT COALESCE(max(why), '') FROM hba_login_unknown`).Scan(&why)
			if !strings.Contains(why, tc.wantWhy) {
				t.Errorf("why %q, want it to contain %q", why, tc.wantWhy)
			}
			sw, err := s.Switches(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range sw {
				if x.Name == "mds-b1" && (x.FlogiState != tc.b.FlogiState || x.FlogiWhy != tc.b.FlogiWhy) {
					t.Errorf("switch row flogi %q %q, want %q %q", x.FlogiState, x.FlogiWhy, tc.b.FlogiState, tc.b.FlogiWhy)
				}
			}
		})
	}
}

// The "FI uplinks log in nowhere" inference is for old inventories only: with
// FlogiState on every switch (read), the HBA is logged out, not unknown.
func TestFIInferenceOnlyWithoutFlogiState(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		unk   int
	}{{"old inventories", "", 1}, {"state read", mds.FlogiRead, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			const upA, upB = "20:41:00:de:fb:00:00:01", "20:42:00:de:fb:00:00:01"
			fab := []*mds.Inventory{
				{Switch: "mds-a1", Fabric: "A", FlogiState: tc.state, Ports: []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}},
					Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: upA}, {Port: "fc1/1", VSAN: 10, WWPN: hba1}}},
				{Switch: "mds-b1", Fabric: "B", FlogiState: tc.state, Ports: []mds.Port{{Name: "fc1/1", VSAN: 20, State: "up"}},
					Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: "50:00:09:73:00:00:00:09"}}},
			}
			dom := &ucs.Inventory{Domain: "ucs1", VHBAs: []ucs.VHBA{{WWPN: hba1, FI: "A", Name: "a"}, {WWPN: hba2, FI: "B", Name: "b"}},
				Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: upA}, {FI: "B", Port: "1/1", State: "up", WWPN: upB}}}
			s := buildPartial(t, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}})
			var unk int
			_ = s.db.QueryRow(`SELECT count(*) FROM hba_login_unknown WHERE wwpn = ?`, hba2).Scan(&unk)
			if unk != tc.unk {
				t.Fatalf("hba2 unknown %d, want %d", unk, tc.unk)
			}
		})
	}
}

// A vHBA with no readable WWPN (kept by UCS with WWPN "") is joined to its
// ESXi host by service profile name and FI, so the FI page counts it with its
// names; an HBA nothing names stays "login only" (inferVHBAs).
func TestNoWWPNVHBAJoinsHostByProfile(t *testing.T) {
	const upA, upB = "20:41:00:de:fb:00:00:01", "20:42:00:de:fb:00:00:01"
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", Ports: []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: upA}, {Port: "fc1/1", VSAN: 10, WWPN: hba1}}},
		{Switch: "mds-b1", Fabric: "B", Ports: []mds.Port{{Name: "fc1/1", VSAN: 20, State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: upB}, {Port: "fc1/1", VSAN: 20, WWPN: hba2}}},
	}
	for _, tc := range []struct {
		name      string
		vhbas     []ucs.VHBA
		wantNamed int // FI-A rows with a vHBA name
		wantLogin int // FI-A login-only rows
		wantB     int
	}{
		{"profile names the host: both FIs", []ucs.VHBA{{FI: "A", Name: "vhba-a", Profile: "ESX-A1.corp.local"}, {FI: "B", Name: "vhba-b", Profile: "esx-a1"}}, 1, 0, 1},
		{"profile of no host: login only", []ucs.VHBA{{FI: "A", Name: "vhba-a", Profile: "other-server"}}, 0, 1, 1},
		{"readable WWPN still wins", []ucs.VHBA{{WWPN: hba1, FI: "A", Name: "vhba-a", Profile: "esx-a1"}}, 1, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dom := &ucs.Inventory{Domain: "ucs1", VHBAs: tc.vhbas,
				Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: upA}, {FI: "B", Port: "1/1", State: "up", WWPN: upB}}}
			s := buildPartial(t, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}})
			a, err := s.FIDetail(context.Background(), "ucs1", "A")
			if err != nil {
				t.Fatal(err)
			}
			var named, login int
			for _, v := range a.VHBAs {
				if v.LoginOnly {
					login++
				} else {
					named++
					if v.Host != "esx-a1" || v.VHBA != "vhba-a" {
						t.Errorf("row %+v", v)
					}
				}
			}
			if named != tc.wantNamed || login != tc.wantLogin {
				t.Errorf("FI-A named %d login-only %d, want %d %d (%+v)", named, login, tc.wantNamed, tc.wantLogin, a.VHBAs)
			}
			b, err := s.FIDetail(context.Background(), "ucs1", "B")
			if err != nil {
				t.Fatal(err)
			}
			if len(b.VHBAs) != tc.wantB {
				t.Errorf("FI-B rows %d, want %d", len(b.VHBAs), tc.wantB)
			}
		})
	}
}
