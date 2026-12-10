package demo

import (
	"fmt"
	"math"
	"strings"
)

// Inside the ONTAP node (internal/api/diagnose_ontap_deep.go): one VM per
// cause, each on a node and aggregate of its own (ntap-01-11 ..), so no
// other case sees its fault. The fake Harvest series below are normal on
// every node and aggregate and carry the fault on the case's own.

// naDeepCases are the cause codes (without "na-"), their node and story.
var naDeepCases = []struct{ code, node, story string }{
	{"fcp-link-errors", "ntap-01-11", "ONTAP FC target port with CRC errors and link drops"},
	{"slow-disk", "ntap-01-12", "One slow disk in an ONTAP aggregate (busiest disk 3x the average)"},
	{"snapmirror-transfer", "ntap-01-13", "SnapMirror update from the LUN's volume loads its aggregate"},
	{"neighbour", "ntap-01-14", "Another volume on the same ONTAP aggregate jumped to 5x its IOPS"},
	{"back-to-back-cp", "ntap-01-15", "ONTAP node in back-to-back consistency points"},
	{"cpu-kahuna", "ntap-01-16", "ONTAP node held up by serialized work (kahuna)"},
	{"cpu-wafl", "ntap-01-17", "ONTAP node CPU busy in WAFL (deduplication scanners)"},
	{"cpu-protocol", "ntap-01-18", "ONTAP node CPU busy in the protocol domains (SCSI command storm)"},
	{"cpu-raid", "ntap-01-19", "ONTAP node CPU busy in RAID (scrub during the day)"},
	{"disks-busy", "ntap-01-20", "Every disk of an ONTAP aggregate busy"},
	{"cp-nvlog-full", "ntap-01-25", "ONTAP node takes writes in faster than its CPs finish (NVLog-full CPs at 5x)"},
	{"cp-deferred-b2b", "ntap-01-26", "ONTAP node runs deferred back-to-back consistency points"},
	{"cp-time", "ntap-01-27", "ONTAP node in a consistency point 95% of the time"},
}

// naCPBase: CPs per minute by type on a quiet node (RestPerf wafl cp_count labels).
var naCPBase = map[string]float64{"wafl_timer_generated_CP": 4, "full_NV_log_generated_CP": 2, "dirty_blk_cnt_generated_CP": 1,
	"back_to_back_CP": 0, "deferred_back_to_back_CP": 0}

// naCPExtra: the CPs per minute a node's CP fault adds to a type at its peak.
func naCPExtra(f, typ string) float64 {
	switch {
	case naHas(f, "back-to-back-cp") && typ == "back_to_back_CP":
		return 5
	case naHas(f, "back-to-back-cp") && typ == "deferred_back_to_back_CP":
		return 1
	case naHas(f, "cp-deferred-b2b") && typ == "deferred_back_to_back_CP":
		return 3
	case naHas(f, "cp-nvlog-full") && typ == "full_NV_log_generated_CP":
		return 8
	}
	return 0
}

// naCPUtil: the % of time in CPs a node's CP fault reaches (0: none).
func naCPUtil(f string) float64 {
	switch {
	case naHas(f, "back-to-back-cp"):
		return 98
	case naHas(f, "cp-time"):
		return 95
	case naHas(f, "cp-nvlog-full"):
		return 85
	case naHas(f, "cp-deferred-b2b"):
		return 80
	}
	return 0
}

// naDeepNoisyVol is the neighbour case's noisy volume (a batch VM's RDM, cases.go).
const naDeepNoisyVol = "vol_deep_batch"

