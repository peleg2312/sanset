package demo

import (
	"strconv"
	"strings"
)

// Per-path latency (docs/path-latency.md): the demo answers the
// sanset_mds_path_* and sanset_mds_itl_* rates the MDS collector writes
// from SAN Analytics ITL rows, one path per IT flow. One path is degraded
// (DegradedFlow): ECT 9 ms more than its sibling, the time outside the
// array (DAL normal), aborts, I/Os piling up, slow write data from the host.

// degradePath picks the degraded path: a fabric A flow whose host's other
// path to the same array is clean, on neither a hot group nor a bad port.
func (e *Estate) degradePath() {
	e.DegradedFlow = -1
	byInit := map[string][]int{}
	for i, f := range e.Flows {
		byInit[f.Init] = append(byInit[f.Init], i)
	}
	skip := 40 // not the first hosts: the other demo cases live there
	for i, f := range e.Flows {
		if f.Fabric != "A" || f.Hot > 0 || f.FabricMs > 0 {
			continue
		}
		sib := byInit[f.Init]
		if len(sib) != 2 || sib[1] != i {
			continue
		}
		o := e.Flows[sib[0]]
		if o.Hot > 0 || o.FabricMs > 0 {
			continue
		}
		if skip--; skip > 0 {
			continue
		}
		e.Flows[i].PathMs = 9
		e.DegradedFlow = i
		return
	}
}

// pathRW: the read and write share of a flow's I/Os.
var pathRW = map[string]float64{"read": 0.6, "write": 0.4}

// pathSeries answers one sanset_mds_path_* or sanset_mds_itl_* metric as
// a rate per second (avg_over_time for active_ios).
func (m *Metrics) pathSeries(name string) []gen {
	e := m.E
	itl := strings.HasPrefix(name, "sanset_mds_itl_")
	metric := strings.TrimPrefix(strings.TrimPrefix(name, "sanset_mds_path_"), "sanset_mds_itl_")
	var out []gen
	for i, f := range e.Flows {
		f := f
		var luns []string
		if itl {
			// The collector keeps the slow ITLs: the degraded path, its
			// sibling, and the flows already slow.
			sib := e.DegradedFlow >= 0 && e.Flows[e.DegradedFlow].Init == f.Init
			if !sib && f.Hot == 0 && f.FabricMs == 0 {
				continue
			}
			luns = []string{"1", "2", "3"}
			if !sib {
				luns = luns[:1]
			}
		} else {
			luns = []string{""}
		}
		_ = i
		for _, lun := range luns {
			share := 1.0
			if lun != "" {
				share = 1.0 / float64(len(luns))
			}
			ops := []string{""}
			if metric == "timed_ios_total" || metric == "ect_us_total" {
				ops = []string{"read", "write"}
			}
			for _, op := range ops {
				l := map[string]string{"instance": f.Switch, "fabric": f.Fabric, "proto": "scsi", "side": "initiator",
					"vsan": strconv.Itoa(f.VSAN), "initiator": f.Init, "target": f.Tgt}
				if op != "" {
					l["op"] = op
				}
				if lun != "" {
					l["lun"] = lun
				}
				out = append(out, gen{labels: l, f: func(t float64) float64 {
					arr, fabric := m.flowLatency(f, t)
					ios := m.flowIOPS(f, t) * share
					ect := arr + fabric
					if f.Drain { // the slow drainer behind the FI uplink (npv.go)
						ect += 38
					}
					switch metric {
					case "ios_total":
						return ios
					case "timed_ios_total":
						return ios * pathRW[op]
					case "ect_us_total":
						w := 1.0
						if op == "write" {
							w = 1.15
						}
						return ios * pathRW[op] * ect * w * 1000
					case "dal_us_total":
						return ios * arr * 0.85 * 1000
					case "bytes_total":
						return ios * (0.6*32768 + 0.4*16384)
					case "errors_total":
						if pf, ok := e.PathFault[f.Init+"|"+f.Tgt]; ok && pf.Aborts > 0 {
							return pf.Aborts * m.ramp(t)
						}
						if f.PathMs > 0 {
							return 0.05
						}
						if f.Drain {
							return 0.04
						}
						return 0
					case "active_ios":
						if f.Drain {
							return 24 // I/Os held open, far more than its rate needs
						}
						return ios * ect / 1000 // Little's law: rate x time in flight
					case "write_seqs_total":
						return ios * 0.4
					case "write_host_delay_us_total":
						if pf, ok := e.PathFault[f.Init+"|"+f.Tgt]; ok && pf.WriteHostMs > 0 {
							return ios * 0.4 * pf.WriteHostMs * m.ramp(t) * 1000
						}
						return ios * 0.4 * (0.02 + 0.5*fabric) * 1000
					case "write_array_delay_us_total":
						return ios * 0.4 * arr * 0.3 * 1000
					}
					return 0
				}})
			}
		}
	}
	return out
}
