package topology

import (
	"context"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

func TestPortKind(t *testing.T) {
	for _, c := range []struct {
		name string
		f    PortFacts
		want string
	}{
		{"E port", PortFacts{Name: "fc1/1", Mode: "E", State: "up"}, KindISL},
		{"TE trunking", PortFacts{Name: "fc1/1", Mode: "te", State: "trunking"}, KindISL},
		{"TE port-channel", PortFacts{Name: "port-channel10", Mode: "TE", State: "trunking"}, KindISL},
		{"san-port-channel TE", PortFacts{Name: "san-port-channel 10", Mode: "TE", State: "up"}, KindISL},
		{"isolated E: still an ISL", PortFacts{Name: "fc1/2", Mode: "E", State: "isolated"}, KindISL},
		{"down E: not an ISL", PortFacts{Name: "fc1/3", Mode: "E", State: "down"}, KindUnused},
		{"sfpAbsent, no mode", PortFacts{Name: "fc1/4", State: "sfpAbsent"}, KindUnused},
		{"down with last-seen host", PortFacts{Name: "fc1/4", State: "down", WWPN: "10:00:00:00:c9:00:00:01", Host: "vc/esx1"}, KindHost},
		{"F port-channel to FI (site)", PortFacts{Name: "port-channel1", Mode: "F", State: "up", Logins: 40, WWPN: "20:00:00:25:b5:00:00:01"}, KindFI},
		{"TF port-channel no login yet", PortFacts{Name: "port-channel2", Mode: "TF", State: "up"}, KindOther},
		{"no-mode port-channel, F members", PortFacts{Name: "port-channel3", State: "up", MemberModes: []string{"F", "F"}, Logins: 12}, KindFI},
		{"no-mode port-channel, F members, no login", PortFacts{Name: "port-channel3", State: "up", MemberModes: []string{"--", "F"}}, KindOther},
		{"no-mode port-channel, TE members", PortFacts{Name: "port-channel4", State: "up", MemberModes: []string{"TE", "--"}}, KindISL},
		{"no-mode port-channel, nothing known, no logins", PortFacts{Name: "Port-Channel 5", State: "up"}, KindOther},
		{"no-mode port-channel with logins", PortFacts{Name: "port-channel6", State: "up", Logins: 3, WWPN: "20:00:00:25:b5:00:00:02"}, KindFI},
		{"FI own login, one vHBA", PortFacts{Name: "fc1/5", Mode: "F", State: "up", Logins: 1, WWPN: "20:01:00:de:fb:00:00:01", FIUplink: true}, KindFI},
		{"TF port with vHBAs", PortFacts{Name: "fc1/6", Mode: "TF", State: "up", Logins: 30, WWPN: "20:00:00:25:b5:00:00:03", Host: "vc/esx2"}, KindFI},
		{"NP on NPV MDS: core uplink, not host", PortFacts{Name: "fc1/7", Mode: "NP", State: "up", Logins: 1, Host: "vc/esx3"}, KindCore},
		{"TNP", PortFacts{Name: "fc1/8", Mode: "TNP", State: "trunking"}, KindCore},
		{"PowerMax by match", PortFacts{Name: "fc2/1", Mode: "F", State: "up", Logins: 1, WWPN: "50:00:09:73:00:00:00:01", Array: "000120000412"}, KindArray},
		{"NetApp by OUI", PortFacts{Name: "fc2/2", Mode: "F", State: "up", Logins: 3, WWPN: "20:01:00:a0:98:00:00:01"}, KindArray},
		{"Pure by OUI", PortFacts{Name: "fc2/3", Mode: "F", State: "up", Logins: 1, WWPN: "52:4a:93:00:00:00:00:01"}, KindArray},
		{"host", PortFacts{Name: "fc2/4", Mode: "F", State: "up", Logins: 1, WWPN: "10:00:00:00:c9:00:00:02", Host: "vc/esx4"}, KindHost},
		{"unknown login", PortFacts{Name: "fc2/5", Mode: "F", State: "up", Logins: 1, WWPN: "10:00:00:00:c9:00:00:03"}, KindOther},
		{"F port with no mode word (--)", PortFacts{Name: "fc2/6", Mode: "--", State: "up"}, KindOther},
	} {
		if got := PortKind(c.f); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestIsPortChannel(t *testing.T) {
	for n, want := range map[string]bool{"port-channel1": true, "Port-Channel 10": true, "san-port-channel5": true, "po12": true,
		"fc1/1": false, "vfc1": false, "port": false, "po": false} {
		if IsPortChannel(n) != want {
			t.Errorf("%s: want %v", n, want)
		}
	}
}

// One ISL list for What if and Impact: the members of an ISL port-channel go
// with it, a lone E port stays, F/TF port-channels to FIs, down E ports and
// an NPV MDS's NP uplinks are not ISLs.
func TestISLPortsKinds(t *testing.T) {
	isl := func(name string) mds.Port { return mds.Port{Name: name, State: "trunking", Mode: "TE"} }
	s := impactEstateWith(t, func(f []*mds.Inventory) []*mds.Inventory {
		var logins []mds.Login
		for i, w := range []string{"20:00:00:25:b5:aa:00:01", "20:00:00:25:b5:aa:00:02", "20:00:00:25:b5:aa:00:03"} {
			logins = append(logins, mds.Login{Port: "port-channel5", VSAN: 10 + i%2, WWPN: w, FCID: "0x0a000" + string(rune('1'+i))})
		}
		return append(f, &mds.Inventory{Switch: "mds-a3", Fabric: "A", Logins: logins, Ports: []mds.Port{
			isl("port-channel1"), isl("fc2/1"), isl("fc2/2"),
			{Name: "port-channel5", State: "up", Mode: "F"}, {Name: "fc3/1", State: "up", Mode: "F"}, {Name: "fc3/2", State: "up", Mode: "F"},
			{Name: "port-channel6", State: "up"}, {Name: "fc3/3", State: "up", Mode: "F"},
			{Name: "fc4/1", State: "up", Mode: "E"}, {Name: "fc4/2", State: "down", Mode: "E"}, {Name: "fc5/1", State: "up", Mode: "NP"}},
			PortChannels: []mds.PortChannel{
				{Name: "port-channel1", Members: []mds.PCMember{{Port: "fc2/1", State: "up"}, {Port: "fc2/2", State: "up"}}},
				{Name: "port-channel5", Members: []mds.PCMember{{Port: "fc3/1", State: "up"}, {Port: "fc3/2", State: "up"}}},
				{Name: "port-channel6", Members: []mds.PCMember{{Port: "fc3/3", State: "up"}}}}})
	})
	ctx := context.Background()
	got, err := s.WIISLs(ctx, []string{"mds-a3"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range got {
		names = append(names, p.Port)
	}
	if len(names) != 2 || names[0] != "fc4/1" || names[1] != "port-channel1" {
		t.Fatalf("ISLs %v, want [fc4/1 port-channel1]", names)
	}
	ports, err := s.FabricPorts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, p := range ports {
		if p.Switch == "mds-a3" {
			kinds[p.Port] = p.KindOf()
			if p.Port == "port-channel5" && p.Logins != 3 {
				t.Errorf("port-channel5 logins %d", p.Logins)
			}
			if p.Port == "fc2/1" && p.Channel != "port-channel1" {
				t.Errorf("fc2/1 channel %q", p.Channel)
			}
		}
	}
	for port, want := range map[string]string{"port-channel1": KindISL, "port-channel5": KindFI, "port-channel6": KindOther,
		"fc4/2": KindUnused, "fc5/1": KindCore, "fc4/1": KindISL} {
		if kinds[port] != want {
			t.Errorf("%s: %s want %s", port, kinds[port], want)
		}
	}
	im, err := s.Impact(ctx, "switch", "mds-a3")
	if err != nil {
		t.Fatal(err)
	}
	if im.Transit != nil && im.Transit.ISLPorts != 2 {
		t.Errorf("transit ISL ports %d, want 2", im.Transit.ISLPorts)
	}
}

// A TF trunk's login in two VSANs (an FI's own pWWN) counts once on the port.
func TestPortLoginsDistinctAcrossVSANs(t *testing.T) {
	s := impactEstateWith(t, func(f []*mds.Inventory) []*mds.Inventory {
		return append(f, &mds.Inventory{Switch: "mds-a3", Fabric: "A", Ports: []mds.Port{{Name: "fc1/1", State: "up", Mode: "TF"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: "20:01:00:de:fb:00:00:01", FCID: "0x0a0001"}, {Port: "fc1/1", VSAN: 20, WWPN: "20:01:00:de:fb:00:00:01", FCID: "0x140001"}}})
	})
	var n int
	if err := s.db.QueryRow("SELECT logins FROM switch_ports WHERE switch = 'mds-a3' AND port = 'fc1/1'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("logins %d %v, want 1", n, err)
	}
}
