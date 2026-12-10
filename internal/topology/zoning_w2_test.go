package topology

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

var w2At = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// fabB: fabric B with hba2 zoned to target2, so app01 keeps a lane on B.
func fabB() *mds.Inventory {
	return &mds.Inventory{Switch: "mds-b1", Fabric: "B", Collected: w2At, ZonesRead: true,
		Zones:  []mds.Zone{{VSAN: 20, Name: "zB", Members: []string{hba2, target2}}},
		Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: hba2}, {Port: "fc1/2", VSAN: 20, WWPN: target2}}}
}

func lanesTo(t *testing.T, s *Snapshot, w string) []string {
	t.Helper()
	return targetWWPNs(pathOf(t, s, w))
}

// IVR zones join members of different VSANs; an HBA zoned only by IVR is
// zoned. Each member must be logged in on the VSAN the IVR zone names for it.
func TestIVRZoning(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ivr         []mds.IVRZone
		wantTargets []string
		mismatch    int
	}{
		{"no IVR: not zoned", nil, nil, 0},
		{"IVR zone joins VSAN 10 and 30", []mds.IVRZone{{Zoneset: "ivrzs", Name: "ivr1",
			Members: []mds.IVRMember{{WWPN: hba1, VSAN: 10, AFID: 1}, {WWPN: target, VSAN: 30, AFID: 1}}}}, []string{target}, 0},
		{"IVR member by device-alias", []mds.IVRZone{{Zoneset: "ivrzs", Name: "ivr1",
			Members: []mds.IVRMember{{WWPN: hba1, VSAN: 10}, {Alias: "pmax_fa1", VSAN: 30}}}}, []string{target}, 0},
		{"IVR names the wrong VSAN for the HBA", []mds.IVRZone{{Zoneset: "ivrzs", Name: "ivr1",
			Members: []mds.IVRMember{{WWPN: hba1, VSAN: 11}, {WWPN: target, VSAN: 30}}}}, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a1 := &mds.Inventory{Switch: "mds-a1", Fabric: "A", Collected: w2At, ZonesRead: true, ZonesAt: w2At,
				Aliases:  map[string]string{"pmax_fa1": target},
				IVRZones: tc.ivr,
				Logins:   []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 30, WWPN: target}}}
			s := buildPartial(t, Inputs{At: w2At, Fabric: []*mds.Inventory{a1, fabB()}})
			if got := lanesTo(t, s, hba1); !slices.Equal(got, tc.wantTargets) {
				t.Errorf("hba1 targets %v, want %v", got, tc.wantTargets)
			}
			issues, _ := s.IssueCounts(context.Background())
			notZoned := issues["hba_not_zoned"]
			if (len(tc.wantTargets) == 0) != (notZoned > 0) {
				t.Errorf("hba_not_zoned %d with targets %v", notZoned, tc.wantTargets)
			}
			if issues["zone_vsan_mismatch"] != tc.mismatch {
				t.Errorf("zone_vsan_mismatch %d, want %d", issues["zone_vsan_mismatch"], tc.mismatch)
			}
		})
	}
}

