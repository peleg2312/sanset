package api

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// Per target port on the path. A LUN is reached through several array target
// ports (4 NetApp FC LIFs, 2-4 PowerMax front-end ports); one slow or busy
// port among several slows only the share of I/O that goes through it, so the
// pages show latency, busy % and MB/s per port and say "1 of 4 busy".
//
// Metric names (Harvest FcpLif and Fcp RestPerf templates, conf/restperf/9.12.0
// fcp_lif.yaml and fcp.yaml in github.com/NetApp/harvest; ZAPI and cmperf
// spell the same names): fcp_lif_avg_latency, _avg_read_latency,
// _avg_write_latency (µs), fcp_lif_read_data and _write_data (B/s), labels
// lif, svm, node, port; fcp_util_percent and fcp_avg_*_latency per node port.
// Older or renamed variants are read too (average_*, total_data), and the
// node port's own latency stands in when the LIF object is off. PowerMax: the
// FEPort category's PercentBusy, HostMBs and, when Unisphere sends them
// (a guess for older releases), ResponseTime and its read/write forms.

// TargetPortHealth is one array target port a VM, LUN or host reaches.
type TargetPortHealth struct {
	Platform string // netapp | powermax
	System   string // ONTAP cluster or PowerMax serial
	Name     string // LIF name or front-end port id (FA-1D:4)
	Sub      string // where it sits: "ntap-01 0e", or ""
	WWPN     string
	Fabric   string
	// The port's own numbers, last 15 minutes. Latency is nil where the
	// source sends none (no FcpLif object, no per-port PowerMax latency).
	LatMs, ReadMs, WriteMs *float64
	Busy                   *float64 // %
	MBps                   *float64
	BusyWarn, BusyBad      float64
	// The MDS port this target logs in on (array side).
	Switch, SwitchPort string   `json:",omitempty"`
	MDSUtil            *float64 // 0..1
	MDSTxWait          *float64 // %
	State              string   // ok | warn | bad | nodata
	Slow               bool     // latency alone puts it off (not busy)
	// Of: how many target ports of this platform and system the answer
	// lists, so "1 of 4" can be said without counting in the browser.
	Of int
	// Node: the NetApp node the LIF is on now (home node when Harvest gives
	// no current one). ALUA: optimized | non-optimized for the LUNs behind
	// it, "" when not known or when its LUNs disagree.
	Node string `json:",omitempty"`
	ALUA string `json:",omitempty"`
}

// PortPerf is what the pages show: the ports and the one-line call-outs.
type PortPerf struct {
	Ports []TargetPortHealth
	Notes []string
}

type perfRead func(q string, key func(map[string]string) string) map[string]float64

// targetPortsOf lists the array target ports reached by the paths: NetApp
// LIFs Harvest names, PowerMax ports Unisphere names. Others carry no
// per-port numbers and are left out.
func targetPortsOf(paths []topology.PathRow) []TargetPortHealth {
	seen := map[string]int{}
	var out []TargetPortHealth
	for _, p := range paths {
		for _, t := range p.Targets {
			if t.WWPN == "" {
				continue
			}
			if i, ok := seen[t.WWPN]; ok {
				if out[i].ALUA != t.ALUA {
					out[i].ALUA = "" // its LUNs sit on different nodes: no one answer
				}
				continue
			}
			var x TargetPortHealth
			switch {
			case t.FEPort != "" && t.Array != "":
				x = TargetPortHealth{Platform: "powermax", System: t.Array, Name: t.FEPort, BusyWarn: lim().FEBusyWarn, BusyBad: lim().FEBusyBad}
			case t.LIF != "" && t.Cluster != "":
				x = TargetPortHealth{Platform: "netapp", System: t.Cluster, Name: t.LIF, Sub: strings.TrimSpace(t.HomeNode + " " + t.HomePort),
					BusyWarn: fcpUtilWarn, BusyBad: fcpUtilBad}
			default:
				continue
			}
			seen[t.WWPN] = len(out)
			if x.Platform == "netapp" {
				x.Node, x.ALUA = cmp.Or(t.Node, t.HomeNode), t.ALUA
			}
			x.WWPN, x.Fabric, x.Switch, x.SwitchPort = t.WWPN, cmp.Or(t.Fabric, p.Fabric), t.Switch, t.SwitchPort
			out = append(out, x)
		}
	}
	return out
}

