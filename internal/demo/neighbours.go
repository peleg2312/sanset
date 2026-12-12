package demo

import (
	"sort"
	"strings"
)

// islCase makes one busy ISL for the noisy-neighbours page. The site has no
// ISLs: every zone keeps the host and the array port on one switch. The demo
// keeps one ISL pair for this case alone (e.islPair: mds-b-01 and mds-b-02,
// docs/demo.md), and zones three hosts on the first switch to their array's
// fabric B ports on the second, so their traffic crosses it. port-channel2
// runs near line rate, one of the three hosts grew 4x and the VMs of the
// other two slowed. Only hosts no other case uses are picked.
func (e *Estate) islCase(portOf map[string]int) {
	sw, far := e.islPair[0], e.islPair[1]
	if sw == "" || e.fab[sw] == nil || e.fab[far] == nil {
		return
	}
	at := map[string]string{}   // wwpn -> switch it logs in on
	fcid := map[string]string{} // wwpn -> FCID
	for _, inv := range e.Inputs.Fabric {
		for _, l := range inv.Logins {
			at[l.WWPN], fcid[l.WWPN] = inv.Switch, l.FCID
		}
	}
	// The PowerMax ports of each array that log in on the far switch.
	arrayOf := map[string]string{}    // array port wwpn -> array
	farPorts := map[string][]string{} // array -> its port wwpns on the far switch
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, p := range a.Ports {
				arrayOf[p.WWPN] = a.Array
				if at[p.WWPN] == far {
					farPorts[a.Array] = append(farPorts[a.Array], p.WWPN)
				}
			}
		}
	}
	busy := map[string]bool{} // hosts with a case or a slow VM
	for _, v := range e.VMs {
		if v.Hot > 0 || v.OIO > 0 || v.Ready > 0 {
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
	// Hosts whose fabric B HBAs log in on sw and whose zones there reach a
	// PowerMax array with ports on the far switch.
	type hba struct{ wwpn, port string }
	cand := map[string][]hba{}
	for _, x := range e.Exports {
		for _, name := range sortedKeys(x.ESX) {
			h := x.VC + "/" + name
			if busy[h] || name == faultHost || name == unzonedHost {
				continue
			}
			for _, w := range x.ESX[name].PWWNs {
				if at[w] == sw {
					pi, ok := portOf[w]
					if !ok {
						continue
					}
					cand[h] = append(cand[h], hba{w, e.Ports[pi].Port})
				}
			}
		}
	}
	inv := e.fab[sw]
	zoneOf := map[string][]int{} // host wwpn -> its zones on sw
	for i, z := range inv.Zones {
		if len(z.Members) > 1 {
			zoneOf[z.Members[0]] = append(zoneOf[z.Members[0]], i)
		}
	}
	arrayZoned := func(w string) string {
		zs := zoneOf[w]
		if len(zs) != 1 {
			return ""
		}
		a := arrayOf[inv.Zones[zs[0]].Members[1]]
		if len(farPorts[a]) == 0 {
			return ""
		}
		return a
	}
	var hosts []string
	for _, h := range sortedKeys(cand) {
		ok := len(cand[h]) > 0
		for _, b := range cand[h] {
			ok = ok && arrayZoned(b.wwpn) != ""
		}
		if ok {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) < 3 {
		return
	}
	sort.SliceStable(hosts, func(i, j int) bool { return h32(hosts[i]+"isl") < h32(hosts[j]+"isl") })
	// NPV: a host's switch-side port is its FI's F port-channel, shared by
	// its UCS domain. The three hosts come from three domains, so the
	// greedy host's growth shows on a port-channel of its own; the greedy
	// one's domain holds no case or slow VM (its port-channel grows). A
	// small estate (the browser demo's 420 hosts) may have only two domains
	// on the switch: the two slowed hosts then share one, never the greedy
	// host's.
	domOf, domBusy := map[string]string{}, map[string]bool{}
	for _, x := range e.Exports {
		for name, h := range x.ESX {
			domOf[x.VC+"/"+name] = h.FI
			if busy[x.VC+"/"+name] {
				domBusy[h.FI] = true
			}
		}
	}
	pick := func(shareSlowed bool) []string {
		var pickd []string
		seen := map[string]bool{}
		for _, h := range hosts {
			d := domOf[h]
			switch {
			case len(pickd) == 0 && domBusy[d], // the greedy host: a quiet domain
				len(pickd) > 0 && d == domOf[pickd[0]], // never the greedy host's domain
				seen[d] && !shareSlowed:
				continue
			}
			seen[d] = true
			pickd = append(pickd, h)
			if len(pickd) == 3 {
				break
			}
		}
		return pickd
	}
	pickd := pick(false)
	if len(pickd) < 3 {
		pickd = pick(true)
	}
	if len(pickd) < 3 {
		return
	}
	hosts = pickd
	// Rezone: the far switch's ports of the same array, and the flows follow.
	for _, h := range hosts {
		for _, b := range cand[h] {
			zi := zoneOf[b.wwpn][0]
			a := arrayZoned(b.wwpn)
			tg := farPorts[a]
			if len(tg) > 2 {
				tg = tg[:2]
			}
			inv.Zones[zi].Members = append([]string{b.wwpn}, tg...)
			var tmpl *FlowInfo
			kept := e.Flows[:0]
			for _, f := range e.Flows {
				if f.Init == fcid[b.wwpn] {
					if tmpl == nil {
						c := f
						tmpl = &c
					}
					continue
				}
				kept = append(kept, f)
			}
			e.Flows = kept
			if tmpl != nil {
				for _, t := range tg {
					f := *tmpl
					f.Tgt, f.Key = fcid[t], b.wwpn+t
					f.IOPS = 150 + 900*frac(f.Key+"io")
					e.Flows = append(e.Flows, f)
				}
			}
		}
	}
	for i := range e.Ports {
		p := &e.Ports[i]
		switch {
		case p.Switch == sw && p.Port == "port-channel2":
			p.Util, p.TxWait = 0.93, 0.02
		case p.Switch == far && p.Port == "port-channel2": // the same link seen from the far end
			p.Util = 0.93
		}
	}
	// The greedy host grew 4x: its FI's port-channel toward the switch (every
	// member, and the FI uplinks at their other end) carries it.
	if pi, ok := portOf[cand[hosts[0]][0].wwpn]; ok {
		e.onMembers(pi, true, func(m *PortInfo, u *FIPort) {
			m.Util, m.Grow, m.TxWait = 0.2, 4, 0
			if u != nil {
				u.Util = 0.2
			}
		})
	}
	for i := range e.VMs {
		v := &e.VMs[i]
		if h := v.VC + "/" + v.Host; h == hosts[1] || h == hosts[2] {
			v.Hot = 5 + 3*frac(v.Name)
		}
	}
	e.ISLCase = [3]string{sw, strings.SplitN(hosts[0], "/", 2)[1], strings.SplitN(hosts[1], "/", 2)[1]}
}