// A zone of VSAN 10 does not zone an HBA logged in only on VSAN 20: no
// false path, and the zone lists the member as "other VSAN".
func TestZoneVSANvsLoginVSAN(t *testing.T) {
	for _, tc := range []struct {
		name        string
		hbaVSANs    []int
		wantTargets []string
	}{
		{"same VSAN", []int{10}, []string{target}},
		{"other VSAN", []int{20}, nil},
		{"logged in on both (TF trunk)", []int{20, 10}, []string{target}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lg := []mds.Login{{Port: "fc1/2", VSAN: 10, WWPN: target}}
			for _, v := range tc.hbaVSANs {
				lg = append(lg, mds.Login{Port: "fc1/1", VSAN: v, WWPN: hba1})
			}
			a1 := &mds.Inventory{Switch: "mds-a1", Fabric: "A", Collected: w2At, ZonesRead: true,
				Zones: []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{hba1, target}}}, Logins: lg}
			s := buildPartial(t, Inputs{At: w2At, Fabric: []*mds.Inventory{a1, fabB()}})
			if got := lanesTo(t, s, hba1); !slices.Equal(got, tc.wantTargets) {
				t.Errorf("hba1 targets %v, want %v", got, tc.wantTargets)
			}
			issues, _ := s.IssueCounts(context.Background())
			if want := len(tc.wantTargets) == 0; (issues["zone_vsan_mismatch"] == 1) != want {
				t.Errorf("zone_vsan_mismatch %d, want one: %v", issues["zone_vsan_mismatch"], want)
			}
			ctx := context.Background()
			x, err := s.ZoneIndex(ctx)
			if err != nil {
				t.Fatal(err)
			}
			z, ok := x.FindZone("A", 10, "z1")
			if !ok {
				t.Fatal("zone z1 missing")
			}
			d, err := s.ZoneDetail(ctx, x, z)
			if err != nil {
				t.Fatal(err)
			}
			other := 0
			for _, m := range d.List {
				if m.Given == "vsan" {
					other++
				}
			}
			if want := len(tc.wantTargets) == 0; (other == 1) != want {
				t.Errorf("zone page lists %d other-VSAN members, want one: %v (%+v)", other, want, d.List)
			}
		})
	}
}

// An FI SAN port-channel to an MDS F-port-channel: the FLOGI on the MDS is
// the port-channel's WWN, so no FI member pWWN logged in. The FI uplinks are
// found through port-channel membership (and the MDS member count when the
// FI has several). Port names come in three spellings.
func TestFIFPortChannel(t *testing.T) {
	pcUp := func(port, pc string, n byte) ucs.Uplink {
		return ucs.Uplink{FI: "A", Port: port, State: "up", PortChannel: pc, WWPN: "20:01:00:de:fb:00:01:0" + string('0'+n)}
	}
	for _, tc := range []struct {
		name    string
		uplinks []ucs.Uplink
		wantUps []string
		wantBy  string
	}{
		{"one FI port-channel", []ucs.Uplink{pcUp("1/1", "10", 1), pcUp("1/2", "10", 2)}, []string{"1/1", "1/2"}, "portchannel"},
		{"two port-channels, member count decides", []ucs.Uplink{pcUp("1/1", "10", 1), pcUp("1/2", "10", 2),
			pcUp("1/3", "20", 3), pcUp("1/4", "20", 4), pcUp("1/5", "20", 5)}, []string{"1/1", "1/2"}, "portchannel"},
		{"two alike: not guessed", []ucs.Uplink{pcUp("1/1", "10", 1), pcUp("1/2", "10", 2),
			pcUp("1/3", "20", 3), pcUp("1/4", "20", 4)}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a1 := &mds.Inventory{Switch: "mds-a1", Fabric: "A", Collected: w2At, ZonesRead: true,
				Zones: []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{hba1, target}}},
				Ports: []mds.Port{{Name: "port-channel10", VSAN: 10, State: "up", Mode: "F"},
					{Name: "fc1/1", State: "up", Mode: "F"}, {Name: "fc1/2", State: "up", Mode: "F"}},
				PortChannels: []mds.PortChannel{{Name: "san-port-channel10", Members: []mds.PCMember{{Port: "fc1/1"}, {Port: "fc1/2"}}}},
				Logins: []mds.Login{{Port: "san-port-channel 10", VSAN: 10, WWPN: "24:0a:00:de:fb:00:01:00"},
					{Port: "San-Port-Channel10", VSAN: 10, WWPN: hba1}, {Port: "fc1/9", VSAN: 10, WWPN: target}}}
			dom := &ucs.Inventory{Domain: "ucs1", VHBAs: []ucs.VHBA{{WWPN: hba1, FI: "A"}, {WWPN: hba2, FI: "B"}}, Uplinks: tc.uplinks}
			s := buildPartial(t, Inputs{At: w2At, Fabric: []*mds.Inventory{a1, fabB()}, UCS: []*ucs.Inventory{dom}})
			r := pathOf(t, s, hba1)
			if r.SwitchPort != "port-channel10" {
				t.Errorf("switch port %q, want the show interface name port-channel10", r.SwitchPort)
			}
			if !slices.Equal(r.SwitchPCMembers, []string{"fc1/1", "fc1/2"}) {
				t.Errorf("MDS port-channel members %v", r.SwitchPCMembers)
			}
			if !slices.Equal(r.FIUplinks, tc.wantUps) || r.FIPinnedBy != tc.wantBy {
				t.Errorf("FI uplinks %v by %q, want %v by %q", r.FIUplinks, r.FIPinnedBy, tc.wantUps, tc.wantBy)
			}
			var logins int
			if err := s.db.QueryRow(`SELECT logins FROM switch_ports WHERE switch='mds-a1' AND port='port-channel10'`).Scan(&logins); err != nil || logins != 2 {
				t.Errorf("port-channel10 logins %d (%v), want 2 (FLOGI spelling joined)", logins, err)
			}
		})
	}
}

