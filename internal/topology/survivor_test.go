package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// One UCS domain, FI-A on mds-a1 and FI-B on mds-b1, each through a SAN
// port-channel landing on an MDS F port-channel of two 32G members; mds-a1
// also has an ISL port-channel. Each impact kind names the right survivor.
func TestSurvivorGroups(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	sw := func(name, fab, up1, up2 string) *mds.Inventory {
		return &mds.Inventory{Switch: name, Fabric: fab, Collected: at, ISLsRead: true,
			Ports: []mds.Port{{Name: "fc1/1", VSAN: 1, State: "up", Mode: "F", Speed: "32G"}, {Name: "fc1/2", VSAN: 1, State: "up", Mode: "F", Speed: "32G"},
				{Name: "port-channel101", VSAN: 1, State: "up", Mode: "F", Speed: "64G"},
				{Name: "fc2/1", VSAN: 1, State: "up", Mode: "E", Speed: "32G"}, {Name: "fc2/2", VSAN: 1, State: "up", Mode: "E", Speed: "32G"}},
			PortChannels: []mds.PortChannel{
				{Name: "port-channel101", Members: []mds.PCMember{{Port: "fc1/1", State: "up"}, {Port: "fc1/2", State: "up"}}},
				{Name: "port-channel1", Members: []mds.PCMember{{Port: "fc2/1", State: "up"}, {Port: "fc2/2", State: "up"}}}},
			Logins: []mds.Login{{Port: "port-channel101", VSAN: 1, WWPN: up1}, {Port: "port-channel101", VSAN: 1, WWPN: up2}}}
	}
	const a1, a2, b1, b2 = "20:01:00:de:fb:00:00:0a", "20:02:00:de:fb:00:00:0a", "20:01:00:de:fb:00:00:0b", "20:02:00:de:fb:00:00:0b"
	fab := []*mds.Inventory{sw("mds-a1", "A", a1, a2), sw("mds-b1", "B", b1, b2)}
	dom := &ucs.Inventory{Domain: "ucs-1",
		Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: a1, PortChannel: "10", Speed: 32}, {FI: "A", Port: "1/2", State: "up", WWPN: a2, PortChannel: "10", Speed: 32},
			{FI: "B", Port: "1/1", State: "up", WWPN: b1, PortChannel: "20", Speed: 32}, {FI: "B", Port: "1/2", State: "up", WWPN: b2, PortChannel: "20", Speed: 32}},
		VHBAs: []ucs.VHBA{{WWPN: "20:00:00:25:b5:aa:00:01", FI: "A", Name: "fc0"}, {WWPN: "20:00:00:25:b5:bb:00:01", FI: "B", Name: "fc1"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ports := func(ps []SurvivorPort) string {
		var out []string
		for _, p := range ps {
			out = append(out, p.Switch+" "+p.Port)
		}
		return strings.Join(out, ",")
	}
	peerB := "mds-b1 fc1/1,mds-b1 fc1/2"
	for _, tc := range []struct {
		kind, value      string
		lost, keep, link string
		survivor         string // a part of it
		none             bool
	}{
		{kind: "fi", value: "ucs-1/A", lost: "mds-a1 fc1/1,mds-a1 fc1/2", keep: peerB, link: "/fabric/fi/ucs-1/B", survivor: "ucs-1 FI-B uplinks (port-channel101 on mds-b1)"},
		{kind: "switch", value: "mds-a1", lost: "mds-a1 fc1/1,mds-a1 fc1/2", keep: peerB, link: "/fabric/fi/ucs-1/B", survivor: "FI-B uplinks"},
		{kind: "fabric", value: "A", lost: "mds-a1 fc1/1,mds-a1 fc1/2", keep: peerB, link: "/fabric/fi/ucs-1/B", survivor: "FI-B uplinks"},
		{kind: "port", value: "mds-a1/port-channel101", lost: "mds-a1 fc1/1,mds-a1 fc1/2", keep: peerB, link: "/fabric/fi/ucs-1/B", survivor: "FI-B uplinks"},
		// One member of the FI's channel: the FI's own uplinks left carry it.
		{kind: "port", value: "mds-a1/fc1/1", lost: "mds-a1 fc1/1", keep: "mds-a1 fc1/2", link: "/fabric/fi/ucs-1/A", survivor: "the uplinks left"},
		// An ISL channel member: the other members.
		{kind: "port", value: "mds-a1/fc2/1", lost: "mds-a1 fc2/1", keep: "mds-a1 fc2/2", link: "/fabric/mds-a1", survivor: "port-channel1 on mds-a1, the 1 other member"},
		{kind: "host", value: "vc/esx", none: true},
		{kind: "port", value: "mds-a1/fc9/9", none: true},
	} {
		gs, err := s.SurvivorGroups(context.Background(), tc.kind, tc.value)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.kind, tc.value, err)
		}
		if tc.none {
			if len(gs) != 0 {
				t.Errorf("%s %s: want none, got %+v", tc.kind, tc.value, gs)
			}
			continue
		}
		if len(gs) != 1 {
			t.Fatalf("%s %s: %d groups %+v", tc.kind, tc.value, len(gs), gs)
		}
		g := gs[0]
		if ports(g.LostPorts) != tc.lost || ports(g.KeepPorts) != tc.keep || g.Link != tc.link || !strings.Contains(g.Survivor, tc.survivor) {
			t.Errorf("%s %s: lost %q keep %q link %q survivor %q", tc.kind, tc.value, ports(g.LostPorts), ports(g.KeepPorts), g.Link, g.Survivor)
		}
		for _, p := range g.KeepPorts {
			if p.Speed != "32G" || p.State != "up" {
				t.Errorf("%s %s: keep port %+v", tc.kind, tc.value, p)
			}
		}
	}
}