func sum2(a, b map[string]float64, k string) *float64 {
	x, ok1 := a[k]
	y, ok2 := b[k]
	if !ok1 && !ok2 {
		return nil
	}
	v := x + y
	return &v
}

// readTargetPorts fills the ports' latency, busy % and MB/s. read must be
// safe to call from several goroutines.
func readTargetPorts(read perfRead, ports []TargetPortHealth) []TargetPortHealth {
	var na, pm []int
	for i := range ports {
		if ports[i].Platform == "netapp" {
			na = append(na, i)
		} else {
			pm = append(pm, i)
		}
	}
	var fns []func()
	if len(na) > 0 {
		fns = append(fns, func() { readLIFs(read, ports, na) })
	}
	if len(pm) > 0 {
		fns = append(fns, func() { readFEPorts(read, ports, pm) })
	}
	all(fns...)
	return ports
}

func readLIFs(read perfRead, ports []TargetPortHealth, idx []int) {
	var cl, lifs, nodes []string
	for _, i := range idx {
		cl, lifs = append(cl, ports[i].System), append(lifs, ports[i].Name)
		if n, _, ok := strings.Cut(ports[i].Sub, " "); ok {
			nodes = append(nodes, n)
		}
	}
	ls := fmt.Sprintf("cluster=~%s,lif=~%s", metricRE(uniq(cl)), metricRE(uniq(lifs)))
	by := "max by (cluster, lif) "
	key := func(l map[string]string) string { return l["cluster"] + "/" + l["lif"] }
	win := func(names string) string { return "{__name__=~\"" + names + "\"," + ls + "}" }
	var lat, rd, wr, rdata, wdata, tdata, where map[string]float64
	var putil, plat map[string]float64
	all(
		func() {
			lat = read(by+"(avg_over_time("+win("fcp_lif_avg_latency|fcp_lif_average_latency")+"[15m])) / 1000", key)
		},
		func() {
			rd = read(by+"(avg_over_time("+win("fcp_lif_avg_read_latency|fcp_lif_average_read_latency")+"[15m])) / 1000", key)
		},
		func() {
			wr = read(by+"(avg_over_time("+win("fcp_lif_avg_write_latency|fcp_lif_average_write_latency")+"[15m])) / 1000", key)
		},
		func() { rdata = read("sum by (cluster, lif) (avg_over_time("+win("fcp_lif_read_data")+"[15m]))", key) },
		func() { wdata = read("sum by (cluster, lif) (avg_over_time("+win("fcp_lif_write_data")+"[15m]))", key) },
		func() { tdata = read("sum by (cluster, lif) (avg_over_time("+win("fcp_lif_total_data")+"[15m]))", key) },
		// Which node port each LIF is on now (it may have moved off its home port): the series' labels.
		func() {
			where = read("max by (cluster, lif, node, port) (last_over_time("+win("fcp_lif_total_ops|fcp_lif_avg_latency|fcp_lif_read_ops")+"[1h]))",
				func(l map[string]string) string {
					return l["cluster"] + "/" + l["lif"] + "\x00" + l["node"] + "\x00" + l["port"]
				})
		},
	)
	// The node port: busy %, and its own latency when the LIF object is off.
	nodeOf := map[string][2]string{} // cluster/lif -> node, port
	for k := range where {
		id, rest, _ := strings.Cut(k, "\x00")
		np := strings.SplitN(rest, "\x00", 2)
		if len(np) == 2 && np[0] != "" && np[1] != "" {
			nodeOf[id] = [2]string{np[0], np[1]}
		}
	}
	for _, i := range idx {
		if _, ok := nodeOf[ports[i].System+"/"+ports[i].Name]; !ok {
			if n, p, ok := strings.Cut(ports[i].Sub, " "); ok {
				nodeOf[ports[i].System+"/"+ports[i].Name] = [2]string{n, p}
				nodes = append(nodes, n)
			}
		}
	}
	for _, v := range nodeOf {
		nodes = append(nodes, v[0])
	}
	if len(nodes) > 0 {
		ns := fmt.Sprintf("cluster=~%s,node=~%s", metricRE(uniq(cl)), metricRE(uniq(nodes)))
		pk := func(l map[string]string) string { return nodePortKey(l["cluster"], l["node"], l["port"]) }
		pby := "max by (cluster, node, port) "
		all(
			// fcp_util_percent is the larger of fcp_read_percent and fcp_write_percent
			// (Harvest's Fcp plugin, only for a port with a numeric speed): the max of
			// the three names gives the same number where one or two are missing.
			func() {
				putil = read(pby+"(avg_over_time({__name__=~\"fcp_util_percent|fcp_read_percent|fcp_write_percent\","+ns+"}[15m]))", pk)
			},
			func() {
				plat = read(pby+"(avg_over_time({__name__=~\"fcp_avg_read_latency|fcp_avg_write_latency|fcp_average_read_latency|fcp_average_write_latency\","+ns+"}[15m])) / 1000", pk)
			},
		)
	}
	for _, i := range idx {
		p := &ports[i]
		id := p.System + "/" + p.Name
		p.LatMs, p.ReadMs, p.WriteMs = ptr(lat, id), ptr(rd, id), ptr(wr, id)
		if p.LatMs == nil && (p.ReadMs != nil || p.WriteMs != nil) {
			v := math.Max(deref(p.ReadMs), deref(p.WriteMs))
			p.LatMs = &v
		}
		if b := sum2(rdata, wdata, id); b != nil {
			v := *b / 1e6
			p.MBps = &v
		} else if t := ptr(tdata, id); t != nil {
			v := *t / 1e6
			p.MBps = &v
		}
		if np, ok := nodeOf[id]; ok {
			p.Sub = np[0] + " " + np[1]
			k := nodePortKey(p.System, np[0], np[1])
			p.Busy = ptr(putil, k)
			if p.LatMs == nil {
				p.LatMs = ptr(plat, k) // the node port's latency, shared by its LIFs
			}
		}
	}
}

