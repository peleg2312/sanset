package demo

import (
	"strings"
)

// The slow drainer behind an FI uplink (docs/demo.md "NPV logins", "Slow
// drainer behind an FI"). Every vHBA logs in (FDISC) on its FI's F
// port-channel (fiDomain), so the switch counters of that port-channel
// cannot say which host behind it holds the credits. One UCS domain's FI-A
// port-channel waits on credits (TxWait on every member) at normal load,
// and SAN Analytics shows one vHBA behind it with a long exchange
// completion time, many I/Os held open and aborts while it moves little
// data; a heavier host on the same link has a normal ECT.
//
// The domain is picked last, after every case, the permanent faults and the
// slow HBA: at maof, FI-A on a SAN Analytics switch, no case VM, no slow VM,
// no fault on either FI or its port-channel (caseDoms), not the fault host's,
// not the slow-HBA host's and not a game-day home (gameHomeDoms). Its
// port-channel fault then puts the domain's VMs in Unfit like any FI fault,
// so no game runs there. No such domain (a small estate): no case.

// NPVCase is the planted slow drainer.
type NPVCase struct {
	Domain, Switch, PortChannel string
	VC, Host, WWPN              string // the slow-drain vHBA
}

// npvDrainCase plants the slow drainer (above); e.npvDom is its domain.
func (e *Estate) npvDrainCase() {
	if len(e.FIs) == 0 {
		return
	}
	caseDom, hostDom := e.caseDoms()
	caseDom[e.faultHostDom()] = true
	caseDom[hostDom[e.SlowHBAHost()]] = true
	gameHome := e.gameHomeDoms(func(v *VMInfo) string { return hostDom[v.VC+"/"+v.Host] })
	hostOf := map[string]string{} // wwpn -> vc/host
	for _, x := range e.Exports {
		for name, h := range x.ESX {
			for _, w := range h.PWWNs {
				hostOf[w] = x.VC + "/" + name
			}
		}
	}
	load := map[string]float64{} // vc/host -> its VMs' IOPS
	for _, v := range e.VMs {
		load[v.VC+"/"+v.Host] += v.IOPS
	}
	for _, dom := range sortedKeys(e.fiHosts) {
		fi := e.fiAt(dom, "A")
		if fi == nil || e.fiSite[dom] != 0 || caseDom[dom] || gameHome[dom] || !analyticsSwitch(fi.Switch) {
			continue
		}
		wwpnOf := map[string]string{} // FCID -> wwpn, logged in on the port-channel
		for _, l := range e.fab[fi.Switch].Logins {
			if l.Port == fi.MDSPC {
				wwpnOf[l.FCID] = l.WWPN
			}
		}
		// The hosts with flows on the port-channel: the lightest is the
		// slow drainer, the heaviest stays a normal talker.
		var inits []string
		seen := map[string]bool{}
		for _, f := range e.Flows {
			if f.Switch == fi.Switch && f.Port == fi.MDSPC && !seen[f.Init] && hostOf[wwpnOf[f.Init]] != "" {
				seen[f.Init] = true
				inits = append(inits, f.Init)
			}
		}
		if len(inits) < 3 {
			continue
		}
		light, heavy := inits[0], inits[0]
		for _, id := range inits[1:] {
			l := load[hostOf[wwpnOf[id]]]
			if l < load[hostOf[wwpnOf[light]]] {
				light = id
			}
			if l > load[hostOf[wwpnOf[heavy]]] {
				heavy = id
			}
		}
		if light == heavy || hostOf[wwpnOf[light]] == hostOf[wwpnOf[heavy]] {
			continue
		}
		for i := range e.Flows {
			if f := &e.Flows[i]; f.Switch == fi.Switch && f.Port == fi.MDSPC && f.Init == light {
				f.Drain = true
			}
		}
		// Waits on credits at its normal load: slow drain, not a full link.
		e.onMembers(fi.mdsPC, true, func(m *PortInfo, _ *FIPort) { m.TxWait = 0.14 })
		vc, h, _ := strings.Cut(hostOf[wwpnOf[light]], "/")
		e.npvDom = dom
		e.NPVCase = NPVCase{Domain: dom, Switch: fi.Switch, PortChannel: fi.MDSPC, VC: vc, Host: h, WWPN: wwpnOf[light]}
		return
	}
}
