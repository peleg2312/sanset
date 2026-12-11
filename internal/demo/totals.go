package demo

import "math"

// The PowerMax numbers the object pages' Totals row reads (internal/api
// obj_powermax.go) that Unisphere sends per SRP, director and port
// (unisphere CategoryKeep: SRP HostIOs/HostMBs, FEDirector HostIOs/HostMBs,
// FEPort HostIOs): an SRP carries its array's storage groups' I/O, a port
// its MB/s at about 16 KB an I/O, a director the sum of its ports.
func (m *Metrics) totalsSeries(name string) ([]gen, bool) {
	e := m.E
	var out []gen
	switch name {
	case "sanset_powermax_srp_host_ios", "sanset_powermax_srp_host_mbs":
		by := map[string][]GroupInfo{}
		for _, g := range e.Groups {
			by[g.Array] = append(by[g.Array], g)
		}
		for _, a := range e.Arrays {
			gs := by[a]
			if len(gs) == 0 {
				continue
			}
			out = append(out, gen{labels: map[string]string{"array": a, "id": "SRP_1", "instance": "unis01"}, f: func(t float64) float64 {
				var ios, mbs float64
				for _, g := range gs {
					x := pmaxGroupIOS(m, g, t)
					ios += x
					kb := 8 + 16*wobble(g.Name+"kb", t)
					if g.IOKB > 0 {
						kb = g.IOKB
					}
					mbs += x * kb / 1024
				}
				if name == "sanset_powermax_srp_host_mbs" {
					return mbs
				}
				return ios
			}})
		}
	case "sanset_powermax_fe_port_host_ios", "sanset_powermax_fe_director_host_ios", "sanset_powermax_fe_director_host_mbs":
		dir := name != "sanset_powermax_fe_port_host_ios"
		ports := map[string][]FEInfo{}
		var keys []string
		for _, p := range e.FE {
			k := p.Array + "\x00" + p.ID
			if dir {
				k = p.Array + "\x00" + p.Director
			}
			if _, ok := ports[k]; !ok {
				keys = append(keys, k)
			}
			ports[k] = append(ports[k], p)
		}
		for _, k := range keys {
			ps := ports[k]
			id := ps[0].ID
			if dir {
				id = ps[0].Director
			}
			seen := map[string]bool{}
			var uniq []FEInfo
			for _, p := range ps {
				if !seen[p.ID] {
					seen[p.ID] = true
					uniq = append(uniq, p)
				}
			}
			out = append(out, gen{labels: map[string]string{"array": ps[0].Array, "id": id, "instance": "unis01"}, f: func(t float64) float64 {
				var mb float64
				for _, p := range uniq {
					x := (40 + 160*frac(p.Array+p.ID+"mb")) * wobble(p.Array+p.ID+"mb", t)
					if p.MBSurge > 0 {
						x *= 1 + (p.MBSurge-1)*m.ramp(t)
					}
					mb += x
				}
				if name == "sanset_powermax_fe_director_host_mbs" {
					return mb
				}
				return math.Round(mb * 1024 / 16)
			}})
		}
	default:
		return nil, false
	}
	return out, true
}
