package demo

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// NetApp component and space cases (internal/api/netapp_box.go, netapp_ha.go,
// netapp_volfill.go, docs/netapp-health.md):
//
//	ntap-01-05   disk 1.1.14 broken
//	ntap-01-06   no spare SSD left
//	aggr1_02 (ntap-01-02) rebuilding onto disk 1.0.11 (RAID reconstructing)
//	ntap-01-03 / ntap-01-04   the HA pair that cannot carry a takeover (headroom over 100% together)
//	aggr3_01 on ntap-02-01    overcommitted: its volumes were given 4.0 TiB, it holds 3.0 TiB
//	vol_sql_log_fill, vol_vmfs_gold_fill, vol_ora_redo_fill   LUN volumes that fill
//
// ntap-01 is read as SANset's direct ONTAP reader would (disk state and RAID
// state); every other cluster as stock Harvest (no disk state: RAID "not read").

const (
	naBrokenNode   = "ntap-01-05"
	naNoSpareNode  = "ntap-01-06"
	naRebuildAggr  = "aggr1_02"
	naOverAggr     = "aggr3_01"
	naOverCluster  = "ntap-02"
	naOverNode     = "ntap-02-01"
	naHotPairA     = "ntap-01-03"
	naHotPairB     = "ntap-01-04"
	naFillGrowth   = 8 << 30 // vol_ora_redo_fill grows this a day
	naOverAggrSize = 3 * dTiB
)

// netappHealthCases adds the three LUN volumes that fill, on the overcommitted aggregate.
func (e *Estate) netappHealthCases() {
	add := func(name string, size int64, used float64, mode string, max int64, luns ...int64) {
		v := NAVol{Cluster: naOverCluster, SVM: "svm_app", Volume: name, Aggr: naOverAggr, Node: naOverNode, Type: "rw", Size: size,
			AutosizeMode: mode, AutosizeMax: max, Policy: "default", SnapUsed: size / 50}
		for i, s := range luns {
			n := fmt.Sprintf("%s_lun%02d", strings.TrimSuffix(strings.TrimPrefix(name, "vol_"), "_fill"), i+1)
			v.LUNs = append(v.LUNs, NASizeLUN{n, s, int64(float64(s) * 0.8)})
		}
		v.Used = int64(used * float64(size))
		e.NAVols = append(e.NAVols, v)
	}
	add("vol_sql_log_fill", 1100*dGiB, 0.93, "off", 0, 450*dGiB, 450*dGiB) // 93%, autosize off: critical
	add("vol_vmfs_gold_fill", 2400*dGiB, 0.88, "grow", 4*dTiB, 2048*dGiB)  // 88%, autosize the aggregate cannot hold
	add("vol_ora_redo_fill", 620*dGiB, 0.72, "off", 0, 256*dGiB, 256*dGiB) // 72%, growing 8 GiB a day: full in about 3 weeks
}

// naAggrSpaceDemo: the overcommitted aggregate's size and used space (its
// volumes' sizes add up past it).
func naAggrSpaceDemo(cluster, aggr string, used, total float64) (float64, float64) {
	if cluster == naOverCluster && aggr == naOverAggr {
		return 0.86 * float64(naOverAggrSize), float64(naOverAggrSize)
	}
	return used, total
}

// naDemoNodes: every ONTAP node of the demo, by cluster, sorted.
func (m *Metrics) naDemoNodes() map[string][]string {
	set := map[string]map[string]bool{}
	put := func(c, n string) {
		if c == "" || n == "" {
			return
		}
		if set[c] == nil {
			set[c] = map[string]bool{}
		}
		set[c][n] = true
	}
	for _, n := range naNodes {
		put(naCluster, n)
	}
	for _, n := range portLIFNodes {
		put(naCluster, n)
	}
	for _, v := range m.E.NAVols {
		put(v.Cluster, v.Node)
	}
	for _, l := range m.E.NALuns {
		put(l.Cluster, l.Node)
	}
	out := map[string][]string{}
	for c, ns := range set {
		for n := range ns {
			out[c] = append(out[c], n)
		}
		sort.Strings(out[c])
		if len(out[c])%2 == 1 { // a lone node gets its partner: ONTAP SAN nodes come in HA pairs
			last := out[c][len(out[c])-1]
			out[c] = append(out[c], partnerName(last))
		}
	}
	return out
}

// partnerName: ntap-02-01 <-> ntap-02-02, ntap-01-03 <-> ntap-01-04.
func partnerName(n string) string {
	i := strings.LastIndexByte(n, '-')
	var k int
	if i >= 0 {
		fmt.Sscan(n[i+1:], &k)
	}
	if k == 0 {
		return n + "-b"
	}
	if k%2 == 1 {
		k++
	} else {
		k--
	}
	return fmt.Sprintf("%s-%02d", n[:i], k)
}

