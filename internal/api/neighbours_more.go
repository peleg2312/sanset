package api

// Noisy neighbours on NetApp aggregates and MDS ISLs (docs/neighbours.md).
//
//   - Aggregate: the ONTAP volumes on it (Harvest volume_labels). Under
//     stress at the headroom warning level (85% of the optimal point). Greedy
//     and victims by the same rules as storage groups: volume ops (the sum of
//     its LUNs) and write latency against its normal.
//   - ISL: the ESXi hosts on the switch whose zoned targets log in on another
//     switch of the same fabric. SANset reads no FSPF routes, so every ISL of
//     the switch counts for them. Under stress at the port warning level
//     (utilisation) or the TxWait warning level. Greedy: the host's switch
//     port utilisation grew; victim: its VMs' write latency against normal.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// loadMoreNeighbours reads the ONTAP and fabric numbers into d. Errors are
// added through add; a missing source just leaves its resources out.
func (s *Server) loadMoreNeighbours(ctx context.Context, t *topology.Snapshot, d *neighbourData, add func(error, string)) {
	three := func(l map[string]string) string { return l["cluster"] + "\x00" + l["svm"] + "/" + l["volume"] }
	sp := func(l map[string]string) string { return l["instance"] + "\x00" + l["port"] }
	var aggrOf map[string]float64
	var ports []topology.FabricPort
	var cross *topology.ISLHosts
	var util, utilNorm map[string]float64
	var volIO, volIONorm map[string]float64
	var e [13]error
	parallel(
		func() {
			// Fallback: a volume whose LUN ops are missing or lower (a
			// poller without the LUN object, NFS on the same volume) counts
			// by its own volume ops.
			volIO, e[11] = s.instant(ctx, `max by (cluster, svm, volume) (avg_over_time(volume_total_ops[15m]))`, three)
		},
		func() {
			volIONorm, e[12] = s.instant(ctx, `max by (cluster, svm, volume) (quantile_over_time(0.5, volume_total_ops[7d]))`, three)
		},
		func() {
			d.naIO, e[0] = s.instant(ctx, "sum by (cluster, svm, volume) ("+naLUNOnce("avg_over_time", "lun_total_ops", "", "15m")+")", three) // each LUN once (two pollers)
		},
		func() {
			d.naIONorm, e[1] = s.instant(ctx, "sum by (cluster, svm, volume) (max by ("+naLUNBy+") "+naOps(func(m string) string { return "quantile_over_time(0.5, " + m + "[7d])" })+")", three)
		},
		func() {
			// Harvest LUN latency is in microseconds.
			d.naLat, e[2] = s.instant(ctx, `max by (cluster, svm, volume) ((avg_over_time(lun_avg_write_latency[15m]) or avg_over_time(lun_average_write_latency[15m]))) / 1000`, three)
		},
		func() {
			aggrOf, e[3] = s.instant(ctx, `max by (cluster, svm, volume, aggr) (last_over_time(volume_labels[2h]))`, func(l map[string]string) string {
				return l["cluster"] + "\x00" + l["svm"] + "/" + l["volume"] + "\x00" + l["aggr"]
			})
		},
		func() {
			d.aggrHead, e[4] = s.instant(ctx, `max by (cluster, aggr) (avg_over_time(headroom_aggr_current_utilization[15m]) / avg_over_time(headroom_aggr_optimal_point_utilization[15m])) * 100`,
				func(l map[string]string) string { return l["cluster"] + "\x00" + l["aggr"] })
		},
		func() { ports, e[5] = t.FabricPorts(ctx) },
		func() { cross, e[6] = t.CrossingHosts(ctx) },
		func() {
			util, e[7] = s.instant(ctx, `max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio[15m]))`, sp)
		},
		func() {
			utilNorm, e[8] = s.instant(ctx, `max by (instance, port) (quantile_over_time(0.5, sanset_mds_port_utilization_ratio[7d]))`, sp)
		},
		func() {
			d.islTxWait, e[9] = s.instant(ctx, "max by (instance, port) ("+counterInc("sanset_mds_port_txwait_total", "", "15m")+")", sp)
		},
	)
	for i, n := range []string{"NetApp volume ops", "NetApp volume normal ops", "NetApp volume latency", "NetApp volume aggregates", "NetApp aggregate headroom",
		"switch ports", "hosts behind ISLs", "switch port utilisation", "switch port normal utilisation", "ISL TxWait"} {
		add(e[i], n)
	}
	add(e[11], "NetApp volume ops (volume)")
	add(e[12], "NetApp volume normal ops (volume)")
	d.naIO, d.naIONorm = volOpsFallback(d.naIO, volIO), volOpsFallback(d.naIONorm, volIONorm)
	d.naAggr = map[string][]string{}
	for k := range aggrOf {
		if i := strings.LastIndex(k, "\x00"); i > 0 {
			d.naAggr[k[:i]] = topology.SplitAggrs(k[i+1:])
		}
	}
	d.naNorm = map[string]float64{}
	if st, err := s.stored(); err == nil && st.kinds["ontap"] {
		for k, v := range st.obj {
			if rest, ok := strings.CutPrefix(k, "ontap\x00"); ok {
				d.naNorm[rest] = v
			}
		}
	} else if len(d.naIO) > 0 {
		d.naNorm, e[10] = s.instant(ctx, `max by (cluster, svm, volume) ((quantile_over_time(0.5, lun_avg_write_latency[7d]) or quantile_over_time(0.5, lun_average_write_latency[7d]))) / 1000`, three)
		add(e[10], "NetApp volume normal latency")
	}
	d.portUtil, d.portUtilNorm = toPct(util), toPct(utilNorm)
	for k, v := range d.islTxWait {
		d.islTxWait[k] = ticksPct(v)
	}
	d.islPorts = map[string]string{}
	islPC := map[string]bool{}
	for _, p := range ports {
		if topology.IsPortChannel(p.Port) && portKind(p) == topology.KindISL {
			islPC[p.Switch+"/"+p.Port] = true
		}
	}
	for _, p := range ports {
		// One row per link: an ISL port-channel's members carry its traffic.
		if portKind(p) == topology.KindISL && !islPC[p.Switch+"/"+p.Channel] {
			d.islPorts[p.Switch+"\x00"+p.Port] = p.Fabric
		}
	}
	if cross == nil {
		return
	}
	d.crossing = cross.Hosts
	// VM latency only when an ISL is busy: it reads every VM.
	busy := map[string]bool{}
	for k := range d.islPorts {
		if islBusy(*d, k) {
			sw, _, _ := strings.Cut(k, "\x00")
			busy[sw] = true
		}
	}
	if len(busy) == 0 {
		return
	}
	vmLat, err := s.instant(ctx, `max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms[15m]))`, vmKeyOf)
	add(err, "VM latency")
	st, _ := s.stored()
	d.hostLat, d.hostNorm = map[string]float64{}, map[string]float64{}
	seen := map[string]bool{}
	for _, h := range cross.Hosts {
		hk := h.VC + "/" + h.Host
		if !busy[h.Switch] || seen[hk] {
			continue
		}
		seen[hk] = true
		var now, norm float64
		var n int
		for _, vm := range cross.VMs[hk] {
			k := vmKey(h.VC, vm)
			v, ok := vmLat[k]
			if !ok || st == nil {
				continue
			}
			nv, ok := st.vmW[k]
			if !ok {
				continue
			}
			now, norm, n = now+v, norm+nv, n+1
		}
		if n > 0 {
			d.hostLat[h.VC+"\x00"+h.Host] = now / float64(n)
			d.hostNorm[h.VC+"\x00"+h.Host] = norm / float64(n)
		}
	}
}

