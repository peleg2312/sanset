package demo

// Series the PowerMax object pages read that the rest of the demo does not
// make (internal/api/obj_powermax.go): the host I/O limit value of the
// groups that run into it.

// dellObjSeries answers the PowerMax storage group limit values.
func (m *Metrics) dellObjSeries(name string) ([]gen, bool) {
	switch name {
	case "sanset_powermax_sg_host_io_limit_mbs":
		return nil, true // the demo's limits are IOPS only, the common setting
	case "sanset_powermax_sg_host_io_limit_iops":
		var out []gen
		for _, g := range m.E.Groups {
			if g.IOLimit <= 0 {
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
