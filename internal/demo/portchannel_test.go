package demo

import "testing"

// Member ports must not collide with login ports, and the uneven channel is planted.
func TestPCMembers(t *testing.T) {
	for _, sc := range []Scale{{VCenters: 1, Hosts: 32, VMs: 200}, Full} {
		e := Build(sc)
		seen := map[string]bool{}
		for _, p := range e.Ports {
			k := p.Switch + "/" + p.Port
			if seen[k] {
				t.Fatalf("port %s twice", k)
			}
			seen[k] = true
		}
		if e.PCUneven[0] == "" || e.PCUneven[0] == e.ISLCase[0] {
			t.Errorf("uneven port-channel %v (ISL case %v)", e.PCUneven, e.ISLCase)
		}
		n := 0
		for _, inv := range e.Inputs.Fabric {
			for _, pc := range inv.PortChannels {
				if pc.Name == "port-channel1" || pc.Name == "port-channel2" { // the ISL pair; the FI port-channels are fi.go's
					n += len(pc.Members)
				}
			}
		}
		if n != len(e.islPair)*2*pcMembers {
			t.Errorf("%d members on %d switches", n, len(e.MDS))
		}
	}
}