// toPct turns 0-1 ratios into percent.
func toPct(m map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[k] = v * 100
	}
	return out
}

func islBusy(d neighbourData, k string) bool {
	return d.portUtil[k] >= lim().PortWarn || d.islTxWait[k] >= lim().TxWaitWarn
}

// aggrNeighbours builds one resource per ONTAP aggregate (cluster + name).
func aggrNeighbours(d neighbourData, out *neighboursResp, build func(Resource, []Consumer) (Resource, bool),
	member func(kind, key string, lat, norm, io, ioNorm map[string]float64) Consumer) []Resource {
	byAggr := map[string][]Consumer{}
	for k := range d.naIO {
		aggrs := d.naAggr[k]
		if len(aggrs) == 0 {
			continue
		}
		c := member("navol", k, d.naLat, d.naNorm, d.naIO, d.naIONorm)
		for _, a := range aggrs { // a FlexGroup's I/O touches each of its aggregates
			byAggr[c.System+"\x00"+a] = append(byAggr[c.System+"\x00"+a], c)
		}
	}
	out.Aggrs = len(byAggr)
	var rs []Resource
	for k, members := range byAggr {
		cl, a, _ := strings.Cut(k, "\x00")
		var st *Stress
		if h, ok := d.aggrHead[k]; ok {
			st = &Stress{Label: "Headroom used", Unit: "%", Now: round2(h), Warn: h >= headWarn, Bad: h >= headBad,
				Note: "Headroom: how far the aggregate is along its latency/throughput curve; 100% is the optimal point."}
		}
		if r, keep := build(Resource{Kind: "aggr", Platform: "ontap", System: cl, ID: a, Stress: st}, members); keep {
			rs = append(rs, r)
		}
	}
	return rs
}