// nodePortKey keys a node port the same from fcp_lif (port "1a") and fcp
// (Harvest strips a "port." prefix itself, but a template may not) series.
func nodePortKey(cluster, node, port string) string {
	port = strings.ToLower(strings.TrimSpace(port))
	port = strings.TrimPrefix(port, "port.")
	return cluster + "/" + strings.ToLower(strings.TrimSpace(node)) + "/" + port
}

func readFEPorts(read perfRead, ports []TargetPortHealth, idx []int) {
	var arr, ids []string
	for _, i := range idx {
		arr, ids = append(arr, ports[i].System), append(ids, ports[i].Name)
	}
	sel := fmt.Sprintf("array=~%s,id=~%s", metricRE(uniq(arr)), metricRE(uniq(ids)))
	key := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	by := "max by (array, id) "
	win := func(names string) string { return "{__name__=~\"" + names + "\"," + sel + "}" }
	var busy, rt, rrt, wrt, mbs, mbr, mbw map[string]float64
	all(
		func() { busy = read(by+"(avg_over_time("+win("sanset_powermax_fe_port_percent_busy")+"[15m]))", key) },
		func() { rt = read(by+"(avg_over_time("+win("sanset_powermax_fe_port_response_time")+"[15m]))", key) },
		func() {
			rrt = read(by+"(avg_over_time("+win("sanset_powermax_fe_port_read_response_time")+"[15m]))", key)
		},
		func() {
			wrt = read(by+"(avg_over_time("+win("sanset_powermax_fe_port_write_response_time")+"[15m]))", key)
		},
		func() { mbs = read(by+"(avg_over_time("+win("sanset_powermax_fe_port_host_mbs")+"[15m]))", key) },
		// Some Unisphere releases send MBRead and MBWritten for a port but no MBs.
		func() { mbr = read(by+"(avg_over_time("+win("sanset_powermax_fe_port_mb_read")+"[15m]))", key) },
		func() { mbw = read(by+"(avg_over_time("+win("sanset_powermax_fe_port_mb_written")+"[15m]))", key) },
	)
	for _, i := range idx {
		p := &ports[i]
		id := p.System + "/" + p.Name
		p.Busy, p.LatMs, p.ReadMs, p.WriteMs, p.MBps = ptr(busy, id), ptr(rt, id), ptr(rrt, id), ptr(wrt, id), ptr(mbs, id)
		if p.MBps == nil {
			p.MBps = sum2(mbr, mbw, id)
		}
		if p.LatMs == nil && (p.ReadMs != nil || p.WriteMs != nil) {
			v := math.Max(deref(p.ReadMs), deref(p.WriteMs))
			p.LatMs = &v
		}
	}
}