// naHealthSeries answers the NetApp component, takeover and volume-fill
// reads (the API's exact queries); false for any other query.
func (m *Metrics) naHealthSeries(q string, start, end float64, step time.Duration) ([]metrics.Series, bool) {
	flat := func(l map[string]string, v float64) metrics.Series {
		s := metrics.Series{Labels: l}
		for t := start; t <= end+0.5; t += step.Seconds() {
			s.Points = append(s.Points, [2]float64{t, v})
		}
		return s
	}
	var out []metrics.Series
	nodes := m.naDemoNodes()
	clusters := make([]string, 0, len(nodes))
	for c := range nodes {
		clusters = append(clusters, c)
	}
	sort.Strings(clusters)
	direct := func(c string) bool { return c == naCluster }
	switch {
	case strings.Contains(q, "count by (cluster, node, owner_node, container_type, type, state) (last_over_time(disk_labels"):
		for _, c := range clusters {
			for _, n := range nodes[c] {
				st := func(s string) string {
					if direct(c) {
						return s
					}
					return ""
				}
				out = append(out, flat(map[string]string{"cluster": c, "node": n, "container_type": "aggregate", "type": "SSD", "state": st("present")}, 22))
				switch n {
				case naNoSpareNode:
				case naBrokenNode:
					out = append(out, flat(map[string]string{"cluster": c, "node": n, "container_type": "spare", "type": "SSD", "state": st("spare")}, 1),
						flat(map[string]string{"cluster": c, "node": n, "container_type": "broken", "type": "SSD", "state": st("broken")}, 1))
				default:
					out = append(out, flat(map[string]string{"cluster": c, "node": n, "container_type": "spare", "type": "SSD", "state": st("spare")}, 2))
				}
			}
		}
		return out, true
	case strings.Contains(q, "disk_labels{container_type=~\"broken|maintenance\"}"):
		out = append(out, flat(map[string]string{"cluster": naCluster, "node": naBrokenNode, "owner_node": naBrokenNode, "disk": "1.1.14",
			"container_type": "broken", "state": "broken", "shelf": "1", "shelf_bay": "14"}, 1),
			flat(map[string]string{"cluster": naCluster, "node": "ntap-01-02", "owner_node": "ntap-01-02", "disk": "1.0.11",
				"container_type": "aggregate", "state": "reconstructing", "aggr": naRebuildAggr, "shelf": "0", "shelf_bay": "11"}, 1))
		return out, true
	case strings.Contains(q, "(cluster, aggr, node, state, raid_type, raid_status) (last_over_time(aggr_labels"):
		seen := map[string]bool{}
		addA := func(c, a, n string) {
			if seen[c+"/"+a] || a == "" {
				return
			}
			seen[c+"/"+a] = true
			l := map[string]string{"cluster": c, "aggr": a, "node": n, "state": "online"}
			if direct(c) {
				l["raid_type"], l["raid_status"] = "raid_dp", "normal"
				if a == naRebuildAggr {
					l["raid_status"] = "reconstruct"
				}
			}
			out = append(out, flat(l, 1))
		}
		for _, v := range m.E.NAVols {
			addA(v.Cluster, v.Aggr, v.Node)
		}
		for _, l := range m.E.NALuns {
			addA(l.Cluster, l.Aggr, l.Node)
		}
		addA(naCluster, naRebuildAggr, "ntap-01-02")
		return out, true
	case strings.Contains(q, "(cluster, node, ha_partner, model, serial, state) (last_over_time(node_labels"):
		for _, c := range clusters {
			for i, n := range nodes[c] {
				out = append(out, flat(map[string]string{"cluster": c, "node": n, "ha_partner": partnerName(n), "model": "AFF-A800",
					"serial": fmt.Sprintf("9619%08d", h32(c+n)%100000000), "state": "up"}, float64(1+0*i)))
			}
		}
		return out, true
	// health_ha_alerts: not here. The takeover case's node left running
	// cannot be taken over (arraysSeries, cases_arrays.go answers it).
	case strings.Contains(q, "headroom_cpu_current_utilization") && strings.Contains(q, "/ max by (node)"):
		// The takeover read: each node's CPU headroom used over 7 days.
		c := ""
		if i := strings.Index(q, `cluster="`); i >= 0 {
			c = q[i+9:]
			c = c[:strings.IndexByte(c, '"')]
		}
		for _, n := range nodes[c] {
			base := 18 + 10*frac(n)
			switch n {
			case naHotPairA:
				base = 58
			case naHotPairB:
				base = 50
			}
			l := map[string]string{"node": n}
			s := metrics.Series{Labels: l}
			for t := start; t <= end+0.5; t += step.Seconds() {
				s.Points = append(s.Points, [2]float64{t, base * wobble(n+"ha", t)})
			}
			out = append(out, s)
		}
		return out, true
	case strings.Contains(q, "deriv(volume_size_used"):
		for _, v := range m.E.NAVols {
			if v.Volume == "vol_ora_redo_fill" {
				out = append(out, flat(map[string]string{"cluster": v.Cluster, "svm": v.SVM, "volume": v.Volume}, naFillGrowth))
			}
		}
		return out, true
	case strings.Contains(q, "volume_guarantee_footprint"):
		for _, v := range m.E.NAVols {
			if v.Cluster != naOverCluster {
				continue // stock Harvest elsewhere: not read
			}
			fpb := 0.0
			if v.Volume == "vol_sap_thick" || v.Volume == "vol_sql_log_fill" {
				fpb = float64(v.Size)
			}
			out = append(out, flat(map[string]string{"cluster": v.Cluster, "svm": v.SVM, "volume": v.Volume}, fpb))
		}
		return out, true
	case strings.Contains(q, "aggr_logical_used_wo_snapshots"), strings.Contains(q, "aggr_physical_used_wo_snapshots"):
		logical := strings.Contains(q, "logical")
		seen := map[string]bool{}
		for _, v := range m.E.NAVols {
			if seen[v.Cluster+"/"+v.Aggr] {
				continue
			}
			seen[v.Cluster+"/"+v.Aggr] = true
			phys := float64(dTiB)
			x := phys
			if logical {
				x = phys * (1.5 + 1.5*frac(v.Aggr+v.Cluster))
			}
			out = append(out, flat(map[string]string{"cluster": v.Cluster, "aggr": v.Aggr}, x))
		}
		return out, true
	}
	return nil, false
}
