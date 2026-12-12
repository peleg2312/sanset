package demo

import (
	"fmt"
	"math"
	"strconv"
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
		if pu := pcUtil[p.Switch+"/"+pc]; pu >= 0.9 {
			// A busy case's members all hold its mark at any hour, so their
			// sum (the channel's own counters) stays over it too.
			u = pu
		}
		if uneven1(p.Switch) && pc == "port-channel1" {
			u = uneven[p.Port]
		}
		p.Util, p.TxWait, p.Grow = u, 0, 0
		if u >= 0.85 {
			p.TxWait = 0.02
		}
	}
	// The channel's own Util (read by the cases' pickers) is its members'
	// average; its counters are their sum (pcMembersOf).
	for i := range e.Ports {
		if p := &e.Ports[i]; uneven1(p.Switch) && p.Port == "port-channel1" {
			p.Util, p.TxWait = (0.66+0.07+0.08+0.06)/4, 0
		}
	}
}

// pcMembersOf maps "switch/port-channel" to its member ports (as in "show
// port-channel database"), so a port-channel's counters are the sum of its
// members' (as NX-OS reports them) and its busy % is that sum over the
// members that are up times their speed (docs/portchannel.md).
func (m *Metrics) pcMembersOf() map[string][]PortInfo {
	m.pcOnce.Do(func() {
		at := map[string]PortInfo{}
		for _, p := range m.E.Ports {
			at[p.Switch+"/"+p.Port] = p
		}
		m.pcMembers = map[string][]PortInfo{}
		for sw, inv := range m.E.fab {
			for _, pc := range inv.PortChannels {
				for _, mb := range pc.Members {
					if p, ok := at[sw+"/"+mb.Port]; ok {
						m.pcMembers[sw+"/"+pc.Name] = append(m.pcMembers[sw+"/"+pc.Name], p)
					}
				}
			}
		}
	})
	return m.pcMembers
}

// portUtil is one physical port's busy share (0..1) at t.
func portUtil(p PortInfo, t float64, m *Metrics) float64 {
	u := p.Util * wobble(p.Switch+p.Port, t) * weekShape(t)
	if p.Grow > 0 {
		u *= 1 + (p.Grow-1)*m.ramp(t)
	}
	if p.Surge > 0 { // portnorms.go
		u *= 1 + (p.Surge-1)*m.ramp(t)
	}
	if p.Daily {
		u *= m.dailyBackup(t)
	}
	if p.Util >= 0.9 {
		// The overloaded-port case must stay over the threshold at any hour,
		// or the demo (and TestDemoDiagnosis) reads it as slow drain.
		u = math.Max(u, p.Util-0.02)
	} else if p.Util >= 0.7 && p.Grow == 0 && p.Surge == 0 && !p.Daily {
		// A planted busy port (70-90 %) stays busy, under the bad mark, at
		// any hour: both ends of an FI uplink read it the same (fi.go).
		u = p.Util * (0.97 + 0.06*frac(p.Switch+p.Port+strconv.FormatInt(int64(st(t)/300), 10)))
	}
	return math.Min(0.99, u)
}

// portBytes is one physical port's Tx (the busier direction: busy % of a
// 32G port, 3.2 GB/s) or Rx bytes per second at t.
func portBytes(p PortInfo, t float64, m *Metrics, rx bool) float64 {
	if p.Down {
		return 0
	}
	v := portUtil(p, t, m) * 3.2e9
	if rx {
		v *= 0.35 + 0.3*frac(p.Switch+p.Port+"rx")
	}
	return v
}

// pcBytes is a port-channel's Tx and Rx: the sum of its members'.
func pcBytes(ms []PortInfo, t float64, m *Metrics) (tx, rx float64) {
	for _, p := range ms {
		tx += portBytes(p, t, m, false)
		rx += portBytes(p, t, m, true)
	}
	return tx, rx
}

// pcUp counts a port-channel's members that are up (its speed is theirs).
func pcUp(ms []PortInfo) int {
	n := 0
	for _, p := range ms {
		if !p.Down {
			n++
		}
	}
	return n
}
