package demo

import "math"

// Series the PowerMax object pages read that the rest of the demo does not
// make (internal/api/obj_powermax.go): the host I/O limit value of the
// groups that run into it.

// dellObjSeries answers the PowerMax storage group limit values.
func (m *Metrics) dellObjSeries(name string) ([]gen, bool) {
	switch name {
	case "sanset_powermax_storage_group_slo_info":
		// Service level per group (unisphere/slo.go): the slow groups run on
		// Diamond, so their pages show the level being missed.
		slow := map[string]bool{}
		for _, g := range m.E.Groups {
			if g.Hot > 0 {
				slow[g.Array+"/"+g.Name] = true
			}
		}
		seen := map[string]bool{}
		var out []gen
		for _, inv := range m.E.Inputs.PowerMax {
			for _, a := range inv.Arrays {
				for _, v := range a.Volumes {
					for _, sg := range v.SGs {
						k := a.Array + "/" + sg
						if seen[k] {
							continue
						}
						seen[k] = true
						out = append(out, gen{labels: map[string]string{"array": a.Array, "id": sg, "slo": demoSGLevel(sg, slow[k]), "instance": "unis01"},
							f: func(float64) float64 { return 1 }})
					}
				}
			}
		}
		return out, true
	case "sanset_powermax_sg_host_io_limit_mbs":
		return nil, true // the demo's limits are IOPS only, the common setting
	case "sanset_powermax_sg_host_io_limit_iops":
		var out []gen
		for _, g := range m.E.Groups {
			if g.IOLimit <= 0 {
				// A quiet guard rail on one ordinary group in nine (the QoS page's "room" rows).
				// Set from the group's usual I/O with its VMs' (the storage group
				// IOPS series is both): on a group whose VMs do most of its I/O a
				// limit from g.IOPS alone read as a group far over its limit.
				if g.Hot == 0 && g.Pattern == "" && g.IOPS > 0 && h32(g.Array+g.Name+"lim")%9 == 4 {
					v := math.Max(1000, math.Ceil(m.groupUsualIOPS(g)*2.5/1000)*1000)
					out = append(out, gen{labels: map[string]string{"array": g.Array, "sg": g.Name, "instance": "unis01"}, f: func(float64) float64 { return v }})
				}
				continue
			}
			g := g
			v := g.IOPS // the group is held at its usual rate: the limit is where it sits
			out = append(out, gen{labels: map[string]string{"array": g.Array, "sg": g.Name, "instance": "unis01"}, f: func(float64) float64 { return v }})
		}
		return out, true
	}
	return nil, false
}

// demoSGLevel: a stable mix of service levels, Diamond for the slow groups.
func demoSGLevel(sg string, slow bool) string {
	if slow {
		return "Diamond"
	}
	return []string{"Gold", "Optimized", "Platinum", "Silver", "Gold", "Optimized"}[h32(sg)%6]
}