// attachMDS adds the MDS port each target logs in on: utilisation 0..1 and
// TxWait % from the maps the page already read (key switch/port).
func attachMDS(ports []TargetPortHealth, util, txwait map[string]float64) {
	for i := range ports {
		if ports[i].Switch == "" {
			continue
		}
		k := ports[i].Switch + "/" + ports[i].SwitchPort
		ports[i].MDSUtil, ports[i].MDSTxWait = ptr(util, k), ptr(txwait, k)
	}
}

// judgePorts sets each port's State: busy at or past its limits, or latency
// at least SlowMs and SlowRatio times its peers' median (the other ports of
// the same system). Also Of.
func judgePorts(ports []TargetPortHealth) {
	groups := map[string][]int{}
	for i := range ports {
		k := ports[i].Platform + "/" + ports[i].System
		groups[k] = append(groups[k], i)
	}
	for _, idx := range groups {
		for _, i := range idx {
			p := &ports[i]
			p.Of = len(idx)
			p.State = "nodata"
			if p.Busy != nil {
				p.State = "ok"
				switch {
				case *p.Busy >= p.BusyBad:
					p.State = "bad"
				case *p.Busy >= p.BusyWarn:
					p.State = "warn"
				}
			}
			if p.LatMs != nil {
				if p.State == "nodata" {
					p.State = "ok"
				}
				if *p.LatMs >= lim().SlowMs {
					var peers []float64
					for _, j := range idx {
						if j != i && ports[j].LatMs != nil {
							peers = append(peers, *ports[j].LatMs)
						}
					}
					rel := true // no peer to compare with: the absolute limit decides
					if len(peers) > 0 {
						sort.Float64s(peers)
						rel = *p.LatMs >= lim().SlowRatio*math.Max(peers[len(peers)/2], 0.1)
					}
					if rel && p.State != "bad" {
						p.State = "bad"
						p.Slow = p.Busy == nil || *p.Busy < p.BusyWarn
					}
				}
			}
		}
	}
}

func portNoun(platform string, n int) string {
	if platform == "netapp" {
		return plural2(n, "NetApp LIF", "NetApp LIFs")
	}
	return plural2(n, "PowerMax front-end port", "PowerMax front-end ports")
}

// portDetail is "lif_fc_b2 92%" or, for a port slow without being busy,
// "lif_fc_b2 14 ms".
func portDetail(p TargetPortHealth) string {
	if p.Slow || p.Busy == nil || *p.Busy < p.BusyWarn {
		return fmt.Sprintf("%s %s", p.Name, msText(p.LatMs))
	}
	return fmt.Sprintf("%s %s", p.Name, pctText(p.Busy))
}

