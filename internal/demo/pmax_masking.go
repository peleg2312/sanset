package demo

import (
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// pmaxMasking gives the PowerMax arrays masking views as a real site has
// them: per storage group and ESXi cluster an initiator group ("IG_<cluster>")
// holding the HBAs of the cluster's hosts that see the group's devices, a port
// group ("PG_<cluster>") of the array's front-end ports those HBAs are zoned
// to, and a view "<sg>_<cluster>_MV". The port group is every zoned port, so
// the paths the zoning gives stay as they are; the initiator group, port group
// and masking view pages have something to show.
func (e *Estate) pmaxMasking() {
	hostsOf := map[string][]int{} // naa -> index into hosts
	type hostRef struct {
		cluster string
		pwwns   []string
	}
	var hosts []hostRef
	for _, ex := range e.Exports {
		for _, name := range sortedKeys(ex.ESX) {
			h := ex.ESX[name]
			hosts = append(hosts, hostRef{h.Cluster, h.PWWNs})
			for _, naa := range h.LUNs {
				hostsOf[naa] = append(hostsOf[naa], len(hosts)-1)
			}
		}
	}
	zonedWith := map[string]map[string]bool{} // wwpn -> wwpns sharing a zone
	for _, f := range e.Inputs.Fabric {
		for _, z := range f.Zones {
			for _, a := range z.Members {
				if zonedWith[a] == nil {
					zonedWith[a] = map[string]bool{}
				}
				for _, b := range z.Members {
					zonedWith[a][b] = true
				}
			}
		}
	}
	clean := strings.NewReplacer(" ", "_", "/", "_", "-", "_")
	for _, inv := range e.Inputs.PowerMax {
		for ai := range inv.Arrays {
			a := &inv.Arrays[ai]
			byWWPN := map[string]string{}
			for _, p := range a.Ports {
				byWWPN[p.WWPN] = p.ID
			}
			igs := map[string]map[string]bool{} // ig -> wwpns
			pgs := map[string]map[string]bool{} // pg -> port ids
			views := map[string][3]string{}     // mv -> sg, pg, ig
			for _, v := range a.Volumes {
				for _, sg := range v.SGs {
					for _, hi := range hostsOf[v.NAA] {
						h := hosts[hi]
						cl := clean.Replace(h.cluster)
						ig, pg := "IG_"+cl, "PG_"+cl
						if igs[ig] == nil {
							igs[ig], pgs[pg] = map[string]bool{}, map[string]bool{}
						}
						for _, w := range h.pwwns {
							igs[ig][w] = true
							for t := range zonedWith[w] {
								if id, ok := byWWPN[t]; ok {
									pgs[pg][id] = true
								}
							}
						}
						views[fmt.Sprintf("%s_%s_MV", sg, cl)] = [3]string{sg, pg, ig}
					}
				}
			}
			if len(views) == 0 {
				continue
			}
			m := &unisphere.Masking{}
			for _, id := range sortedKeys(views) {
				v := views[id]
				m.Views = append(m.Views, unisphere.MaskingView{ID: id, SG: v[0], PG: v[1], IG: v[2]})
			}
			for _, pg := range sortedKeys(pgs) {
				m.PortGroups = append(m.PortGroups, unisphere.PortGroup{ID: pg, Ports: sortedKeys(pgs[pg])})
			}
			for _, ig := range sortedKeys(igs) {
				m.Initiators = append(m.Initiators, unisphere.InitiatorGroup{ID: ig, WWPNs: sortedKeys(igs[ig])})
			}
			a.Masking = m
		}
	}
}
