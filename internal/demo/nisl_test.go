package demo

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The site has no ISLs and its FIs run in NPV mode (docs/demo.md): every
// vHBA logs in on the switch its FI's port-channel lands on, and every zone
// keeps initiator and targets on one switch, except the busy-ISL case's
// hosts on the one ISL pair.
func TestNoISLFabric(t *testing.T) {
	for _, sc := range []Scale{{VCenters: 3, Hosts: 160, VMs: 2400}, Full} {
		e := Build(sc)
		at := map[string]string{}
		for _, inv := range e.Inputs.Fabric {
			for _, l := range inv.Logins {
				at[l.WWPN] = inv.Switch
			}
		}
		fiSw := map[string]string{}
		for _, fi := range e.FIs {
			fiSw[fi.Domain+"/"+fi.Side] = fi.Switch
		}
		for _, inv := range e.Inputs.UCS {
			for _, v := range inv.VHBAs {
				if sw, ok := at[v.WWPN]; ok && sw != fiSw[inv.Domain+"/"+v.FI] {
					t.Errorf("%s: vHBA %s logs in on %s, its FI-%s on %s", inv.Domain, v.WWPN, sw, v.FI, fiSw[inv.Domain+"/"+v.FI])
				}
			}
		}
		islHosts := map[string]bool{}
		if e.ISLCase[0] != "" {
			for _, x := range e.Exports {
				for name, h := range x.ESX {
					for _, w := range h.PWWNs {
						if at[w] == e.ISLCase[0] {
							islHosts[name] = true
						}
					}
				}
			}
		}
		cross := map[string]bool{}
		for _, inv := range e.Inputs.Fabric {
			for _, z := range inv.Zones {
				sws := map[string]bool{}
				for _, m := range z.Members {
					if s, ok := at[m]; ok {
						sws[s] = true
					}
				}
				if len(sws) > 1 {
					host := strings.SplitN(strings.TrimPrefix(z.Name, "z_"), "_hba", 2)[0]
					if inv.Switch != e.islPair[0] || !islHosts[host] {
						t.Errorf("zone %s on %s spans %v", z.Name, inv.Switch, sws)
					}
					cross[host] = true
				}
			}
		}
		if sc == Full && (len(cross) != 3 || e.ISLCase[0] != e.islPair[0]) {
			t.Errorf("ISL case: %v, hosts zoned over the ISL %v", e.ISLCase, cross)
		}
		isl := 0
		for _, p := range e.Ports {
			if strings.HasPrefix(p.Port, "port-channel") && p.Port < "port-channel3" && len(p.Port) == len("port-channel1") {
				isl++
				if p.Switch != e.islPair[0] && p.Switch != e.islPair[1] {
					t.Errorf("ISL %s/%s outside the ISL pair %v", p.Switch, p.Port, e.islPair)
				}
			}
		}
		if isl != 4 {
			t.Errorf("%d ISL port-channels, want 4 (2 on each of %v)", isl, e.islPair)
		}
	}
}

// The fabric is the same on every build (the prebuilt topology.db must match).
func TestFabricDeterministic(t *testing.T) {
	sc := Scale{VCenters: 3, Hosts: 160, VMs: 2400}
	a, b := Build(sc), Build(sc)
	for _, x := range append(a.Inputs.Fabric, b.Inputs.Fabric...) {
		x.Collected = time.Time{} // time.Now() in each build
	}
	ja, _ := json.Marshal(a.Inputs.Fabric)
	jb, _ := json.Marshal(b.Inputs.Fabric)
	if string(ja) != string(jb) || a.ISLCase != b.ISLCase || len(a.Flows) != len(b.Flows) {
		t.Error("two builds differ")
	}
}