func TestPortNameKey(t *testing.T) {
	for in, want := range map[string]string{
		"port-channel1": "port-channel1", "san-port-channel 1": "port-channel1", "San-Port-Channel1": "port-channel1",
		"Port-Channel 10": "port-channel10", "fc1/5": "fc1/5", "fc01/05": "fc1/5", "fc1/10": "fc1/10", "vfc100": "vfc100", "fc10/0": "fc10/0",
	} {
		if got := portNameKey(in); got != want {
			t.Errorf("portNameKey(%q) = %q, want %q", in, got, want)
		}
	}
}

// The array port of hba1's only zone logs in on mds-a2, which is configured
// but unread: rebooting mds-b1 (app01's other lane) must not claim app01
// loses access; the lane is unknown. With mds-a2 not configured the array
// port is really logged out and the lane is dead.
func TestArrayPortUnknownWhileSwitchUnread(t *testing.T) {
	a1 := &mds.Inventory{Switch: "mds-a1", Fabric: "A", Collected: w2At, ZonesRead: true,
		Zones:  []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{hba1, target}}},
		Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}, {Port: "fc1/3", VSAN: 10, WWPN: hba3}}}
	for _, tc := range []struct {
		name     string
		expected []string
		lost     bool
	}{
		{"array port's switch unread", []string{"mds-a1", "mds-a2", "mds-b1"}, false},
		{"all switches read: lane dead", []string{"mds-a1", "mds-b1"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := buildPartial(t, Inputs{At: w2At, Fabric: []*mds.Inventory{a1, fabB()}, MDSExpected: tc.expected})
			im, err := s.Impact(context.Background(), "switch", "mds-b1")
			if err != nil {
				t.Fatal(err)
			}
			lost := false
			for _, v := range im.LoseAccess {
				lost = lost || v.Name == "app01"
			}
			if lost != tc.lost {
				t.Errorf("app01 lose access %v, want %v (unknown %d %q)", lost, tc.lost, im.Unknown, im.UnknownWhy)
			}
			if !tc.lost && im.Unknown == 0 {
				t.Errorf("lane through the unread switch not counted unknown")
			}
		})
	}
}