// portNotes is the one-line call-out per system with two or more ports:
// "1 of 4 NetApp LIFs busy (lif_fc_b2 92%)", or "all 4 ... busy" when every
// one is. Nothing when all are fine or the system has one port.
func portNotes(ports []TargetPortHealth) []string {
	groups := map[string][]TargetPortHealth{}
	var order []string
	for _, p := range ports {
		k := p.Platform + "/" + p.System
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], p)
	}
	var out []string
	for _, k := range order {
		g := groups[k]
		if len(g) < 2 {
			continue
		}
		var off []TargetPortHealth
		for _, p := range g {
			if p.State == "bad" || p.State == "warn" {
				off = append(off, p)
			}
		}
		if len(off) == 0 {
			continue
		}
		sort.Slice(off, func(i, j int) bool {
			return deref(off[i].Busy)+deref(off[i].LatMs) > deref(off[j].Busy)+deref(off[j].LatMs)
		})
		word := "busy"
		if off[0].Slow {
			word = "slow"
		}
		// One short line, the worst port only: the page lists the rest in a
		// table on request (a VM on many LIFs got a long run of names).
		worst := portDetail(off[0])
		if len(off) == 1 {
			out = append(out, fmt.Sprintf("1 of %d %s %s (%s)", len(g), portNoun(g[0].Platform, len(g)), word, worst))
		} else if len(off) == len(g) {
			out = append(out, fmt.Sprintf("all %d %s %s, worst %s", len(g), portNoun(g[0].Platform, len(g)), word, worst))
		} else {
			out = append(out, fmt.Sprintf("%d of %d %s %s, worst %s", len(off), len(g), portNoun(g[0].Platform, len(g)), word, worst))
		}
	}
	return out
}

// portPerfOf reads, judges and describes the target ports of paths. mds are
// the util (0..1) and TxWait (%) maps the caller read for the paths' switch
// ports, or nil.
func portPerfOf(read perfRead, paths []topology.PathRow, util, txwait map[string]float64) *PortPerf {
	ports := targetPortsOf(paths)
	if len(ports) == 0 {
		return &PortPerf{Ports: []TargetPortHealth{}}
	}
	ports = readTargetPorts(read, ports)
	attachMDS(ports, util, txwait)
	judgePorts(ports)
	sort.SliceStable(ports, func(i, j int) bool {
		a, b := ports[i], ports[j]
		if a.Platform != b.Platform {
			return a.Platform < b.Platform
		}
		if a.System != b.System {
			return a.System < b.System
		}
		return a.Name < b.Name
	})
	return &PortPerf{Ports: ports, Notes: portNotes(ports)}
}

