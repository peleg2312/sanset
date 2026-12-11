package demo

import "strings"

// PowerMax inside the array (docs/diagnosis.md, "PowerMax: inside the
// array"): one demo VM per cause (it keeps its name), each on an array or group no
// other case touches, and the Unisphere numbers the diagnosis reads
// (internal/api/diagnose_pmax_deep.go), normal for every other object.

// pmaxDeepState marks what each case changes.
type pmaxDeepState struct {
	be, cmp, drives, wpEv, rdf, feQ map[string]bool // array
	readMiss, pace, sgWP, xcopy     map[string]bool // array/group
	hotDev                          map[string]bool // array/device
	readOnly                        map[string]bool // vc/vm and array/group: writes stay normal, reads slow
}

func (e *Estate) pmaxDeep() *pmaxDeepState {
	s := &e.deep
	if s.be == nil {
		s.be, s.cmp, s.drives, s.wpEv, s.rdf, s.feQ = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
		s.readMiss, s.pace, s.sgWP, s.xcopy = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
		s.hotDev, s.readOnly = map[string]bool{}, map[string]bool{}
	}
	return s
}

// pmaxDeepCases picks the VMs (cases.go, after the other PowerMax cases).
func (p *picker) pmaxDeepCases(group func(*VMInfo) *GroupInfo) {
	e := p.e
	st := e.pmaxDeep()
	slow := func(v *VMInfo, readFlat bool) {
		g := group(v)
		g.Hot, g.ReadFlat = 4.8, readFlat
		v.Hot, v.ReadFlat = 5.6, readFlat
	}
	// Array-wide: the whole array's front end, back end, drives, cache or SRDF directors.
	for _, c := range []struct {
		code, story string
		mark        []map[string]bool
		readFlat    bool
	}{
		{"pmax-fe-queue", "Front-end director queues full while the director is not busy", []map[string]bool{st.feQ}, false},
		{"pmax-be-director", "Back-end directors saturated: read misses and destaging wait", []map[string]bool{st.be}, false},
		{"pmax-compression", "Back-end directors busy compressing and decompressing data", []map[string]bool{st.be, st.cmp}, false},
		{"pmax-drives", "Flash drives answer slowly (disk group response time)", []map[string]bool{st.drives}, false},
		{"pmax-wp-limit", "Array hits its write-pending limit in bursts: writes held back, reads normal", []map[string]bool{st.wpEv}, true},
		{"pmax-rdf-director", "SRDF/S writes wait on busy SRDF directors", []map[string]bool{st.rdf}, true},
	} {
		v := p.pick(c.code, c.story, "array", false)
		if v == nil {
			continue
		}
		for _, m := range c.mark {
			m[v.Array] = true
		}
		slow(v, c.readFlat)
		if c.code == "pmax-rdf-director" {
			e.SRDF = append(e.SRDF, SRDFInfo{Array: v.Array, SG: v.Group, Remote: e.Arrays[len(e.Arrays)-1], Group: 12, Label: "APP_SYNC2", Mode: "Synchronous", State: "Synchronized"})
			e.RDFSHot[v.Array+"/12"] = 3.8
		}
	}
	// One group each.
	for _, c := range []struct {
		code, story string
		mark        map[string]bool
		readFlat    bool
	}{
		{"pmax-sg-write-pending", "Storage group at its own write-pending limit: writes wait, reads normal", st.sgWP, true},
		{"pmax-srdfa-pacing", "SRDF/A write pacing holds the group's writes back", st.pace, true},
		{"pmax-xcopy", "Storage vMotion and clones copying inside the array (VAAI XCOPY)", st.xcopy, false},
		{"pmax-read-miss", "Reads miss the cache and go to the drives; writes normal", st.readMiss, false},
		{"pmax-hot-device", "One device of the group far slower than the rest (this VM's)", nil, false},
	} {
		v := p.pick(c.code, c.story, "group", false)
		if v == nil {
			continue
		}
		gk := v.Array + "/" + v.Group
		slow(v, c.readFlat)
		switch c.code {
		case "pmax-srdfa-pacing":
			e.SRDF = append(e.SRDF, SRDFInfo{Array: v.Array, SG: v.Group, Remote: e.Arrays[len(e.Arrays)-1], Group: 21, Label: "APP_ASYNC", Mode: "Asynchronous", State: "Consistent", Lag: 240})
		case "pmax-read-miss":
			st.readOnly[v.VC+"/"+v.Name], st.readOnly[gk] = true, true
			v.Hot = 6
		case "pmax-hot-device":
			group(v).Hot = 3.6
			x := p.exp[v.VC]
			naa := strings.ToLower(x.DS[x.VMs[v.Name].Datastore].NAA)
			for _, inv := range e.Inputs.PowerMax {
				for _, a := range inv.Arrays {
					for _, d := range a.Volumes {
						if a.Array == v.Array && strings.ToLower(d.NAA) == naa {
							st.hotDev[a.Array+"/"+d.ID] = true
						}
					}
				}
			}
		}
		if c.mark != nil {
			c.mark[gk] = true
		}
	}
}