// ontapDeepCases plants the cases with the ONTAP case maker of cases.go.
func (e *Estate) ontapDeepCases(naCase func(code, story string, l NALun) *VMInfo) {
	delay := func(top string) map[string]float64 {
		d := map[string]float64{top: 0.75}
		for k, x := range naNormalDelay {
			if k != top {
				d[k] = x * 0.25
			}
		}
		return d
	}
	center := map[string]string{"slow-disk": "Disk", "disks-busy": "Disk", "back-to-back-cp": "Suspend",
		"cp-nvlog-full": "Suspend", "cp-deferred-b2b": "Suspend", "cp-time": "Suspend", "cpu-kahuna": "Backend",
		"cpu-wafl": "Backend", "cpu-raid": "Backend", "cpu-protocol": "Frontend", "fcp-link-errors": "Network"}
	for _, c := range naDeepCases {
		l := NALun{Hot: 5.5 + frac(c.code), Node: c.node, Deep: c.code}
		if top := center[c.code]; top != "" {
			l.Delay = delay(top)
		}
		if naCase(c.code, c.story, l) == nil {
			continue
		}
		sc := &e.Scenarios[len(e.Scenarios)-1]
		sc.Cause = "na-" + c.code
		if c.code == "neighbour" {
			nl := e.NALuns[len(e.NALuns)-1]
			e.NALuns = append(e.NALuns, NALun{Cluster: nl.Cluster, SVM: nl.SVM, Volume: naDeepNoisyVol, LUN: "deep_batch_01", Node: nl.Node, Aggr: nl.Aggr,
				Serial: fmt.Sprintf("%x", fmt.Sprintf("80Kq%08X", h32(naDeepNoisyVol))), Base: 0.4, IOPS: 1500, Delay: naNormalDelay})
		}
	}
}

// naDeepFault is the deep case on a node or aggregate ("" for none).
func (e *Estate) naDeepFault(cluster, node, aggr string) string {
	for _, l := range e.NALuns {
		if l.Deep != "" && l.Cluster == cluster && (node != "" && l.Node == node || aggr != "" && l.Aggr == aggr) {
			return l.Deep
		}
	}
	return ""
}

// naDeepVolOps is the noisy volume's extra IOPS during the incident (0 otherwise).
func (m *Metrics) naDeepVolOps(volume string, t float64) float64 {
	if volume != naDeepNoisyVol && volume != comboNoisyVol {
		return 0
	}
	return 9000 * m.ramp(t)
}

// naDeepName finds the inside-the-node metric names reName does not know.
func naDeepName(q string) string {
	for _, n := range []string{"node_cpu_domain_busy", "node_cpu_busy", "node_avg_processor_busy", "wafl_cp_count", "wafl_total_cp_util", "wafl_cp_phase_times"} {
		if strings.Contains(q, n) {
			return n
		}
	}
	return ""
}