// hostPortPerf answers the host page: the target ports its VMs' paths reach
// (one VM per datastore LUN, at most 6, so the read stays small).
func (s *Server) hostPortPerf(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	ctx := r.Context()
	d, err := t.Host(ctx, r.PathValue("vc"), r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	var paths []topology.PathRow
	seen := map[string]bool{}
	for _, v := range d.VMList {
		if len(seen) >= 6 {
			break
		}
		if !v.FC || seen[v.DatastoreNAA] {
			continue
		}
		seen[v.DatastoreNAA] = true
		rows, err := t.VMPath(ctx, d.VC, v.Name)
		if err != nil {
			return nil, err
		}
		for _, p := range rows {
			if p.Host == d.Name {
				paths = append(paths, p)
			}
		}
	}
	if s.Metrics == nil {
		return &PortPerf{Ports: []TargetPortHealth{}}, nil
	}
	read := func(q string, key func(map[string]string) string) map[string]float64 {
		m, _ := s.instant(ctx, q, key)
		return m
	}
	var sws, pts []string
	for _, p := range targetPortsOf(paths) {
		if p.Switch != "" {
			sws, pts = append(sws, p.Switch), append(pts, p.SwitchPort)
		}
	}
	var util, tw map[string]float64
	if len(sws) > 0 {
		sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
		key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
		util = read("max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", key)
		tw = read("max by (instance, port) ("+counterInc("sanset_mds_port_txwait_total", sel, "15m")+")", key)
		for k, v := range tw {
			tw[k] = min(v*txwaitTick/window*100, 100)
		}
	}
	return portPerfOf(read, paths, util, tw), nil
}

// tportItems are the diagnosis step "Array target ports": one item per port.
func tportItems(ports []TargetPortHealth) []DiagItem {
	var out []DiagItem
	for _, p := range ports {
		busy := limitCheck("Busy", "%", p.Busy, nil, p.BusyWarn, p.BusyBad)
		lat := Check{Label: "Latency", Unit: "ms", Now: p.LatMs, State: "nodata"}
		if p.LatMs != nil {
			lat.State = "ok"
			if p.Slow || p.State == "bad" && *p.LatMs >= lim().SlowMs {
				lat.State = "bad"
				lat.Note = "far above the other ports of the same array"
			}
		} else {
			lat.Note = "this source sends no per-port latency"
		}
		cs := []Check{busy, lat, {Label: "Throughput", Unit: "MB/s", Now: p.MBps, State: stateOf(p.MBps)}}
		if p.MDSUtil != nil {
			u := *p.MDSUtil * 100
			cs = append(cs, limitCheck("MDS port utilisation", "%", &u, nil, lim().PortWarn, lim().PortBad))
		}
		if p.MDSTxWait != nil {
			cs = append(cs, limitCheck("MDS port TxWait", "%", p.MDSTxWait, nil, lim().TxWaitWarn, lim().TxWaitBad))
		}
		sub := portNoun(p.Platform, 1) + ", " + arrayName(p.System)
		if p.Sub != "" {
			sub += ", " + p.Sub
		}
		out = append(out, DiagItem{Name: p.Name, Sub: sub, Fabric: p.Fabric, Checks: cs})
	}
	return out
}

// targetPortVerdict: the VM is slow and one (or some) of the N target ports
// of its array is busy or slow while the others are fine: "port-one-of-n",
// the I/O share through that port suffers (a path or zoning imbalance, or a
// LIF/port someone else loads); or every port is: "port-all-busy", the array
// side as a whole. platform limits it to one array kind. Not called for a
// system with one port.
func targetPortVerdict(d *Diagnosis, platform string, set func(key, code, title, detail string, next ...string)) {
	if !d.VM.Slow {
		return
	}
	groups := map[string][]TargetPortHealth{}
	var keys []string
	for _, p := range d.tports {
		if p.Platform != platform {
			continue
		}
		k := p.System
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], p)
	}
	sort.Strings(keys)
	for _, k := range keys {
		g := groups[k]
		if len(g) < 2 {
			continue
		}
		var bad, fine []TargetPortHealth
		for _, p := range g {
			switch p.State {
			case "bad":
				bad = append(bad, p)
			case "ok":
				fine = append(fine, p)
			}
		}
		if len(bad) == 0 {
			continue
		}
		sort.Slice(bad, func(i, j int) bool {
			return deref(bad[i].Busy)+deref(bad[i].LatMs) > deref(bad[j].Busy)+deref(bad[j].LatMs)
		})
		worst := bad[0]
		what := fmt.Sprintf("%s %s", worst.Name, pctText(worst.Busy))
		if worst.Slow || worst.Busy == nil {
			what = fmt.Sprintf("%s %s", worst.Name, msText(worst.LatMs))
		}
		nm := portNoun(platform, len(g))
		next := []string{
			"Check the ESXi path policy is round robin over every path (docs/multipath.md): an unbalanced policy loads one port.",
			"Find what else uses that port in the array: other hosts zoned to it, a replication or backup job.",
		}
		if platform == "netapp" {
			next[1] = "Check where the LIF lives: another LIF or a migrated one on the same node port, and the node port's speed and errors (fcp_util_percent)."
		}
		switch {
		case len(bad) == len(g):
			set("tport", "port-all-busy", fmt.Sprintf("All %d %s are busy or slow (worst %s)", len(g), nm, what),
				fmt.Sprintf("Every target port this VM's paths use on %s is past its limit, so adding paths would not help: the array side is short of port capacity.", arrayName(k)),
				"Spread the load over more target ports: more LIFs or ports in the zones, or move busy hosts to other ports.",
				"Check what drives the load on the array (noisy neighbours below).")
		case len(fine) > 0:
			det := fmt.Sprintf("Port %s is %s", worst.Name, pctText(worst.Busy))
			if worst.Slow || worst.Busy == nil {
				det = fmt.Sprintf("Port %s answers in %s", worst.Name, msText(worst.LatMs))
			}
			set("tport", "port-one-of-n", fmt.Sprintf("%d of %d %s %s: %s", len(bad), len(g), nm, map[bool]string{true: "slow", false: "busy"}[worst.Slow || worst.Busy == nil], what),
				fmt.Sprintf("%s, while the other %d on %s are fine (%s). I/O through this port waits; the rest is normal.", det, len(fine), arrayName(k), pctText(fine[0].Busy)),
				next...)
		}
	}
}