// pmaxDeepSeries answers the deep PowerMax series (metrics.go, series).
func (m *Metrics) pmaxDeepSeries(name string) ([]gen, bool) {
	e := m.E
	st := e.pmaxDeep()
	var out []gen
	ramp := m.ramp
	lab := func(a, id string) map[string]string {
		return map[string]string{"array": a, "id": id, "instance": "unis01"}
	}
	add := func(l map[string]string, f func(t float64) float64) { out = append(out, gen{labels: l, f: f}) }
	const sg = "sanset_powermax_storage_group_"
	switch name {
	case sg + "read_hit_percent", sg + "read_miss_response_time", sg + "qos_delay_per_io", sg + "write_paced_delay",
		sg + "wp_count", sg + "max_wp_threshold", sg + "xcopy_mb", sg + "compressed_percent":
		for _, g := range e.Groups {
			g := g
			k := g.Array + "/" + g.Name
			switch name {
			case sg + "read_hit_percent":
				add(lab(g.Array, g.Name), func(t float64) float64 {
					n := (80 + 15*frac(k+"hit")) * (0.98 + 0.02*wobble(k+"hit", t))
					if st.readMiss[k] {
						n -= (n - 22) * ramp(t)
					}
					return n
				})
			case sg + "read_miss_response_time":
				add(lab(g.Array, g.Name), func(t float64) float64 {
					v := (0.35 + 0.3*frac(k+"miss")) * wobble(k+"miss", t)
					if st.readMiss[k] {
						v += 6 * ramp(t)
					}
					return v
				})
			case sg + "qos_delay_per_io":
				if g.IOLimit > 0 {
					add(lab(g.Array, g.Name), func(t float64) float64 { return g.IOLimit / 16 * ramp(t) * wobble(k+"qos", t) })
				}
			case sg + "write_paced_delay":
				if st.pace[k] {
					add(lab(g.Array, g.Name), func(t float64) float64 { return 3.4 * ramp(t) * wobble(k+"pace", t) })
				}
			case sg + "wp_count":
				add(lab(g.Array, g.Name), func(t float64) float64 {
					v := (500 + 3500*frac(k+"wp")) * wobble(k+"wp", t)
					if st.sgWP[k] {
						v += (48000 - v) * ramp(t)
					}
					return v
				})
			case sg + "max_wp_threshold":
				add(lab(g.Array, g.Name), func(float64) float64 { return 50000 })
			case sg + "xcopy_mb":
				add(lab(g.Array, g.Name), func(t float64) float64 {
					v := 3 * frac(k+"xc") * wobble(k+"xc", t)
					if st.xcopy[k] {
						v += 760 * ramp(t)
					}
					return v
				})
			case sg + "compressed_percent":
				add(lab(g.Array, g.Name), func(float64) float64 { return 40 + 30*frac(k+"cmp") })
			}
		}
	case "sanset_powermax_array_system_wp_events", "sanset_powermax_array_system_max_wp_limit":
		for _, a := range e.Arrays {
			a := a
			add(lab(a, a), func(t float64) float64 {
				if name == "sanset_powermax_array_system_max_wp_limit" {
					return 3e6
				}
				if st.wpEv[a] {
					return 36 * ramp(t)
				}
				return 0
			})
		}
	case "sanset_powermax_be_director_percent_busy", "sanset_powermax_be_director_reqs", "sanset_powermax_be_director_compressed_reqs":
		for _, a := range e.Arrays {
			for _, d := range []string{"DN-1C", "DN-2C", "DN-3C", "DN-4C"} {
				a, k := a, a+"/"+d
				add(lab(a, d), func(t float64) float64 {
					reqs := (3000 + 6000*frac(k+"rq")) * wobble(k+"rq", t)
					switch name {
					case "sanset_powermax_be_director_reqs":
						return reqs
					case "sanset_powermax_be_director_compressed_reqs":
						if st.cmp[a] {
							return reqs * (0.2 + 0.6*ramp(t))
						}
						return reqs * 0.2
					}
					busy := (15 + 25*frac(k+"busy")) * wobble(k+"busy", t)
					if st.be[a] {
						busy += (88 - busy) * m.rampOf("be/"+a, t)
					}
					return busy
				})
			}
		}
	case "sanset_powermax_disk_group_response_time":
		for _, a := range e.Arrays {
			a := a
			add(lab(a, "1"), func(t float64) float64 {
				v := (0.25 + 0.2*frac(a+"dg")) * wobble(a+"dg", t)
				if st.drives[a] {
					v += 6.5 * ramp(t)
				}
				return v
			})
		}
	case "sanset_powermax_rdf_director_percent_busy", "sanset_powermax_rdf_director_io_service_time":
		for _, a := range e.Arrays {
			for _, d := range []string{"RF-1E", "RF-2E"} {
				a, k := a, a+"/"+d
				add(lab(a, d), func(t float64) float64 {
					if name == "sanset_powermax_rdf_director_io_service_time" {
						return (0.4+0.4*frac(k+"svc"))*wobble(k+"svc", t) + 3*b(st.rdf[a])*ramp(t)
					}
					busy := (15 + 20*frac(k+"busy")) * wobble(k+"busy", t)
					if st.rdf[a] {
						busy += (91 - busy) * ramp(t)
					}
					return busy
				})
			}
		}
	case "sanset_powermax_fe_port_avg_io_size":
		seen := map[string]bool{}
		for _, p := range e.FE {
			if seen[p.Array+p.ID] {
				continue
			}
			seen[p.Array+p.ID] = true
			k := p.Array + p.ID
			add(lab(p.Array, p.ID), func(t float64) float64 { return (8 + 24*frac(k+"kb")) * wobble(k+"kb", t) })
		}
	default:
		return nil, false
	}
	return out, true
}