// One fabric letter whose switches sit at two sites (the simulator's shape):
// each site's switch reports the same zoneset. The letter total counts each
// zone once, a member's zone count is not doubled, and a domain-id member
// whose switch is at the other site still resolves.
func TestZonesOnceAcrossSites(t *testing.T) {
	zs := []mds.Zone{
		{VSAN: 10, Name: "z1", Members: []string{hba1, target}},
		{VSAN: 10, Name: "z2", Members: []string{hba3}, Unresolved: 1, Refs: []mds.MemberRef{{Port: "fc1/3", Domain: 2}}},
	}
	m1 := &mds.Inventory{Switch: "mds-m1", Fabric: "A", Collected: w2At, ZonesRead: true, Zones: zs,
		Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, FCID: "0x010000", WWPN: hba1}, {Port: "fc1/2", VSAN: 10, FCID: "0x010100", WWPN: hba3}}}
	f1 := &mds.Inventory{Switch: "mds-f1", Fabric: "A", Collected: w2At, ZonesRead: true, Zones: zs,
		Logins: []mds.Login{{Port: "fc1/2", VSAN: 10, FCID: "0x020000", WWPN: target}, {Port: "fc1/3", VSAN: 10, FCID: "0x020100", WWPN: target2}}}
	sites := config.SiteRules{Sites: []config.Site{{Name: "maof", Match: []string{"mds-m*"}}, {Name: "fn", Match: []string{"mds-f*"}}}}
	s := buildPartial(t, Inputs{At: w2At, Fabric: []*mds.Inventory{m1, f1, fabB()}, Sites: sites})
	ctx := context.Background()
	sym, err := s.Symmetry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sym.Zones["A"] != 2 || sym.SiteZones["maof/A"] != 2 || sym.SiteZones["fn/A"] != 2 {
		t.Errorf("zones A %d, per site %v; want 2 and 2 per site", sym.Zones["A"], sym.SiteZones)
	}
	issues, _ := s.IssueCounts(ctx)
	if issues["zone_member_unresolved"] != 0 {
		t.Errorf("domain-id member unresolved at one site: %d", issues["zone_member_unresolved"])
	}
	x, err := s.ZoneIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := x.zonesOf[hba1]; n != 1 {
		t.Errorf("hba1 in %d zones, want 1 (one zone stored at two sites)", n)
	}
}

// Fabric "A" at two sites is TWO fabrics when the switches and zonesets differ
// (even if a zone name repeats), and ONE when both sites hold the same zoneset.
func TestFabricGroupsSameNameTwoSites(t *testing.T) {
	sites := config.SiteRules{Sites: []config.Site{{Name: "maof", Match: []string{"mds-m*"}}, {Name: "fn", Match: []string{"mds-f*"}}}}
	mk := func(sw string, zs []mds.Zone) *mds.Inventory {
		return &mds.Inventory{Switch: sw, Fabric: "A", Collected: w2At, ZonesRead: true, Zones: zs}
	}
	same := []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{hba1, target}}, {VSAN: 10, Name: "z2", Members: []string{hba3, target2}}}
	other := []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{hba3, target2}}, {VSAN: 10, Name: "z9", Members: []string{hba2, target}}}
	for _, tc := range []struct {
		name         string
		m, f         []mds.Zone
		wantFabrics  int
		wantZonesA   int
		wantPerGroup []int
	}{
		{"one zoneset over both sites: one fabric", same, same, 1, 2, []int{2}},
		{"different switches and zones, one name repeats: two fabrics", same, other, 2, 4, []int{2, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := buildPartial(t, Inputs{At: w2At, Fabric: []*mds.Inventory{mk("mds-m1", tc.m), mk("mds-f1", tc.f), fabB()}, Sites: sites})
			sym, err := s.Symmetry(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for id := range sym.Groups.Zones {
				if sym.Groups.Letter[id] == "A" {
					n++
				}
			}
			if n != tc.wantFabrics || sym.Zones["A"] != tc.wantZonesA {
				t.Errorf("A is %d fabrics with %d zones (groups %+v), want %d and %d", n, sym.Zones["A"], sym.Groups, tc.wantFabrics, tc.wantZonesA)
			}
			if sym.SiteZones["maof/A"] != 2 || sym.SiteZones["fn/A"] != 2 {
				t.Errorf("per site %v", sym.SiteZones)
			}
		})
	}
}
