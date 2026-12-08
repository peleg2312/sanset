package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// ISL ends are joined by name, hostname or a unique IP; a peer SANset does
// not poll and an E port without a topology row are listed apart.
func TestFabricMap(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pc := func(n string) mds.Port { return mds.Port{Name: n, State: "up", Mode: "TE", Speed: "128 Gbps"} }
	hw := &mds.Hardware{Items: []mds.HWItem{{Name: "Chassis", PID: "DS-C9706", Serial: "S1"}}, Fans: []mds.EnvItem{{Name: "Fan 1", Status: "Failure"}},
		Temps: []mds.Temp{{Sensor: "Inlet", Celsius: 80, Minor: 75}}}
	fab := []*mds.Inventory{
		{Switch: "a1", Fabric: "A", Hostname: "MDS-A1.corp.local", MgmtIP: "10.0.0.1", ISLsRead: true, Hardware: hw,
			Ports:        []mds.Port{pc("port-channel1"), pc("port-channel2"), {Name: "fc1/48", State: "up", Mode: "E"}, {Name: "fc1/47", State: "up", Mode: "E"}},
			PortChannels: []mds.PortChannel{{Name: "port-channel1", Members: []mds.PCMember{{Port: "fc1/1", State: "up"}, {Port: "fc1/2", State: "down"}}}},
			ISLs: []mds.ISLPeer{{Port: "port-channel1", PeerName: "a2", PeerPort: "port-channel1"},
				{Port: "port-channel2", PeerName: "unknown-core", PeerIP: "10.9.9.9", PeerPort: "fc1/1"},
				{Port: "fc1/48", PeerIP: "10.0.0.2", PeerPort: "fc1/48"}}},
		// a2 calls a1 by its short hostname; lists only port-channel1 back.
		{Switch: "a2", Fabric: "A", MgmtIP: "10.0.0.2", ISLsRead: true,
			Ports: []mds.Port{pc("port-channel1"), {Name: "fc1/48", State: "down", Mode: "E"}},
			ISLs:  []mds.ISLPeer{{Port: "port-channel1", PeerName: "mds-a1", PeerPort: "port-channel1"}}},
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, err := s.FabricMap(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !m.Known || len(m.Links) != 2 {
		t.Fatalf("links %+v", m.Links)
	}
	l := m.Links[1] // a1 port-channel1 <-> a2 port-channel1
	if l.A != "a1" || l.APort != "port-channel1" || l.B != "a2" || l.BPort != "port-channel1" || l.Members != 2 || l.MembersUp != 1 || l.OneSided {
		t.Errorf("pc link %+v", l)
	}
	e := m.Links[0] // a1 fc1/48 <-> a2 fc1/48 by IP, one-sided, far end down
	if e.APort != "fc1/48" || e.B != "a2" || !e.OneSided || e.BState != "down" {
		t.Errorf("e-port link %+v", e)
	}
	if len(m.Unmatched) != 2 || m.Unmatched[0].Port != "fc1/47" || m.Unmatched[0].Why != "no peer read" || m.Unmatched[1].PeerName != "unknown-core" {
		t.Errorf("unmatched %+v", m.Unmatched)
	}
	a1, _ := s.SwitchHardware(context.Background(), "a1")
	if a1 == nil || a1.Model != "DS-C9706" || a1.FanBad != 1 || a1.TempHot != 1 || a1.Hostname != "MDS-A1.corp.local" {
		t.Errorf("a1 %+v", a1)
	}
}