// pmaxDeepVM: a read-miss VM's writes stay normal while its reads slow (metrics.go, vm).
func (m *Metrics) pmaxDeepVM(name string, v VMInfo, f func(VMInfo, float64) float64) func(VMInfo, float64) float64 {
	if !m.E.pmaxDeep().readOnly[v.VC+"/"+v.Name] {
		return f
	}
	switch name {
	case "sanset_vm_write_latency_ms":
		return func(v VMInfo, t float64) float64 { return v.Base * wobble(v.Name, t) }
	case "sanset_vm_read_latency_ms":
		return func(v VMInfo, t float64) float64 { return 0.7*v.Base*wobble(v.Name+"r", t) + v.Hot*m.ramp(t) }
	}
	return f
}

// pmaxDeepGroup: a read-miss group's writes stay normal while its reads slow (metrics.go, groups).
func (m *Metrics) pmaxDeepGroup(name string, g GroupInfo, t float64) (float64, bool) {
	if !m.E.pmaxDeep().readOnly[g.Array+"/"+g.Name] {
		return 0, false
	}
	switch name {
	case "sanset_powermax_storage_group_write_response_time":
		return g.Base * wobble(g.Name, t), true
	case "sanset_powermax_storage_group_read_response_time":
		return 0.6*g.Base*wobble(g.Name+"r", t) + g.Hot*m.ramp(t), true
	}
	return 0, false
}

// pmaxDeepFE: the queue-full case's directors (metrics.go, FE).
func (m *Metrics) pmaxDeepFE(name, array string, t float64) (float64, bool) {
	if name != "sanset_powermax_fe_director_queue_depth_utilization" || !m.E.pmaxDeep().feQ[array] {
		return 0, false
	}
	return 20 + 72*m.rampOf("feq/"+array, t), true
}

// pmaxDeepDev: the hot device runs at four times its group (metrics.go, devices).
func (m *Metrics) pmaxDeepDev(name, array, dev string, g GroupInfo, t float64) (float64, bool) {
	if !m.E.pmaxDeep().hotDev[array+"/"+dev] {
		return 0, false
	}
	rt := 4 * (g.Base*wobble(g.Name+dev, t) + g.Hot*m.ramp(t))
	switch name {
	case "sanset_powermax_device_write_response_time":
		return rt, true
	case "sanset_powermax_device_read_response_time":
		return 0.6 * rt, true
	}
	return 0, false
}
