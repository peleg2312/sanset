package demo

import (
	"math"
	"strings"
)

// FPIN notices the PowerMax arrays logged (Unisphere 10.5 REST,
// docs/powermax-105.md): the slow-drain host (the fab-slow-drain-host case's) gets a
// congestion notice on its first HBA every 5 minutes since the incident,
// three at a time; the healthy VM's host had one link-integrity notice
// 6 hours ago. Its arrays' Unisphere reads them (sanset_powermax_fpin_read).

// FPINCase is one planted notice stream.
type FPINCase struct {
	VC, Host, WWN, Array, Port, Type string
	Every                            float64 // seconds between notices; 0 = once
	At                               float64 // seconds before now (once) or since the incident started (every)
	Count                            float64
}

// FPINCases are the demo's notices (empty when the scenario hosts are missing).
func (e *Estate) FPINCases() []FPINCase {
	var out []FPINCase
	add := func(cause, typ string, every, at, n float64, hba int) {
		for _, sc := range e.Scenarios {
			if sc.Cause != cause {
				continue
			}
			var v *VMInfo
			for i := range e.VMs {
				if e.VMs[i].VC == sc.VC && e.VMs[i].Name == sc.VM {
					v = &e.VMs[i]
				}
			}
			if v == nil {
				return
			}
			for _, x := range e.Exports {
				if x.VC != v.VC {
					continue
				}
				h, ok := x.ESX[v.Host]
				if !ok || len(h.PWWNs) <= hba {
					return
				}
				port := "OR-1C:0"
				for _, f := range e.FE {
					if f.Array == v.Array {
						port = f.ID
						break
					}
				}
				out = append(out, FPINCase{VC: v.VC, Host: v.Host, WWN: strings.ToLower(h.PWWNs[hba]), Array: v.Array, Port: port, Type: typ, Every: every, At: at, Count: n})
				return
			}
			return
		}
	}
	add("fab-slow-drain-host", "congestion", 300, 0, 3, 0)
	add("clean", "link-integrity", 0, 6*3600, 1, 1)
	return out
}

func (m *Metrics) fpinSeries(name string) ([]gen, bool) {
	switch name {
	case "sanset_powermax_fpin_events":
	case "sanset_powermax_fpin_read":
		var out []gen
		for _, a := range m.E.Arrays {
			out = append(out, gen{labels: map[string]string{"array": a, "instance": m.E.unisphereOf(a)}, f: func(float64) float64 { return 1 }})
		}
		return out, true
	default:
		return nil, false
	}
	var out []gen
	inc := m.now() - 50*60
	if !m.Incident.IsZero() {
		inc = float64(m.Incident.Unix())
	}
	for _, c := range m.E.FPINCases() {
		c := c
		l := map[string]string{"array": c.Array, "instance": m.E.unisphereOf(c.Array), "type": c.Type, "wwn": c.WWN,
			"detecting_wwn": "20:0c:00:3a:9c:00:00:0c", "port": c.Port}
		out = append(out, gen{labels: l, f: func(t float64) float64 {
			if c.Every > 0 {
				if t < inc+c.At {
					return math.NaN()
				}
				return c.Count // one notice batch in every 5-minute step
			}
			at := m.now() - c.At
			if t >= at && t < at+300 {
				return c.Count
			}
			return math.NaN()
		}})
	}
	return out, true
}