// ontapDeepSeries answers the inside-the-node reads: node CPU and its
// domains, consistency points, FC port errors, aggregate disk busy and the
// SnapMirror transfers running (only that read: the replication page's
// snapmirror_labels stay in replication.go).
func (m *Metrics) ontapDeepSeries(name, q string) ([]gen, bool) {
	if g, ok := m.headroomSeries(name, q); ok { // headroom.go
		return g, true
	}
	e := m.E
	var out []gen
	add := func(l map[string]string, f func(t float64) float64) { out = append(out, gen{labels: l, f: f}) }
	type cn struct{ cluster, node string }
	var nodes []cn
	seen := map[cn]bool{}
	for _, n := range naNodes {
		seen[cn{naCluster, n}] = true
		nodes = append(nodes, cn{naCluster, n})
	}
	for _, l := range e.NALuns {
		if k := (cn{l.Cluster, l.Node}); !seen[k] {
			seen[k] = true
			nodes = append(nodes, k)
		}
	}
	switch name {
	case "node_cpu_busy", "node_avg_processor_busy":
		for _, n := range nodes {
			f := e.naDeepFault(n.cluster, n.node, "")
			add(map[string]string{"cluster": n.cluster, "node": n.node}, func(t float64) float64 {
				v := (30 + 15*frac(n.node)) * wobble(n.node+"cpu", t)
				if naCPUBusy(f) {
					v = math.Min(99, v+60*m.rampOf("na/"+n.node+"/cpu", t))
				}
				return v
			})
		}
	case "node_cpu_domain_busy":
		doms := map[string]float64{"idle": 220, "kahuna": 15, "wafl_exempt": 60, "wafl_xcleaner": 6, "nwk_exempt": 20, "protocol": 5,
			"target": 8, "raid": 6, "storage": 4, "cluster": 3, "exempt": 10}
		hot := map[string]struct {
			dom string
			add float64
		}{"cpu-kahuna": {"kahuna", 75}, "cpu-wafl": {"wafl_exempt", 220}, "cpu-protocol": {"nwk_exempt", 150}, "cpu-raid": {"raid", 120}}
		for _, n := range nodes {
			f := e.naDeepFault(n.cluster, n.node, "")
			for d, base := range doms {
				add(map[string]string{"cluster": n.cluster, "node": n.node, "metric": d}, func(t float64) float64 {
					v := base * wobble(n.node+d, t)
					for _, c := range strings.Split(f, "+") { // a combined case (cases_combo.go) has several
						if h, ok := hot[c]; ok && h.dom == d {
							v += h.add * m.rampOf("na/"+n.node+"/"+c, t)
						}
					}
					return v
				})
			}
		}
	case "wafl_cp_count", "wafl_total_cp_util", "wafl_cp_phase_times":
		for _, n := range nodes {
			f := e.naDeepFault(n.cluster, n.node, "")
			b2b := naHas(f, "back-to-back-cp")
			l := func(kv ...string) map[string]string {
				x := map[string]string{"cluster": n.cluster, "node": n.node}
				for i := 0; i+1 < len(kv); i += 2 {
					x[kv[i]] = kv[i+1]
				}
				return x
			}
			switch name {
			case "wafl_cp_count": // CPs per minute by type (RestPerf's labels)
				for typ, base := range naCPBase {
					add(l("metric", typ), func(t float64) float64 {
						return base*wobble(n.node+typ, t) + naCPExtra(f, typ)*m.rampOf("na/"+n.node+"/back-to-back-cp", t)
					})
				}
			case "wafl_total_cp_util":
				add(l(), func(t float64) float64 {
					if u := naCPUtil(f); u > 0 {
						return 25 + (u-25)*m.rampOf("na/"+n.node+"/back-to-back-cp", t)
					}
					return 25 * wobble(n.node+"cpu", t)
				})
			default:
				add(l("metric", "P2_FLUSH"), func(t float64) float64 {
					if b2b {
						return 60 + 22*m.rampOf("na/"+n.node+"/back-to-back-cp", t)
					}
					return 60 * wobble(n.node+"p2", t)
				})
			}
		}
	case "fcp_invalid_crc", "fcp_invalid_transmission_word", "fcp_link_failure", "fcp_loss_of_sync", "fcp_loss_of_signal":
		for _, n := range nodes {
			bad := naHas(e.naDeepFault(n.cluster, n.node, ""), "fcp-link-errors")
			for _, pt := range []string{"0e", "0f"} {
				add(map[string]string{"cluster": n.cluster, "node": n.node, "port": pt}, func(t float64) float64 {
					if bad && pt == "0e" {
						return 25 * m.ramp(t)
					}
					return 0
				})
			}
		}
	case "aggr_disk_busy", "aggr_disk_max_busy":
		aseen := map[string]bool{}
		for _, l := range e.NALuns {
			if aseen[l.Cluster+"/"+l.Aggr] {
				continue
			}
			aseen[l.Cluster+"/"+l.Aggr] = true
			f := e.naDeepFault(l.Cluster, "", l.Aggr)
			a, node := l.Aggr, l.Node
			add(map[string]string{"cluster": l.Cluster, "aggr": a, "node": l.Node}, func(t float64) float64 {
				avg := (15 + 15*frac(a)) * wobble(a+"disk", t)
				if naHas(f, "disks-busy") {
					avg += 60 * m.rampOf("na/"+node+"/disks-busy", t)
				} else if naHas(f, "snapmirror-transfer") {
					avg += 35 * m.ramp(t)
				}
				if name == "aggr_disk_busy" {
					return avg
				}
				mx := avg * 1.3
				if naHas(f, "slow-disk") {
					mx += 65 * m.ramp(t)
				}
				return math.Min(100, mx)
			})
		}
	case "snapmirror_labels":
		if !strings.Contains(q, `relationship_status="transferring"`) {
			return nil, false
		}
		for _, l := range e.NALuns {
			if !naHas(l.Deep, "snapmirror-transfer") {
				continue
			}
			l := l
			add(map[string]string{"cluster": l.Cluster, "source_cluster": l.Cluster, "source_vserver": l.SVM, "source_volume": l.Volume,
				"destination_vserver": "svm_dr", "destination_volume": l.Volume + "_dst", "relationship_status": "transferring"}, func(t float64) float64 {
				if m.ramp(t) > 0 {
					return 1
				}
				return math.NaN()
			})
		}
	default:
		return nil, false
	}
	return out, true
}
