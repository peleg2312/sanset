package demo

import (
	"sort"
	"strings"
)

// islCase makes one busy ISL for the noisy-neighbours page: on a fabric B
// switch, port-channel2 runs near line rate, one host behind it (zoned to an
// array on another switch) grew 4x, and the VMs of two others slowed.
// Only hosts no other case uses are picked.
func (e *Estate) islCase() {
	type loc struct{ sw, fabric, port string }
	at := map[string]loc{}
	for _, inv := range e.Inputs.Fabric {
		for _, l := range inv.Logins {
			at[l.WWPN] = loc{inv.Switch, inv.Fabric, l.Port}
		}
	}
	hostOf := map[string]string{} // wwpn -> vc/host
	for _, x := range e.Exports {
		for name, h := range x.ESX {
			for _, w := range h.PWWNs {
				hostOf[w] = x.VC + "/" + name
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
	// Switch -> host -> its port there, for hosts zoned across switches.
	cross := map[string]map[string]string{}
	for _, inv := range e.Inputs.Fabric {
		if inv.Fabric != "B" {
			continue
		}
		for _, z := range inv.Zones {
			for _, w := range z.Members {
				h, ok := hostOf[w]
				if !ok || busy[h] {
					continue
				}
				me := at[w]
				for _, t := range z.Members {
					if _, isHost := hostOf[t]; isHost {
						continue
					}
					if o, ok := at[t]; ok && o.fabric == me.fabric && o.sw != me.sw {
						if cross[me.sw] == nil {
							cross[me.sw] = map[string]string{}
						}
						cross[me.sw][h] = me.port
					}
				}
			}
		}
	}
	var sw string
	for s, hs := range cross {
		if len(hs) >= 3 && (sw == "" || len(hs) > len(cross[sw]) || len(hs) == len(cross[sw]) && s < sw) {
			sw = s
		}
	}
	if sw == "" {
		return
	}
	hosts := make([]string, 0, len(cross[sw]))
	for h := range cross[sw] {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for i := range e.Ports {
		p := &e.Ports[i]
		switch {
		case p.Switch == sw && p.Port == "port-channel2":
			p.Util, p.TxWait = 0.93, 0.02
		case p.Switch == sw && p.Port == cross[sw][hosts[0]]:
			p.Util, p.Grow, p.TxWait = 0.2, 4, 0
		}
	}
	for i := range e.VMs {
		v := &e.VMs[i]
		if h := v.VC + "/" + v.Host; h == hosts[1] || h == hosts[2] {
			v.Hot = 5 + 3*frac(v.Name)
		}
	}
	e.ISLCase = [3]string{sw, strings.SplitN(hosts[0], "/", 2)[1], strings.SplitN(hosts[1], "/", 2)[1]}
}
