package demo

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
)

// Demo data for the game-day package D page work (docs/gamedays.md): the
// numbers the new columns and checks read, generated like the rest of the
// demo. Add-only: platformSeries' callers ask gdDataSeries first.
//
//   - sanset_esx_cpu_usage_pct: each host's CPU usage (Aria cpu|usage_average).
//   - sanset_esx_lun_queue_depth asked for a LUN on every host (no host
//     matcher): the DQLEN of each host that sees it, the peer value.
//   - disk_busy, disk_user_read_latency, disk_user_write_latency: twelve
//     disks per demo aggregate in two RAID groups, consistent with
//     aggr_disk_busy (their average) and aggr_disk_max_busy (the busiest).
//   - fc_lif_labels: each FC LIF of the ONTAP inventory with its state, as
//     Harvest sends it every poll (the LIF state the pages read live).

var (
	reNAASel  = regexp.MustCompile(`naa=~?"([^"]+)"`)
	reGDDName = regexp.MustCompile(`\b(disk_busy|disk_user_read_latency|disk_user_write_latency|fc_lif_labels)\b`)
)

// gdDataName is the metric of a query on the series below that the demo's
// name pattern does not know.
func gdDataName(q string) string { return reGDDName.FindString(q) }

func (m *Metrics) gdDataSeries(name, q string) ([]gen, bool) {
	switch {
	case name == "sanset_esx_cpu_usage_pct":
		return m.gdHostCPU(q), true
	case name == "sanset_esx_lun_queue_depth" && !reHostSel.MatchString(q) && !reHostSetSel.MatchString(q) && reNAASel.MatchString(q):
		return m.gdPeerDepth(name, q), true
	case name == "disk_busy" || name == "disk_user_read_latency" || name == "disk_user_write_latency":
		return m.gdDisks(name), true
	case name == "fc_lif_labels":
		return m.gdLIFLabels(), true
	}
	return nil, false
}

func (m *Metrics) gdHostCPU(q string) []gen {
	only := ""
	if x := reHostSel.FindStringSubmatch(q); x != nil {
		only = x[1]
	}
	var out []gen
	for _, ex := range m.E.Exports {
		for hn := range ex.ESX {
			if only != "" && hn != only {
				continue
			}
			key := hn + "cpu"
			base := 20 + 40*frac(key)
			out = append(out, gen{labels: map[string]string{"vc": ex.VC, "host": hn, "instance": m.AriaOf(ex.VC)},
				f: func(t float64) float64 { return math.Min(100, base*wobble(key, t)) }})
		}
	}
	return out
}

func (m *Metrics) gdPeerDepth(name, q string) []gen {
	want := map[string]bool{}
	for _, n := range strings.Split(reNAASel.FindStringSubmatch(q)[1], "|") {
		want[strings.ReplaceAll(n, `\`, "")] = true
	}
	var out []gen
	for _, ex := range m.E.Exports {
		names := make([]string, 0, len(ex.ESX))
		for n := range ex.ESX {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, hn := range names {
			for _, n := range ex.ESX[hn].LUNs {
				if !want[n] {
					continue
				}
				key := hn + n + name
				v := m.E.hostFabLUN(ex.VC, hn, n, name, 0.8+2*frac(key))
				out = append(out, gen{labels: map[string]string{"vc": ex.VC, "host": hn, "naa": n, "instance": m.AriaOf(ex.VC)}, f: func(float64) float64 { return v }})
			}
		}
	}
	return out
}

// gdDisks: the same busy as aggr_disk_busy for eleven disks and the
// aggregate's max for the twelfth (the slow one in a slow-disk case).
func (m *Metrics) gdDisks(name string) []gen {
	e := m.E
	var out []gen
	seen := map[string]bool{}
	for _, l := range e.NALuns {
		if seen[l.Cluster+"/"+l.Aggr] {
			continue
		}
		seen[l.Cluster+"/"+l.Aggr] = true
		f := e.naDeepFault(l.Cluster, "", l.Aggr)
		a, node := l.Aggr, l.Node
		avg := func(t float64) float64 {
			v := (15 + 15*frac(a)) * wobble(a+"disk", t)
			if naHas(f, "disks-busy") {
				v += 60 * m.rampOf("na/"+node+"/disks-busy", t)
			} else if naHas(f, "snapmirror-transfer") {
				v += 35 * m.ramp(t)
			}
			return v
		}
		hot := int(frac(a+"hot") * 12) // the busiest disk of the aggregate
		for i := 0; i < 12; i++ {
			i := i
			disk := fmt.Sprintf("1.%d.%d", int(frac(a)*4), i)
			lab := map[string]string{"cluster": l.Cluster, "aggr": a, "node": node, "disk": disk, "raid_group": fmt.Sprintf("/%s/plex0/rg%d", a, i/6)}
			busy := func(t float64) float64 {
				b := avg(t) * (0.9 + 0.2*frac(disk+a))
				if i == hot {
					b = avg(t) * 1.3
					if naHas(f, "slow-disk") {
						b += 65 * m.ramp(t)
					}
				}
				return math.Min(100, b)
			}
			var g func(float64) float64
			switch name {
			case "disk_busy":
				g = busy
			case "disk_user_read_latency": // ms, as the API's "/ 1000" reads it (the demo answers ratios computed)
				g = func(t float64) float64 { return 2 + 0.25*busy(t) }
			default:
				g = func(t float64) float64 { return 0.3 + 0.04*busy(t) }
			}
			out = append(out, gen{labels: lab, f: g})
		}
	}
	return out
}

func (m *Metrics) gdLIFLabels() []gen {
	inv := m.E.Inputs.ONTAP
	if inv == nil {
		return nil
	}
	var out []gen
	for _, l := range inv.LIFs {
		st := l.State
		if st == "" {
			st = "up"
		}
		out = append(out, gen{labels: map[string]string{"cluster": l.Cluster, "svm": l.SVM, "lif": l.Name, "wwpn": l.WWPN,
			"home_node": l.HomeNode, "home_port": l.HomePort, "state": st}, f: func(float64) float64 { return 1 }})
	}
	return out
}
