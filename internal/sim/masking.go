package sim

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
)

// simMasking is one array's masking as the enhanced API serves it.
type simMasking struct {
	views, portGroups, hosts, hostGroups []any
}

// NarrowPG is the planted case where zoning is wider than the port group:
// Host (one host, both fabrics logged in) is zoned to two array ports per
// fabric, but the masking view of its cluster storage group SG uses its own
// port group with one port per fabric (Ports, "FA-3D:4" style). Taking
// both Ports down cuts every path of its VMs on SG; zoning alone says
// "fewer paths".
type NarrowPG struct {
	Host    *Host
	Array   string
	SG, PG  string
	Ports   [2]string // fabric A, fabric B
	Unused  [2]string // zoned to the host, not in the port group
	MVName  string
	HostIG  string
	Cluster string
}

// feID is the PowerMax port id of front-end port p ("FA-1D:4"); even ports
// are on fabric A, odd on fabric B (switchPorts, zoneset).
func feID(p int) string { return fmt.Sprintf("FA-%dD:%d", p/2+1, p%2+4) }

// NarrowPortGroup returns the planted case (nil when the estate is too small).
func (e *Estate) NarrowPortGroup() *NarrowPG {
	i := e.Scale.SingleFabricHosts // the first host logged in on both fabrics
	if i >= len(e.Hosts) || e.Scale.FEPortsPerArray < 4 {
		return nil
	}
	h := e.Hosts[i]
	t := fnvIdx(h.Name, e.Scale.FEPortsPerArray/2-1) // zoneset: fa[t], fa[t+1] per fabric, fa[k] = port 2k+f
	short := strings.SplitN(h.Name, ".", 2)[0]
	return &NarrowPG{Host: h, Array: e.ArrayIDs[h.Array], SG: "SG_" + h.Cluster, PG: "PG_" + short + "_NARROW",
		Ports: [2]string{feID(2 * t), feID(2*t + 1)}, Unused: [2]string{feID(2*(t+1) + 0), feID(2*(t+1) + 1)},
		MVName: "MV_" + short + "_" + h.Cluster, HostIG: "IH_" + short, Cluster: h.Cluster}
}

// buildMasking makes every array's masking: one host group per cluster
// (HG_<cluster>, its hosts IH_<host>), and per storage group a host sees one
// masking view per cluster with the array-wide port group PG_ALL. The
// NarrowPG host is left out of its cluster's host group and gets its own
// views (its own port group for the cluster storage group).
func (e *Estate) buildMasking() []simMasking {
	np := e.NarrowPortGroup()
	byNAA := map[string]*Device{}
	for _, d := range e.Devices {
		byNAA[d.NAA] = d
	}
	for _, devs := range e.ByArray {
		for _, d := range devs {
			byNAA[d.NAA] = d
		}
	}
	type key struct {
		sg, cl string
	}
	seen := make([]map[key]bool, len(e.ArrayIDs))
	clHosts := make([]map[string][]*Host, len(e.ArrayIDs))
	for a := range seen {
		seen[a], clHosts[a] = map[key]bool{}, map[string][]*Host{}
	}
	byCluster := map[string][]*Host{}
	for _, h := range e.Hosts {
		byCluster[h.Cluster] = append(byCluster[h.Cluster], h)
	}
	for cl, hs := range byCluster { // every host of a cluster sees the same LUNs
		for _, n := range hs[0].LUNs {
			d := byNAA[n]
			if d == nil {
				continue
			}
			for _, sg := range d.SGs {
				seen[d.Array][key{sg, cl}] = true
			}
		}
	}
	for a := range seen {
		for k := range seen[a] {
			clHosts[a][k.cl] = byCluster[k.cl]
		}
	}
	hostIG := func(h *Host) (string, []any) {
		short := strings.SplitN(h.Name, ".", 2)[0]
		return "IH_" + short, []any{strings.ReplaceAll(h.HBA[0], ":", ""), strings.ReplaceAll(h.HBA[1], ":", "")}
	}
	out := make([]simMasking, len(e.ArrayIDs))
	for a := range e.ArrayIDs {
		m := &out[a]
		var all []any
		for p := range e.FEPorts[a] {
			all = append(all, map[string]string{"id": feID(p)})
		}
		m.portGroups = append(m.portGroups, map[string]any{"id": "PG_ALL", "ports": all})
		ipCl := e.ipCluster() // ip-hosts: that cluster is masked through Ethernet ports
		if ipCl != "" {
			m.portGroups = append(m.portGroups, map[string]any{"id": "PG_ISCSI", "ports": []any{map[string]string{"id": "SE-1G:0"}, map[string]string{"id": "SE-1G:1"}}})
		}
		narrowHere := np != nil && np.Array == e.ArrayIDs[a]
		if narrowHere {
			m.portGroups = append(m.portGroups, map[string]any{"id": np.PG, "ports": []any{map[string]string{"id": np.Ports[0]}, map[string]string{"id": np.Ports[1]}}})
		}
		cls := make([]string, 0, len(clHosts[a]))
		for cl := range clHosts[a] {
			cls = append(cls, cl)
		}
		sort.Strings(cls)
		for _, cl := range cls {
			var members []any
			for _, h := range clHosts[a][cl] {
				id, inits := hostIG(h)
				m.hosts = append(m.hosts, map[string]any{"id": id, "initiators": inits})
				if narrowHere && h == np.Host {
					continue
				}
				members = append(members, map[string]string{"id": id})
			}
			m.hostGroups = append(m.hostGroups, map[string]any{"id": "HG_" + cl, "hosts": members})
		}
		keys := make([]key, 0, len(seen[a]))
		for k := range seen[a] {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].sg != keys[j].sg {
				return keys[i].sg < keys[j].sg
			}
			return keys[i].cl < keys[j].cl
		})
		for _, k := range keys {
			pg := "PG_ALL"
			if k.cl == ipCl {
				pg = "PG_ISCSI"
			}
			m.views = append(m.views, map[string]any{"id": "MV_" + k.sg + "_" + k.cl, "storage_group_id": k.sg, "port_group_id": pg, "host_group_id": "HG_" + k.cl})
			if narrowHere && k.cl == np.Cluster {
				pg := "PG_ALL"
				if k.sg == np.SG {
					pg = np.PG
				}
				m.views = append(m.views, map[string]any{"id": "MV_" + k.sg + "_" + np.HostIG, "storage_group_id": k.sg, "port_group_id": pg, "host_id": np.HostIG})
			}
		}
	}
	return out
}

// maskingRoutes serves the enhanced masking-views, port-groups, hosts and
// host-groups lists (select is accepted and ignored).
func (e *Estate) maskingRoutes(mux *http.ServeMux, byID map[string]int) {
	var once sync.Once
	var masks []simMasking
	get := func() []simMasking {
		once.Do(func() { masks = e.buildMasking() })
		return masks
	}
	for obj, pickList := range map[string]func(simMasking) []any{
		"masking-views": func(m simMasking) []any { return m.views },
		"port-groups":   func(m simMasking) []any { return m.portGroups },
		"hosts":         func(m simMasking) []any { return m.hosts },
		"host-groups":   func(m simMasking) []any { return m.hostGroups },
	} {
		mux.HandleFunc("GET /univmax/rest/v1/systems/{id}/"+obj, func(w http.ResponseWriter, r *http.Request) {
			a, ok := byID[r.PathValue("id")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			list := pickList(get()[a])
			if list == nil {
				list = []any{}
			}
			writeJSON(w, map[string]any{"count": len(list), "result": list})
		})
	}
}
