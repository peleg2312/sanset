package demo

import (
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// NPV-correct logins (docs/demo.md "NPV"): the UCS FIs run in NPV mode, so a
// server vHBA logs in (FDISC) on the FI's F port-channel on the MDS, next to
// the FI's own uplink logins, not on a physical MDS port of its own. The
// demo does this for one UCS domain at maof (e.npvDom), picked after the
// other cases among the domains none of them touches, so they stay as they
// were; the others still give each vHBA a port of its own (the cases built
// on host ports need one).
// One vHBA behind that domain's FI-A port-channel is a slow drainer: the
// port-channel shows slow-drain TxWait at low load, and SAN Analytics shows
// that vHBA with a long exchange completion time, many I/Os held open and
// aborts while it moves little data; the heaviest talker is another host.

// NPVCase is the planted slow drainer.
type NPVCase struct {
	Domain, Switch, PortChannel string
	VC, Host, WWPN              string // the slow-drain vHBA
}

// npvDrainCase makes one quiet maof domain NPV-correct (npvRehome) and
// plants the slow drainer behind its FI-A port-channel.
func (e *Estate) npvDrainCase(portOf map[string]int) {
	if !e.npvRehome(portOf) {
		return
	}
	fi := e.npvFI("A")
	if fi == nil {
		return
	}
	host := map[string]string{} // wwpn -> vc/host
	for _, x := range e.Exports {
		for name, h := range x.ESX {
			for _, w := range h.PWWNs {
				host[w] = x.VC + "/" + name
			}
		}
	}
	fcidOf := map[string]string{}
	for _, l := range e.fab[fi.Switch].Logins {
		if l.Port == fi.MDSPC {
			fcidOf[l.FCID] = l.WWPN
		}
	}
	// The slow vHBA: the third host behind the port-channel with flows.
	var pick string
	seen := map[string]bool{}
	for _, f := range e.Flows {
		if f.Switch != fi.Switch || f.Port != fi.MDSPC || seen[f.Init] {
			continue
		}
		seen[f.Init] = true
		if h := host[fcidOf[f.Init]]; h != "" && len(seen) == 3 {
			pick = f.Init
			break
		}
	}
	if pick == "" {
		return
	}
	heavy := ""
	for i := range e.Flows {
		f := &e.Flows[i]
		if f.Switch != fi.Switch || f.Port != fi.MDSPC {
			continue
		}
		switch {
		case f.Init == pick:
			f.Drain, f.IOPS = true, 60
		case heavy == "" || f.Init == heavy:
			heavy, f.IOPS = f.Init, 4000 // the heaviest talker, normal ECT: not the culprit
		}
	}
	vc, h, _ := strings.Cut(host[fcidOf[pick]], "/")
	e.NPVCase = NPVCase{Domain: e.npvDom, Switch: fi.Switch, PortChannel: fi.MDSPC, VC: vc, Host: h, WWPN: fcidOf[pick]}
	// The F port-channel waits on credits at low load: slow drain, not a full link.
	p := &e.Ports[fi.mdsPC]
	p.Util, p.TxWait = 0.28, 0.14
}

// npvRehome picks the NPV domain and moves its vHBAs' logins from their own
// MDS ports onto their FI's F port-channel (the ports go away, the flows
// follow). The domain: at maof, on SAN Analytics switches, no case on its
// FIs, the most hosts with no case and no slow VM (only those move: a host a
// case uses keeps its own port). False: none qualifies.
func (e *Estate) npvRehome(portOf map[string]int) bool {
	busy := map[string]bool{} // vc/host
	for _, v := range e.VMs {
		if v.Hot > 0 || v.OIO > 0 || v.Ready > 0 || v.RDMs > 0 && v.Hot > 0 || strings.HasPrefix(v.Name, "app-") {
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
	for h := range e.HostFab {
		busy[h] = true
	}
	exp := map[string][]string{} // vc/host -> wwpns
	for _, x := range e.Exports {
		for name, h := range x.ESX {
			exp[x.VC+"/"+name] = h.PWWNs
		}
	}
	quietFlows := map[string]bool{} // FCID -> every flow clean
	for _, f := range e.Flows {
		if _, ok := quietFlows[f.Init]; !ok {
			quietFlows[f.Init] = true
		}
		if f.PathMs > 0 || f.FabricMs > 0 || f.Hot > 0 {
			quietFlows[f.Init] = false
		}
	}
	fcid := map[string]string{} // wwpn -> FCID
	for _, inv := range e.Inputs.Fabric {
		for _, l := range inv.Logins {
			fcid[l.WWPN] = l.FCID
		}
	}
	fiOK := func(dom string) bool {
		n := 0
		for _, fi := range e.FIs {
			if fi.Domain != dom {
				continue
			}
			n++
			if len(fi.Faults) > 0 || !analyticsSwitch(fi.Switch) {
				return false
			}
			for _, p := range fi.Ports {
				if p.Down || p.Errs > 0 || p.Util >= 0.6 {
					return false
				}
			}
		}
		return n == 2
	}
	clean := func(h string) bool {
		_, name, _ := strings.Cut(h, "/")
		if busy[h] || name == faultHost || name == unzonedHost || len(exp[h]) == 0 {
			return false
		}
		for _, w := range exp[h] {
			pi, in := portOf[w]
			if !in {
				return false
			}
			p := e.Ports[pi]
			if p.Util >= 0.7 || p.TxWait > 0 || p.RxWait > 0 || p.CRC > 0 || p.CreditLoss > 0 || p.Flaps > 0 || p.Down || p.Surge > 0 || p.Daily ||
				p.RxSlope != 0 || p.TxSlope != 0 || p.TempSlope != 0 || p.CRCRise > 0 || p.RxDrop > 0 || p.BadSince > 0 || fcid[w] != "" && !quietFlows[fcid[w]] {
				return false
			}
		}
		return true
	}
	doms := make([]string, 0, len(e.fiHosts))
	for d := range e.fiHosts {
		doms = append(doms, d)
	}
	sort.Strings(doms)
	best := 0
	for _, dom := range doms {
		if e.fiSite[dom] != 0 || !fiOK(dom) {
			continue
		}
		n := 0
		for _, h := range e.fiHosts[dom] {
			if clean(h) {
				n++
			}
		}
		if n >= 4 && n > best {
			best, e.npvDom = n, dom
		}
	}
	if e.npvDom == "" {
		return false
	}
	for _, h := range e.fiHosts[e.npvDom] {
		if !clean(h) {
			continue // a host a case or a slow group uses keeps its own port (demo shortcut, docs/demo.md)
		}
		for _, w := range exp[h] {
			pi := portOf[w]
			old := e.Ports[pi]
			inv := e.fab[old.Switch]
			var fi *FIInfo
			for i := range e.FIs {
				if e.FIs[i].Domain == e.npvDom && e.FIs[i].Switch == old.Switch {
					fi = &e.FIs[i]
				}
			}
			if fi == nil || inv == nil {
				continue
			}
			for i := range inv.Logins {
				if inv.Logins[i].WWPN == w && inv.Logins[i].Port == old.Port {
					inv.Logins[i].Port = fi.MDSPC
				}
			}
			inv.Ports = slices.DeleteFunc(inv.Ports, func(p mds.Port) bool { return p.Name == old.Port })
			inv.AnalyticsPorts = slices.DeleteFunc(inv.AnalyticsPorts, func(p string) bool { return p == old.Port })
			if analyticsSwitch(inv.Switch) && !slices.Contains(inv.AnalyticsPorts, fi.MDSPC) {
				inv.AnalyticsPorts = append(inv.AnalyticsPorts, fi.MDSPC)
			}
			for i := range e.Flows {
				if f := &e.Flows[i]; f.Switch == old.Switch && f.Port == old.Port {
					f.Port = fi.MDSPC
				}
			}
			// The port is gone: no load, no host on it.
			p := &e.Ports[pi]
			p.Util, p.Grow, p.HostPort, p.RxDBm = 0, 0, false, 0
			delete(portOf, w)
		}
	}
	return true
}
