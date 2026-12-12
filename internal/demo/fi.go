package demo

import (
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// UCS fabric interconnects (docs/ucs.md): every FI has eight 32G FC uplinks
// (1/25-1/32) in one SAN port-channel (10 on FI-A, 20 on FI-B) that lands on
// an F port-channel of one MDS switch of its site's fabric. Every vHBA is
// pinned to its FI's port-channel. The fake UCS reports port counters (as
// UCS Manager does) and open faults.
//
// Four FIs carry a diagnosis case (fiCases), each in a domain no other case
// or slow VM uses: a port-channel running on 6 of 8 with a fault on a downed
// uplink, an FI whose uplinks are near line rate, an uplink with CRC errors,
// and a major fault alone.

// FIInfo is one fabric interconnect as the fake UCS counters report it.
type FIInfo struct {
	Domain, Side, PC string // PC: its SAN port-channel id ("10")
	Switch, MDSPC    string // the MDS switch and F port-channel its uplinks land on
	Ports            []FIPort
	Faults           []FIFault
	mdsPC            int // index of the MDS port-channel in e.Ports
}

// FIPort is one FC uplink of an FI.
type FIPort struct {
	Port string
	Down bool
	Util float64 // 0..1 of 32G, busier direction
	Errs float64 // CRC errors per hour
	mds  int     // index of its MDS member port in e.Ports
}

// FIFault is one open UCS fault on an FI port.
type FIFault struct{ Port, Code, Severity, Descr string }

const fiUplinkGbps = 32

// fiUplinkWWPN is the pWWN of an FI uplink (Cisco OUI 00:2a:6a).
func fiUplinkWWPN(domN, side, port int) string {
	return fmt.Sprintf("20:%02x:00:2a:6a:%02x:%02x:%02x", port, domN, 0xa+side, port)
}

// fiDomain fills one domain's UCS side (speeds, port-channel, uplink
// pWWNs) and MDS side (an F port-channel per FI with 8 members, the uplinks
// logged in on it). Runs when the domain is made, before its hosts log in:
// in NPV a vHBA has no MDS port of its own, its FDISC comes in on the FI's F
// port-channel (as internal/sim/servers.go does). It returns the MDS
// port-channel per side (index into e.Ports) for the hosts' logins.
func (e *Estate) fiDomain(dom string, inv *ucs.Inventory, swNames [2][]string, nextPort func(sw string) string, loginOn func(sw, port, wwpn string, vsan int)) {
	inv.Circuits = true
	k := domNum(dom) // ucs-dc8: port-channel108 on the MDS
	pcOf := map[string]string{"A": "10", "B": "20"}
	for f, side := range []string{"A", "B"} {
		sw := e.fiSwitch(swNames[f], dom) // where its vHBAs log in too
		mi := e.fab[sw]
		vsan := 10 + 10*f
		pcName := fmt.Sprintf("port-channel%d", 100+k)
		fi := FIInfo{Domain: dom, Side: side, PC: pcOf[side], Switch: sw, MDSPC: pcName}
		ch := mds.PortChannel{Name: pcName}
		mi.Ports = append(mi.Ports, mds.Port{Name: pcName, VSAN: vsan, State: "up", Mode: "F", Speed: fmt.Sprintf("%dG", 8*fiUplinkGbps)})
		e.Ports = append(e.Ports, PortInfo{Switch: sw, Fabric: mi.Fabric, Port: pcName})
		fi.mdsPC = len(e.Ports) - 1
		if analyticsSwitch(sw) { // SAN Analytics on the F port-channel the hosts' flows cross
			mi.AnalyticsPorts = append(mi.AnalyticsPorts, pcName)
		}
		for i := range inv.Uplinks {
			u := &inv.Uplinks[i]
			if u.FI != side {
				continue
			}
			var pn int
			fmt.Sscanf(u.Port, "1/%d", &pn)
			u.Speed, u.MaxSpeed, u.Xcvr = fiUplinkGbps, fiUplinkGbps, "sfp"
			u.WWPN = fiUplinkWWPN(k, f, pn)
			mp := nextPort(sw)
			mi.Ports = append(mi.Ports, mds.Port{Name: mp, VSAN: vsan, State: "up", Mode: "F", Speed: fmt.Sprintf("%dG", fiUplinkGbps)})
			ch.Members = append(ch.Members, mds.PCMember{Port: mp, State: "up"})
			e.Ports = append(e.Ports, PortInfo{Switch: sw, Fabric: mi.Fabric, Port: mp})
			loginOn(sw, pcName, u.WWPN, vsan) // NPV: the uplink's NP port logs in on the F port-channel
			fi.Ports = append(fi.Ports, FIPort{Port: u.Port, mds: len(e.Ports) - 1})
		}
		mi.PortChannels = append(mi.PortChannels, ch)
		inv.PortChannels = append(inv.PortChannels, ucs.PortChannel{FI: side, ID: pcOf[side], Name: "san-pc-" + strings.ToLower(side),
			State: "up", Speed: fiUplinkGbps * len(fi.Ports)})
		e.FIs = append(e.FIs, fi)
	}
}

// fiPinned pins every vHBA to its FI's port-channel (after the hosts are made).
func fiPinned(doms map[string]*ucs.Inventory) {
	pcOf := map[string]string{"A": "10", "B": "20"}
	for _, inv := range doms {
		for i := range inv.VHBAs {
			inv.VHBAs[i].Pinned = "pc-" + pcOf[inv.VHBAs[i].FI]
		}
	}
}

// domNum is a domain's number (ucs-dc8: 8, its MDS port-channel108).
func domNum(dom string) int {
	k := 0
	fmt.Sscanf(dom, "ucs-dc%d", &k)
	return k
}

// fiAt is the FI of a domain's side ("A", "B"); nil when there is none.
func (e *Estate) fiAt(dom, side string) *FIInfo {
	for i := range e.FIs {
		if e.FIs[i].Domain == dom && e.FIs[i].Side == side {
			return &e.FIs[i]
		}
	}
	return nil
}

// fiOfPort is the FI whose MDS port-channel is e.Ports[pi] (nil: none).
func (e *Estate) fiOfPort(pi int) *FIInfo {
	for i := range e.FIs {
		if e.FIs[i].mdsPC == pi {
			return &e.FIs[i]
		}
	}
	return nil
}

// pcMembers are the MDS member ports (indexes into e.Ports) of the F
// port-channel at e.Ports[pi]; nil when it is no FI port-channel. A fault
// "on the host's switch port" lands on these in NPV: every host of the FI
// shares them.
func (e *Estate) pcMembers(pi int) []int {
	fi := e.fiOfPort(pi)
	if fi == nil {
		return nil
	}
	out := make([]int, 0, len(fi.Ports))
	for _, p := range fi.Ports {
		out = append(out, p.mds)
	}
	return out
}

// onMembers plants a fault on the F port-channel at e.Ports[pi]: on every
// member (all) or on the first, with the FI uplink at its other end; then
// the port-channel's own numbers follow its members (pcAggregate). A port
// that is no FI port-channel takes the fault itself.
func (e *Estate) onMembers(pi int, all bool, f func(m *PortInfo, u *FIPort)) {
	fi := e.fiOfPort(pi)
	if fi == nil {
		f(&e.Ports[pi], nil)
		return
	}
	for j := range fi.Ports {
		f(&e.Ports[fi.Ports[j].mds], &fi.Ports[j])
		if !all {
			break
		}
	}
	e.pcAggregate(fi)
}

// pcAggregate sets an FI's MDS port-channel from its members, as NX-OS
// counts a port-channel: errors and credit losses summed, the wait and busy
// shares averaged over the members that are up. A member that flaps does
// not take the port-channel down: its flaps stay on the member.
func (e *Estate) pcAggregate(fi *FIInfo) {
	pc := &e.Ports[fi.mdsPC]
	var util, tx, rx float64
	pc.CRC, pc.CreditLoss = 0, 0
	n := 0
	for _, p := range fi.Ports {
		m := e.Ports[p.mds]
		pc.CRC += m.CRC
		pc.CreditLoss += m.CreditLoss
		if m.Down {
			continue
		}
		n++
		util += m.Util
		tx += m.TxWait
		rx += m.RxWait
	}
	if n > 0 {
		pc.Util, pc.TxWait, pc.RxWait = util/float64(n), tx/float64(n), rx/float64(n)
	}
}

// portQuiet: the port (an F port-channel: with its members) at pi and its members carry no fault and
// no heavy load (a picker's test for a host's switch-side hop).
func (e *Estate) portQuiet(pi int) bool {
	q := func(p PortInfo) bool {
		return p.Util < 0.7 && p.CRC == 0 && p.TxWait == 0 && p.RxWait == 0 && p.CreditLoss == 0 && p.Flaps == 0 && !p.Down &&
			p.CRCRise == 0 && p.RxDrop == 0 && p.RxSlope == 0 && p.Surge == 0 && !p.Daily
	}
	if !q(e.Ports[pi]) {
		return false
	}
	for _, m := range e.pcMembers(pi) {
		if !q(e.Ports[m]) {
			return false
		}
	}
	if fi := e.fiOfPort(pi); fi != nil && (len(fi.Faults) > 0 || fi.up() < len(fi.Ports)) {
		return false
	}
	return true
}

// fiCases sets every FI's load and plants the FI diagnosis cases. Runs
// after hotspots (the other cases and slow VMs are known, and the random
// port loads are set).
func (e *Estate) fiCases(portOf map[string]int) {
	if len(e.FIs) == 0 {
		return
	}
	// Domains no case touches: no scenario VM, and no host with a VM slow
	// for a reason outside its array (its FI step would take the verdict).
	gHot := map[string]bool{}
	for _, g := range e.Groups {
		if g.Hot > 0 || g.Pattern != "" || g.IOLimit > 0 {
			gHot[g.Array+"/"+g.Name] = true
		}
	}
	busy := map[string]bool{}
	for _, v := range e.VMs {
		if (v.Hot > 0 || v.OIO > 0 || v.Ready > 0) && !gHot[v.Array+"/"+v.Group] {
			busy[v.VC+"/"+v.Host] = true
		}
	}
	for _, sc := range e.Scenarios {
		for _, v := range e.VMs {
			if v.Name == sc.VM && v.VC == sc.VC {
				busy[v.VC+"/"+v.Host] = true
			}
		}
	}
	for _, c := range e.LogCases {
		busy[c.VC+"/"+c.Host] = true
	}
	for _, h := range e.mpPlanted {
		busy[h] = true
	}
	var free []string
	for _, dom := range sortedKeys(e.fiHosts) {
		ok := dom != e.faultHostDom() // its domain holds the permanent port faults (permanent.go)
		for _, h := range e.fiHosts[dom] {
			if busy[h] {
				ok = false
				break
			}
		}
		if ok {
			free = append(free, dom)
		}
	}
	// From the last domain back: the other cases pick from the first VMs.
	sort.Sort(sort.Reverse(sort.StringSlice(free)))
	exp := map[string]*kuparashit.Export{}
	for _, x := range e.Exports {
		exp[x.VC] = x
	}
	targets := map[string][]string{} // host WWPN -> the array ports it is zoned to
	for _, inv := range e.Inputs.Fabric {
		for _, z := range inv.Zones {
			if len(z.Members) > 1 {
				targets[z.Members[0]] = append(targets[z.Members[0]], z.Members[1:]...)
			}
		}
	}
	quiet := e.portQuiet
	vmsOn := map[string][]int{}
	for i, v := range e.VMs {
		vmsOn[v.VC+"/"+v.Host] = append(vmsOn[v.VC+"/"+v.Host], i)
	}
	// pickIn finds a general-purpose VM in the domain whose HBAs are logged
	// in and zoned on quiet ports, on a normal array (it keeps its name).
	pickIn := func(dom, code, story string) *VMInfo {
		for _, h := range e.fiHosts[dom] {
			vc, host, _ := strings.Cut(h, "/")
			if host == faultHost || host == unzonedHost || exp[vc] == nil {
				continue
			}
			ok := true
			for _, w := range exp[vc].ESX[host].PWWNs {
				pi, in := portOf[w]
				if !in || len(targets[w]) == 0 || !quiet(pi) {
					ok = false
					break
				}
				for _, t := range targets[w] {
					if ti, in := portOf[t]; in && !quiet(ti) {
						ok = false
					}
				}
			}
			if !ok {
				continue
			}
			for _, i := range vmsOn[h] {
				v := &e.VMs[i]
				if !candidate(v.Name) || v.RDMs > 0 || v.Hot > 0 || v.Array == "" || v.Array == e.Arrays[0] || gHot[v.Array+"/"+v.Group] {
					continue
				}
				e.Scenarios = append(e.Scenarios, Scenario{VC: v.VC, VM: v.Name, Cause: code, Story: story, Key: code})
				// Every VM on the host is slow: its I/O shares the FI's uplinks.
				for _, j := range vmsOn[h] {
					e.VMs[j].Hot = 5.5 + 2*frac(e.VMs[j].Name+"fi")
				}
				return v
			}
		}
		return nil
	}
	fiOf := func(dom, side string) *FIInfo {
		for i := range e.FIs {
			if e.FIs[i].Domain == dom && e.FIs[i].Side == side {
				return &e.FIs[i]
			}
		}
		return nil
	}
	cases := []struct {
		code, story, side string
		plant             func(fi *FIInfo)
	}{
		{"fi-uplink-down", "FI port-channel runs on 6 of 8 uplinks (two down, a UCS fault); the 6 left are busy", "B", func(fi *FIInfo) {
			for j := range fi.Ports {
				fi.Ports[j].Util = 0.82
			}
			for _, j := range []int{2, 3} {
				fi.Ports[j].Down, fi.Ports[j].Util = true, 0
			}
			fi.Faults = append(fi.Faults, FIFault{Port: fi.Ports[2].Port, Code: "F0276", Severity: "major",
				Descr: fmt.Sprintf("FC uplink port %s on fabric interconnect %s oper state: link-down, reason: SFP not present or link failure", fi.Ports[2].Port, fi.Side)})
		}},
		{"fi-uplink-busy", "FI uplinks near line rate (92%): too many vHBAs pinned to one port-channel", "A", func(fi *FIInfo) {
			for j := range fi.Ports {
				fi.Ports[j].Util = 0.92 + 0.02*frac(fi.Ports[j].Port)
			}
		}},
		{"fi-port-errors", "CRC errors on one FI uplink (bad SFP or cable)", "B", func(fi *FIInfo) {
			fi.Ports[4].Errs = 420
		}},
		{"fi-fault", "A major UCS fault on an FI uplink; counters clean", "A", func(fi *FIInfo) {
			fi.Faults = append(fi.Faults, FIFault{Port: fi.Ports[5].Port, Code: "F0844", Severity: "major",
				Descr: fmt.Sprintf("FC uplink port %s on fabric interconnect %s: transceiver Rx power low, link degraded", fi.Ports[5].Port, fi.Side)})
		}},
		// One member of the port-channel carries the load (diagnose_hostfab.go).
		{"fi-pc-imbalance", "One member of the FI's port-channel far busier than the other seven", "B", func(fi *FIInfo) {
			for j := range fi.Ports {
				fi.Ports[j].Util = 0.1
			}
			fi.Ports[0].Util = 0.78 // about 78 % at any hour on both ends (portUtil): past the port limit, under "uplinks busy"; the other seven at 10 %
		}},
	}
	for _, c := range cases {
		for k, dom := range free {
			if dom == "" {
				continue
			}
			fi := fiOf(dom, c.side)
			if fi == nil || pickIn(dom, c.code, c.story) == nil {
				continue
			}
			free[k] = ""
			c.plant(fi)
			e.fiSync(fi)
			break
		}
	}
	// The downed uplinks: down in UCS and on the MDS.
	for _, inv := range e.Inputs.UCS {
		for i := range inv.Uplinks {
			u := &inv.Uplinks[i]
			if fi := fiOf(inv.Domain, u.FI); fi != nil {
				for _, p := range fi.Ports {
					if p.Port == u.Port && p.Down {
						u.State, u.Speed = "down", 0
					}
				}
			}
		}
		for i := range inv.PortChannels {
			pc := &inv.PortChannels[i]
			if fi := fiOf(inv.Domain, pc.FI); fi != nil {
				pc.Speed = fiUplinkGbps * fi.up()
			}
		}
	}
	for _, fi := range e.FIs {
		mi := e.fab[fi.Switch]
		for _, p := range fi.Ports {
			if !p.Down {
				continue
			}
			// A down uplink has no login on the MDS.
			var wwpn string
			for _, inv := range e.Inputs.UCS {
				for _, u := range inv.Uplinks {
					if inv.Domain == fi.Domain && u.FI == fi.Side && u.Port == p.Port {
						wwpn = u.WWPN
					}
				}
			}
			kept := mi.Logins[:0]
			for _, l := range mi.Logins {
				if l.WWPN != wwpn {
					kept = append(kept, l)
				}
			}
			mi.Logins = kept
			name := e.Ports[p.mds].Port
			for i := range mi.Ports {
				if mi.Ports[i].Name == name {
					mi.Ports[i].State = "down"
				}
			}
			for i := range mi.PortChannels {
				for j := range mi.PortChannels[i].Members {
					if mi.PortChannels[i].Members[j].Port == name {
						mi.PortChannels[i].Members[j].State = "down"
					}
				}
			}
			// The channel's speed is its members that are up (NX-OS: 6 x 32G = 192G).
			for i := range mi.Ports {
				if mi.Ports[i].Name == fi.MDSPC {
					mi.Ports[i].Speed = fmt.Sprintf("%dG", fiUplinkGbps*fi.up())
				}
			}
		}
	}
}

// fiNormal sets every FI's normal load: every uplink 15-45 % of 32G, its
// MDS member the same, the MDS port-channel their average. Runs before the
// cases plant faults on the members (hotspots).
func (e *Estate) fiNormal() {
	for i := range e.FIs {
		fi := &e.FIs[i]
		for j := range fi.Ports {
			fi.Ports[j].Util = 0.15 + 0.3*frac(fi.Domain+fi.Side+"fiu")
		}
		e.fiSync(fi)
	}
}

func (fi *FIInfo) up() int {
	n := 0
	for _, p := range fi.Ports {
		if !p.Down {
			n++
		}
	}
	return n
}

// fiSync copies an FI's uplink loads to the MDS end: each member port as
// its uplink, the port-channel the average over its members.
func (e *Estate) fiSync(fi *FIInfo) {
	for _, p := range fi.Ports {
		m := &e.Ports[p.mds]
		m.Util, m.Down = p.Util, p.Down
	}
	e.pcAggregate(fi)
}

// ucsSeries answers the fake UCS metrics (internal/sources/ucs live.go):
// port counters per uplink and port-channel, faults, states and speeds.
// "sanset_ucs_fc_port_" is the error counters asked together
// ({__name__=~"sanset_ucs_fc_port_(crc_errors|...)_total"}, api fiErrInc).
func (m *Metrics) ucsSeries(name, q string) ([]gen, bool) {
	if !strings.HasPrefix(name, "sanset_ucs_") {
		return nil, false
	}
	e := m.E
	var out []gen
	c := func(v float64) func(float64) float64 { return func(float64) float64 { return v } }
	switch name {
	case "sanset_ucs_stats_available":
		return []gen{{labels: map[string]string{"instance": "ucs-central"}, f: c(1)}}, true
	case "sanset_ucs_fault":
		for _, fi := range e.FIs {
			for _, f := range fi.Faults {
				out = append(out, gen{labels: map[string]string{"instance": fi.Domain, "fi": fi.Side, "port": f.Port, "code": f.Code, "severity": f.Severity, "descr": f.Descr}, f: c(1)})
			}
		}
		return out, true
	case "sanset_ucs_vhbas_pinned":
		for _, inv := range e.Inputs.UCS {
			n := map[[2]string]float64{}
			for _, v := range inv.VHBAs {
				n[[2]string{v.FI, v.Pinned}]++
			}
			for k, v := range n {
				out = append(out, gen{labels: map[string]string{"instance": inv.Domain, "fi": k[0], "pinned": k[1]}, f: c(v)})
			}
		}
		return out, true
	case "sanset_ucs_san_pc_up", "sanset_ucs_san_pc_speed_gbps":
		for _, fi := range e.FIs {
			v := b(fi.up() > 0)
			if name == "sanset_ucs_san_pc_speed_gbps" {
				v = float64(fiUplinkGbps * fi.up())
			}
			out = append(out, gen{labels: map[string]string{"instance": fi.Domain, "fi": fi.Side, "pc": fi.PC}, f: c(v)})
		}
		return out, true
	}
	rate := strings.Contains(q, "rate(")
	for _, fi := range e.FIs {
		fi := fi
		var pcBytes []func(float64) float64
		for _, p := range fi.Ports {
			p := p
			l := map[string]string{"instance": fi.Domain, "fi": fi.Side, "port": p.Port}
			bytes := func(t float64) float64 { // the busier direction, bytes per second
				if p.Down {
					return 0
				}
				// The same link as its MDS member: the same load at every hour
				// (growth, surges and the daily backup included).
				return portUtil(e.Ports[p.mds], t, m) * fiUplinkGbps * 1e8 // 32G FC carries 3.2 GB/s, as the MDS end counts it
			}
			pcBytes = append(pcBytes, bytes)
			switch name {
			case "sanset_ucs_fc_uplink_up":
				l["pc"] = fi.PC
				out = append(out, gen{labels: l, f: c(b(!p.Down))})
			case "sanset_ucs_fc_uplink_speed_gbps":
				if !p.Down {
					l["pc"] = fi.PC
					out = append(out, gen{labels: l, f: c(fiUplinkGbps)})
				}
			case "sanset_ucs_fc_port_", "sanset_ucs_fc_port_crc_errors_total":
				out = append(out, gen{labels: l, counter: true, f: func(t float64) float64 {
					if t < 0 {
						return 0
					}
					return p.Errs / 3600
				}})
			case "sanset_ucs_fc_port_rx_discards_total", "sanset_ucs_fc_port_tx_discards_total", "sanset_ucs_fc_port_link_failures_total",
				"sanset_ucs_fc_port_signal_losses_total", "sanset_ucs_fc_port_sync_losses_total", "sanset_ucs_fc_port_rx_errors_total", "sanset_ucs_fc_port_tx_errors_total":
				out = append(out, gen{labels: l, counter: true, f: c(0)})
			case "sanset_ucs_fc_port_rx_bytes_total", "sanset_ucs_fc_port_tx_bytes_total", "sanset_ucs_fc_port_rx_frames_total", "sanset_ucs_fc_port_tx_frames_total":
				out = append(out, gen{labels: l, counter: !rate, f: ucsDir(name, bytes)})
			}
		}
		if strings.HasSuffix(name, "_bytes_total") || strings.HasSuffix(name, "_frames_total") {
			sum := func(t float64) float64 {
				s := 0.0
				for _, f := range pcBytes {
					s += f(t)
				}
				return s
			}
			out = append(out, gen{labels: map[string]string{"instance": fi.Domain, "fi": fi.Side, "port": "pc-" + fi.PC}, counter: !rate, f: ucsDir(name, sum)})
		}
	}
	return out, true
}

// ucsDir turns the busier direction's bytes per second into one counter's
// rate: receive (from the MDS: reads) is the busier, transmit 70 % of it;
// frames of 2 KB.
func ucsDir(name string, bytes func(float64) float64) func(float64) float64 {
	k := 1.0
	if strings.Contains(name, "_tx_") {
		k = 0.7
	}
	if strings.HasSuffix(name, "_frames_total") {
		k /= 2048
	}
	return func(t float64) float64 { return k * bytes(t) }
}
