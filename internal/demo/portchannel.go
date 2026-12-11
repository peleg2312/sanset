package demo

import (
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Port-channel members (docs/portchannel.md): every ISL port-channel (only
// the demo's one ISL pair has them, e.islPair) has four 32G members on module
// 16 ("show port-channel database"). They share their port-channel's load
// evenly, except on port-channel1 of the pair, where one member carries most
// of it: the "uneven traffic across members" peer outlier, seen from both ends.

const pcMembers = 4

// pcMemberName: port-channel i's k-th member (fc16/1-4 for port-channel1, fc16/5-8 for 2).
func pcMemberName(i, k int) string { return fmt.Sprintf("fc16/%d", (i-1)*pcMembers+k+1) }

func (e *Estate) addPCMembers(inv *mds.Inventory, pc string, i int) {
	ch := mds.PortChannel{Name: pc}
	for k := 0; k < pcMembers; k++ {
		m := pcMemberName(i, k)
		inv.Ports = append(inv.Ports, mds.Port{Name: m, VSAN: 1, State: "up", Mode: "E", Speed: "32G"})
		ch.Members = append(ch.Members, mds.PCMember{Port: m, State: "up"})
		e.Ports = append(e.Ports, PortInfo{Switch: inv.Switch, Fabric: inv.Fabric, Port: m, RxDBm: -2.4 - frac(inv.Switch+m)})
	}
	inv.PortChannels = append(inv.PortChannels, ch)
}

// pcMemberLoad runs after the port loads are set: members follow their
// port-channel (each carries a quarter of it at a quarter of the speed). On
// the ISL pair's port-channel1 (port-channel2 is the noisy-neighbour case's),
// the first member carries most of the channel's traffic; PCUneven names the
// far switch's end (the busy ISL's switch is ISLCase[0]).
func (e *Estate) pcMemberLoad() {
	if e.islPair[0] == "" {
		return
	}
	pcUtil := map[string]float64{}
	for _, p := range e.Ports {
		if strings.HasPrefix(p.Port, "port-channel") {
			pcUtil[p.Switch+"/"+p.Port] = p.Util
		}
	}
	sw := e.islPair[1]
	uneven1 := func(s string) bool { return s == e.islPair[0] || s == e.islPair[1] }
	e.PCUneven = [3]string{sw, "port-channel1", pcMemberName(1, 0)}
	uneven := map[string]float64{pcMemberName(1, 0): 0.66, pcMemberName(1, 1): 0.07, pcMemberName(1, 2): 0.08, pcMemberName(1, 3): 0.06}
	for i := range e.Ports {
		p := &e.Ports[i]
		if !strings.HasPrefix(p.Port, "fc16/") {
			continue
		}
		var n int
		fmt.Sscanf(p.Port, "fc16/%d", &n)
		pc := fmt.Sprintf("port-channel%d", (n-1)/pcMembers+1)
		u := pcUtil[p.Switch+"/"+pc] * (0.96 + 0.08*frac(p.Switch+p.Port))
		if uneven1(p.Switch) && pc == "port-channel1" {
			u = uneven[p.Port]
		}
		p.Util, p.TxWait, p.Grow = u, 0, 0
		if u >= 0.85 {
			p.TxWait = 0.02
		}
	}
	// The channel's own number is its members' average.
	for i := range e.Ports {
		if p := &e.Ports[i]; uneven1(p.Switch) && p.Port == "port-channel1" {
			p.Util, p.TxWait = (0.66+0.07+0.08+0.06)/4, 0
		}
	}
}
