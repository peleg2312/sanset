package demo

import (
	"strings"
)

// linkFabCases are the link causes (api diagnose_linkfab.go), each on the
// FI F port-channel of a UCS domain no other case uses (NPV: the host-side
// port is the FI's port-channel; two more domains are kept for them),
// picked after the fabric path cases:
//
//   - fab-dirl-active: DIRL holds the FI's port-channel at 40 % of its rate;
//     TxWait stays clean (DIRL removed the symptom);
//   - fab-link-reset: one member link re-initialises 6 times an hour, no
//     credit loss, no CRC;
//   - fab-fec-degrading: one member corrects 24,000 FEC blocks an hour
//     against a usual 600 (40x) and fails 3, no CRC yet.
func (p *picker) linkFabCases() {
	e := p.e
	hostPC := func(v *VMInfo) int {
		if hs := p.hbas(v); len(hs) > 0 {
			if pi, ok := p.portOf[hs[0]]; ok {
				return pi
			}
		}
		return -1
	}
	hostSlow := func(v *VMInfo, ms float64) {
		for _, i := range p.hostVMs[v.VC+"/"+v.Host] {
			e.VMs[i].Hot = ms + 2*frac(e.VMs[i].Name)
		}
	}
	p.fiFault = true
	defer func() { p.fiFault = false }()
	if v := p.pick("fab-dirl-active", "The switch rate-limits the FI's port-channel (DIRL): every host on that FI slows", "host", false); v != nil {
		if pi := hostPC(v); pi >= 0 {
			e.Ports[pi].DIRL = 40
		}
		hostSlow(v, 6)
	}
	if v := p.pick("fab-link-reset", "One link toward the host's FI resets itself every few minutes: I/Os in flight are lost and retried", "host", false); v != nil {
		if pi := hostPC(v); pi >= 0 {
			e.onMembers(pi, false, func(m *PortInfo, _ *FIPort) { m.LinkResets = 6 })
		}
		hostSlow(v, 6.5)
	}
	if v := p.pick("fab-fec-degrading", "FEC corrects far more blocks than usual on a link toward the host's FI: the optic is weakening", "host", false); v != nil {
		if pi := hostPC(v); pi >= 0 {
			e.onMembers(pi, false, func(m *PortInfo, _ *FIPort) { m.FECRate, m.FECNorm, m.FECBad = 24000, 600, 3 })
		}
		hostSlow(v, 6)
	}
}

// linkSeries makes the link counters and DIRL state of every port
// (sources/mds linkcounters.go, dirl.go): a few FEC corrections an hour
// everywhere, the planted ports' resets, FEC and DIRL. A median (t < 0) is
// the usual hour.
func (m *Metrics) linkSeries(name string) []gen {
	var out []gen
	for _, p := range m.E.Ports {
		p := p
		if name == "sanset_mds_port_dirl_rate_percent" && p.DIRL == 0 {
			continue // only rate-limited ports are listed
		}
		counter := strings.HasSuffix(name, "_total")
		out = append(out, gen{labels: map[string]string{"instance": p.Switch, "fabric": p.Fabric, "port": p.Port}, counter: counter, f: func(t float64) float64 {
			switch name {
			case "sanset_mds_port_link_resets_total":
				if t < 0 {
					return 0
				}
				return p.LinkResets * m.ramp(t) / 3600
			case "sanset_mds_port_link_failures_total":
				return 0
			case "sanset_mds_port_fec_corrected_total":
				norm := 20.0
				if p.FECNorm > 0 {
					norm = p.FECNorm
				}
				if t < 0 || p.FECRate == 0 {
					return norm / 3600
				}
				return (norm + (p.FECRate-norm)*m.ramp(t)) / 3600
			case "sanset_mds_port_fec_uncorrected_total":
				if t < 0 {
					return 0
				}
				return p.FECBad * m.ramp(t) / 3600
			case "sanset_mds_port_dirl_rate_percent":
				if m.ramp(t) > 0.5 {
					return p.DIRL
				}
				return 100
			}
			return 0
		}})
	}
	return out
}