// islNeighbours builds one resource per busy ISL port (switch + port).
func islNeighbours(d neighbourData, out *neighboursResp, build func(Resource, []Consumer) (Resource, bool)) []Resource {
	out.ISLs = len(d.islPorts)
	// Hosts per switch, with their busiest port on it.
	type hp struct{ util, norm float64 }
	bySwitch := map[string]map[string]*hp{}
	for _, h := range d.crossing {
		pk := h.Switch + "\x00" + h.Port
		if bySwitch[h.Switch] == nil {
			bySwitch[h.Switch] = map[string]*hp{}
		}
		hk := h.VC + "\x00" + h.Host
		x := bySwitch[h.Switch][hk]
		if x == nil {
			x = &hp{}
			bySwitch[h.Switch][hk] = x
		}
		if u := d.portUtil[pk]; u > x.util {
			x.util, x.norm = u, d.portUtilNorm[pk]
		}
	}
	var rs []Resource
	keys := make([]string, 0, len(d.islPorts))
	for k := range d.islPorts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !islBusy(d, k) {
			continue
		}
		sw, port, _ := strings.Cut(k, "\x00")
		u, tw := d.portUtil[k], d.islTxWait[k]
		st := &Stress{Label: "ISL busy", Unit: "%", Now: round2(u), Warn: u >= lim().PortWarn || tw >= lim().TxWaitWarn, Bad: u >= lim().PortBad,
			Note: "Hosts on this switch zoned to targets on another switch. SANset reads no FSPF routes, so it cannot tell which ISL each host uses: every ISL of the switch counts."}
		if tw >= lim().TxWaitWarn {
			st.Note = fmt.Sprintf("TxWait %.1f%% of the time: the switch at the other end is slow to take frames. ", tw) + st.Note
		}
		var members []Consumer
		for hk, x := range bySwitch[sw] {
			vc, host, _ := strings.Cut(hk, "\x00")
			members = append(members, Consumer{Kind: "host", System: vc, ID: host, Unit: "%", IOPS: round2(x.util), IOPSNormal: round2(x.norm),
				LatMs: round2(d.hostLat[hk]), LatNormal: round2(d.hostNorm[hk])})
		}
		sort.Slice(members, func(i, j int) bool { return members[i].System+members[i].ID < members[j].System+members[j].ID })
		if r, keep := build(Resource{Kind: "isl", Platform: "mds", System: sw, Fabric: d.islPorts[k], ID: port, Stress: st}, members); keep {
			rs = append(rs, r)
		}
	}
	return rs
}

// volOpsFallback is the LUN sum per volume, raised to the volume's own ops
// where those are higher or the LUN ops are missing.
func volOpsFallback(lun, vol map[string]float64) map[string]float64 {
	if lun == nil && len(vol) > 0 {
		lun = map[string]float64{}
	}
	for k, v := range vol {
		if v > lun[k] {
			lun[k] = v
		}
	}
	return lun
}
