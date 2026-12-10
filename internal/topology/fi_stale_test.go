package topology

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// A stale UCS Central domain shows on the FI page (reason and since), and an
// FI uplink whose pWWN is seen on two switches and two VSANs is listed once.
func TestFIPageStaleAndDuplicateLogins(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const up = "20:41:00:de:fb:00:00:01"
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", Ports: []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: up}, {Port: "fc1/1", VSAN: 20, WWPN: up}}},
		{Switch: "mds-a2", Fabric: "A", Ports: []mds.Port{{Name: "fc1/9", VSAN: 10, State: "up"}},
			Logins: []mds.Login{{Port: "fc1/9", VSAN: 10, WWPN: up}}},
	}
	since := time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC)
	dom := &ucs.Inventory{Domain: "ucs-dc1", Stale: true, StaleReason: "domain not connected to UCS Central", StaleSince: since,
		Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: up}},
		VHBAs:   []ucs.VHBA{{WWPN: "20:00:00:25:b5:aa:00:01", FI: "A", Name: "vhba-a"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := 0; i < 5; i++ { // the same answer every time
		p, err := s.FIDetail(context.Background(), "ucs-dc1", "A")
		if err != nil {
			t.Fatal(err)
		}
		if !p.Stale || p.StaleReason != dom.StaleReason || !p.StaleSince.Equal(since) {
			t.Fatalf("stale %v %q %v", p.Stale, p.StaleReason, p.StaleSince)
		}
		if len(p.Uplinks) != 1 || p.Uplinks[0].Switch != "mds-a1" {
			t.Fatalf("uplinks %+v", p.Uplinks)
		}
	}
	dom.Stale = false
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}}); err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(path)
	defer s2.Close()
	if p, err := s2.FIDetail(context.Background(), "ucs-dc1", "A"); err != nil || p.Stale {
		t.Errorf("fresh domain shown stale: %+v %v", p, err)
	}
}

// An FI uplink whose pWWN is logged in on two switches is one uplink on the
// vHBA's path, also when the path is matched by "the only port-channel".
func TestFIUplinkOnTwoSwitchesListedOnce(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	inv := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", Collected: at, ZonesRead: true,
			Zones:  []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{hba1, target}}},
			Ports:  []mds.Port{{Name: "fc1/5", VSAN: 10, State: "up", Mode: "F"}},
			Logins: []mds.Login{{Port: "fc1/5", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 10, WWPN: target}}},
		{Switch: "mds-a2", Fabric: "A", Collected: at, Logins: []mds.Login{{Port: "fc1/7", VSAN: 10, WWPN: fiUp}}},
		{Switch: "mds-a3", Fabric: "A", Collected: at, Logins: []mds.Login{{Port: "fc1/8", VSAN: 10, WWPN: fiUp}}},
		{Switch: "mds-b1", Fabric: "B", Collected: at, Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hba2}}},
	}
	dom := &ucs.Inventory{Domain: "ucs1", VHBAs: []ucs.VHBA{{WWPN: hba1, FI: "A"}, {WWPN: hba2, FI: "B"}},
		Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: fiUp, PortChannel: "10"}, {FI: "A", Port: "1/2", State: "up", WWPN: "20:01:00:de:fb:00:00:02", PortChannel: "10"}}}
	s := buildPartial(t, Inputs{At: at, Fabric: inv, UCS: []*ucs.Inventory{dom}})
	r := pathOf(t, s, hba1)
	seen := map[string]bool{}
	for _, u := range r.FIUplinks {
		if seen[u] {
			t.Errorf("uplink %s listed twice: %v", u, r.FIUplinks)
		}
		seen[u] = true
	}
	if len(r.FIUplinks) != 2 {
		t.Errorf("FI uplinks %v, want 1/1 and 1/2", r.FIUplinks)
	}
}
