package api

import (
	"fmt"
	"sort"
	"strings"
)

// Inside the ONTAP node: where in the array the LUN's time goes when the
// delay centers do not already say it (docs/diagnosis.md, "Inside the NetApp
// node"). Every metric is one Harvest exports with its default templates
// (docs/vendor/harvest.md, "Inside the node"): node CPU and its domains
// (SystemNode), consistency points (WAFL), aggregate disk busy (Disk, with
// Harvest's Aggregator and Max plugins), FC port link errors (FcpPort),
// SnapMirror transfers (SnapMirror) and the other volumes on the aggregate
// (Volume). One query per metric family, filtered to the VM's clusters,
// nodes and aggregates.

// Limits.
const (
	naCPUWarn, naCPUBad       = 75.0, 90.0 // node CPU busy, %
	naKahunaWarn, naKahunaBad = 50.0, 80.0 // kahuna domain, % (serialized: one thread at a time)
	naDomRise                 = 10.0       // a CPU domain this many points over its normal "grew"
	naB2BWarn, naB2BBad       = 2.0, 10.0  // back-to-back CPs, % of all CPs
	naDiskWarn, naDiskBad     = 50.0, 70.0 // aggregate's average disk busy, %
	naDiskMaxWarn, naDiskMax  = 60.0, 80.0 // aggregate's busiest disk, %
	naDiskSkew                = 2.0        // busiest disk at this many times the average: one slow disk
	naFcpErrWarn, naFcpErrBad = 1.0, 5.0   // FC port link errors in the worst poll of the last hour
	naNeighbourX              = 2.0        // a volume at this many times its normal IOPS
	naNeighbourMore           = 2000.0     // ... and at least this many IOPS more
)

// naDeep is what the inside-the-node queries return.
type naDeep struct {
	cpuBusy           map[string]float64 // cluster/node -> %
	dom, domNorm      map[string]float64 // cluster/node/domain -> %
	cpCount           map[string]float64 // cluster/node/cp type -> CPs per poll
	cpUtil, cpFlush   map[string]float64 // cluster/node -> % of time in CPs, % of CP time flushing to disk
	cpNorm, cpUtilNrm map[string]float64 // their 4-week medians (NVLog-full CP types only; time in CPs)
	diskAvg, diskMax  map[string]float64 // cluster/aggr -> %
	fcpErr            map[string]float64 // cluster/node/port -> errors in the worst poll of the hour
	smXfer            map[string]float64 // source cluster/svm/volume -> 1 while a transfer runs
	volOps, volOpsNrm map[string]float64 // cluster/svm/volume/aggr -> IOPS
}

// naDeepQueries queues the inside-the-node reads on sub and waits for them.
// cl is the cluster matcher ("cluster=~..."), nodes the LUNs' owning nodes,
// aggrs their volumes' aggregates.
func naDeepQueries(sub *queries, p *platformData, cl string, nodes, aggrs []string) {
	x := &p.deep
	ns := fmt.Sprintf("{%s,node=~%s}", cl, metricRE(uniq(append([]string(nil), nodes...))))
	inner := strings.TrimPrefix(ns, "{")
	nk := func(l map[string]string) string { return naKeyStr(l["cluster"], l["node"]) }
	mk := func(l map[string]string) string {
		return naKeyStr(l["cluster"], l["node"], strings.ToLower(l["metric"]))
	}
	// CPU: RestPerf/ZapiPerf node_cpu_busy; KeyPerf has only node_avg_processor_busy.
	sub.run("max by (cluster, node) ((avg_over_time(node_cpu_busy"+ns+"[15m]) or avg_over_time(node_avg_processor_busy"+ns+"[15m])))", nk, &x.cpuBusy)
	dsel := "{" + inner[:len(inner)-1] + `,metric!="idle"}`
	sub.run("max by (cluster, node, metric) (avg_over_time(node_cpu_domain_busy"+dsel+"[15m]))", mk, &x.dom)
	sub.run(norm28("max by (cluster, node, metric) (quantile_over_time(0.5, node_cpu_domain_busy"+dsel+"[28d]))"), mk, &x.domNorm)
	// WAFL consistency points: count per CP type, share of time in CPs, share of CP time flushing to disk.
	sub.run("max by (cluster, node, metric) (avg_over_time(wafl_cp_count"+ns+"[15m]))", mk, &x.cpCount)
	sub.run("max by (cluster, node) (avg_over_time(wafl_total_cp_util"+ns+"[15m]))", nk, &x.cpUtil)
	sub.run(norm28("max by (cluster, node, metric) (quantile_over_time(0.5, wafl_cp_count{"+inner[:len(inner)-1]+`,metric=~"(?i).*(nv.?log).*full.*|.*full.*nv.?log.*"}[28d]))`), mk, &x.cpNorm)
	sub.run(norm28("max by (cluster, node) (quantile_over_time(0.5, wafl_total_cp_util"+ns+"[28d]))"), nk, &x.cpUtilNrm)
	sub.run("max by (cluster, node) (avg_over_time(wafl_cp_phase_times{"+inner[:len(inner)-1]+`,metric=~"P2_FLUSH|cp_p2_flush|p2_flush"}[15m]))`, nk, &x.cpFlush)
	// FC target ports of the owning nodes: bit errors and link drops (delta per poll).
	pk := func(l map[string]string) string { return naKeyStr(l["cluster"], l["node"], l["port"]) }
	sub.run(`max by (cluster, node, port) (max_over_time({__name__=~"fcp_invalid_crc|fcp_invalid_transmission_word|fcp_link_failure|fcp_loss_of_sync|fcp_loss_of_signal",`+inner+"[1h]))", pk, &x.fcpErr)
	// SnapMirror transfers running now, keyed by their source volume. The
	// SnapMirror object lives on the destination cluster: cluster is the
	// destination's, source_cluster the source's (cluster when intra-cluster).
	sk := func(l map[string]string) string {
		c := l["source_cluster"]
		if c == "" {
			c = l["cluster"]
		}
		return naKeyStr(c, l["source_vserver"], l["source_volume"])
	}
	smc := strings.TrimPrefix(cl, "cluster")
	sub.run(`max by (cluster, source_cluster, source_vserver, source_volume) (last_over_time(snapmirror_labels{cluster`+smc+`,relationship_status="transferring" or source_cluster`+smc+`,relationship_status="transferring"}[10m]))`, sk, &x.smXfer)
	if len(aggrs) > 0 {
		as := fmt.Sprintf("{%s,aggr=~%s}", cl, metricRE(uniq(append([]string(nil), aggrs...))))
		ak := func(l map[string]string) string { return naKeyStr(l["cluster"], l["aggr"]) }
		sub.run("max by (cluster, aggr) (avg_over_time(aggr_disk_busy"+as+"[15m]))", ak, &x.diskAvg)
		// RestPerf's Max plugin names it aggr_disk_max_busy; a ZapiPerf counter disk_busy may give aggr_disk_max_disk_busy.
		sub.run(`max by (cluster, aggr) (avg_over_time({__name__=~"aggr_disk_max_busy|aggr_disk_max_disk_busy",`+strings.TrimPrefix(as, "{")+"[15m]))", ak, &x.diskMax)
		// Every volume on the aggregates (noisy neighbours); svm may be vserver.
		vk := func(l map[string]string) string {
			s := l["svm"]
			if s == "" {
				s = l["vserver"]
			}
			return naKeyStr(l["cluster"], s, l["volume"], l["aggr"])
		}
		sub.run("max by (cluster, svm, vserver, volume, aggr) (avg_over_time(volume_total_ops"+as+"[15m]))", vk, &x.volOps)
		sub.run(norm28("max by (cluster, svm, vserver, volume, aggr) (quantile_over_time(0.5, volume_total_ops"+as+"[28d]))"), vk, &x.volOpsNrm)
	}
	sub.wg.Wait()
}

// naDomainGroup puts an ONTAP CPU domain (node_cpu_domain_busy metric label)
// in the part of the node it serves. "" = a domain SANset does not explain.
func naDomainGroup(dom string) string {
	d := strings.ToLower(dom)
	switch {
	case d == "kahuna":
		return "kahuna"
	case strings.HasPrefix(d, "wafl"), d == "exempt":
		return "wafl"
	case strings.HasPrefix(d, "nwk"), d == "protocol", d == "target", d == "cifs", strings.HasPrefix(d, "ssan"):
		return "protocol"
	case strings.HasPrefix(d, "raid"), strings.HasPrefix(d, "xor"), d == "storage":
		return "raid"
	}
	return ""
}

var naDomainWords = map[string]string{
	"kahuna":   "serialized work",
	"wafl":     "WAFL and its background scanners",
	"protocol": "protocol (taking FC/iSCSI commands in)",
	"raid":     "RAID and storage (disk back end)",
}

// naDeepHop builds the "Inside the NetApp node" step: per owning node its
// CPU, CPU domain, consistency points and FC port errors; per aggregate its
// disks; then running SnapMirror transfers and noisy neighbour volumes.
func (p *platformData) naDeepHop() *DiagHop {
	x := &p.deep
	if len(p.na) == 0 {
		return nil
	}
	var items []DiagItem
	nodeSeen, aggrSeen, volSeen := map[string]bool{}, map[string]bool{}, map[string]bool{}
	ownVols := map[string]bool{} // cluster/svm/volume of the VM's LUNs
	for _, l := range p.na {
		ownVols[naKeyStr(l.cluster, l.svm, l.volume)] = true
	}
	for _, l := range p.na {
		nk := naKeyStr(l.cluster, l.node)
		if !nodeSeen[nk] {
			nodeSeen[nk] = true
			if cs := p.naNodeChecks(nk); len(cs) > 0 {
				items = append(items, DiagItem{Name: l.node, Sub: naNodeSub(p.na, l.cluster, l.node), Checks: cs})
			}
		}
		vk := naKeyStr(l.cluster, l.svm, l.volume)
		for ak := range p.aggrOf {
			a, ok := strings.CutPrefix(ak, vk+"/")
			if !ok || a == "" || aggrSeen[naKeyStr(l.cluster, a)] {
				continue
			}
			aggrSeen[naKeyStr(l.cluster, a)] = true
			if cs := x.aggrChecks(naKeyStr(l.cluster, a)); len(cs) > 0 {
				items = append(items, DiagItem{Name: a, Sub: "aggregate of volume " + l.volume + ", node " + l.node, Checks: cs})
			}
		}
	}
	// SnapMirror transfers whose source is one of the VM's volumes or another
	// volume on the same aggregates (volOps lists every volume there).
	onAggr := map[string]string{} // cluster/svm/volume -> aggr, for the aggregates read
	for k := range x.volOps {
		if i := strings.LastIndex(k, "/"); i > 0 {
			onAggr[k[:i]] = k[i+1:]
		}
	}
	var xfers []string
	for k := range x.smXfer {
		if ownVols[k] || onAggr[k] != "" {
			xfers = append(xfers, k)
		}
	}
	sort.Strings(xfers)
	for _, k := range xfers {
		f := strings.Split(k, "/")
		one := 1.0
		sub := "SnapMirror source, cluster " + f[0]
		if a := onAggr[k]; a != "" {
			sub += ", aggregate " + a
		}
		note := "another volume on the same aggregate"
		if ownVols[k] {
			note = "the LUN's own volume"
		}
		volSeen[k] = true
		items = append(items, DiagItem{Name: f[2], Sub: sub, Checks: []Check{{Label: "SnapMirror transfer running", Unit: "count", Now: &one, State: "warn", Note: note}}})
	}
	// Noisy neighbours: other volumes on the aggregates at 2x their normal IOPS and 2,000 more.
	type nb struct {
		k         string
		now, norm float64
	}
	var nbs []nb
	for k, now := range x.volOps {
		i := strings.LastIndex(k, "/")
		if i < 0 || ownVols[k[:i]] {
			continue
		}
		norm, ok := x.volOpsNrm[k]
		if !ok || norm <= 0 || now < naNeighbourX*norm || now-norm < naNeighbourMore {
			continue
		}
		nbs = append(nbs, nb{k, now, norm})
	}
	sort.Slice(nbs, func(i, j int) bool { return nbs[i].now-nbs[i].norm > nbs[j].now-nbs[j].norm })
	for i, n := range nbs {
		if i >= 3 {
			break
		}
		f := strings.Split(n.k, "/")
		now, norm := n.now, n.norm
		items = append(items, DiagItem{Name: f[2], Sub: "volume on aggregate " + f[3] + ", cluster " + f[0],
			Checks: []Check{{Label: "Neighbour volume IOPS", Unit: "iops", Now: &now, Normal: &norm, State: "bad", Note: ratioText(now/norm) + " its normal, on the same aggregate"}}})
	}
	if len(items) == 0 {
		return nil
	}
	return &DiagHop{Key: "na-inside", Layer: "Inside the NetApp node", Items: items}
}

// naNodeChecks: CPU busy, the CPU domain that grew most, kahuna, consistency
// points and the worst FC port link errors of one node ("cluster/node").
func (p *platformData) naNodeChecks(nk string) []Check {
	x := &p.deep
	var cs []Check
	busy := limitCheck("Node CPU busy", "%", ptr(x.cpuBusy, nk), nil, naCPUWarn, naCPUBad)
	if busy.State == "nodata" {
		busy = Check{}
	}
	cpuHot := busy.State == "bad" || (p.nodeHead[nk] >= headBad)
	// The domain that grew most over its normal (or the largest, with no
	// normal or no growth), among the domains SANset can explain.
	bestDom, bestRise, bestNow := "", -1e9, 0.0
	for k, v := range x.dom {
		d, ok := strings.CutPrefix(k, nk+"/")
		if !ok || strings.Contains(d, "/") || naDomainGroup(d) == "" {
			continue
		}
		rise := v
		if n, ok := x.domNorm[k]; ok {
			rise = v - n
		}
		if rise > bestRise || rise == bestRise && d < bestDom {
			bestDom, bestRise, bestNow = d, rise, v
		}
	}
	if busy.Label != "" {
		cs = append(cs, busy)
	}
	if bestDom != "" {
		now := bestNow
		c := Check{Label: "Busiest CPU domain: " + bestDom, Unit: "%", Now: &now, Normal: ptr(x.domNorm, nk+"/"+bestDom), State: "ok",
			Note: naDomainWords[naDomainGroup(bestDom)]}
		if cpuHot && (bestRise >= naDomRise || c.Normal == nil) {
			c.State = "bad"
		}
		cs = append(cs, c)
	}
	if k, ok := x.dom[nk+"/kahuna"]; ok {
		c := limitCheck("Serialized work (kahuna domain)", "%", &k, nil, naKahunaWarn, naKahunaBad)
		c.Normal = ptr(x.domNorm, nk+"/kahuna")
		if c.State != "ok" {
			c.Note = "work ONTAP runs one thread at a time"
		}
		cs = append(cs, c)
	}
	// Consistency points (netapp_pressure.go cpKind): back-to-back and
	// deferred back-to-back shares of all CPs, NVLog-full CPs against their
	// normal, and the time the node spends in CPs.
	m := cpMixOf(x.cpCount, nk+"/")
	u := ptr(x.cpUtil, nk)
	if m.n > 0 && m.All > 0 {
		c := limitCheck("Back-to-back consistency points", "%", pctOf(m.B2B, m.All), nil, naB2BWarn, naB2BBad)
		if c.State != "ok" {
			c.Note = "of all CPs: NVRAM filled before the last CP was on disk"
			if f := ptr(x.cpFlush, nk); f != nil {
				c.Note += fmt.Sprintf("; %.0f%% of CP time flushing to disk", *f)
			}
		}
		cs = append(cs, c)
		if m.Deferred > 0 {
			d := limitCheck("Deferred back-to-back consistency points", "%", pctOf(m.Deferred, m.All), nil, naDeferWarn, naDeferBad)
			if d.State != "ok" {
				d.Note = "of all CPs: a CP was needed while one still ran, and ONTAP held it back"
			}
			cs = append(cs, d)
		}
		var nvNorm *float64
		if v, ok := naCPNormNV(x.cpNorm, nk); ok {
			nvNorm = &v
		}
		if m.NVLog > 0 || nvNorm != nil {
			cs = append(cs, nvFullCheck(m, nvNorm, u))
		}
	}
	if u != nil {
		cs = append(cs, cpTimeCheck(u, ptr(x.cpUtilNrm, nk)))
	}
	// FC target ports: the worst port.
	port, worst := "", -1.0
	for k, v := range x.fcpErr {
		if pt, ok := strings.CutPrefix(k, nk+"/"); ok && (v > worst || v == worst && pt < port) {
			port, worst = pt, v
		}
	}
	if port != "" {
		c := limitCheck("FC port link errors (worst minute, last hour)", "count", &worst, nil, naFcpErrWarn, naFcpErrBad)
		c.Note = "port " + port
		if c.State != "ok" {
			c.Note += ": CRC, invalid words, loss of sync or signal, link failures"
		}
		cs = append(cs, c)
	}
	return cs
}

// aggrChecks: the aggregate's average disk busy and its busiest disk.
func (x *naDeep) aggrChecks(ak string) []Check {
	var cs []Check
	avg := ptr(x.diskAvg, ak)
	if avg != nil {
		c := limitCheck("Aggregate disk busy (average)", "%", avg, nil, naDiskWarn, naDiskBad)
		cs = append(cs, c)
	}
	if mx := ptr(x.diskMax, ak); mx != nil {
		c := limitCheck("Busiest disk in the aggregate", "%", mx, nil, naDiskMaxWarn, naDiskMax)
		switch {
		case avg != nil && *avg > 0 && *mx >= naDiskSkew**avg:
			c.Note = ratioText(*mx / *avg) + " the aggregate's average: one disk lags its peers"
		case c.State != "ok":
			c.Note = "the disks are busy together"
			if avg != nil {
				c.State = "ok" // not one slow disk: the average check judges the aggregate
			}
		}
		cs = append(cs, c)
	}
	return cs
}

// naDeepVerdict names the place inside the ONTAP node for a slow LUN (it,
// c). It runs before the delay-center rule: each rule fires only when the
// top delay center (if any) agrees with it, so a QoS limit, the cluster
// interconnect, SnapMirror Synchronous or the network still win there.
// Order: physical faults first (port errors, a slow disk), then what loads
// the node (a SnapMirror transfer, a noisy neighbour), then the resource
// that is saturated (consistency points, CPU domains, all the disks).
// It reports whether it set the verdict.
func naDeepVerdict(d *Diagnosis, it *DiagItem, c *Check, find func(k, label string, states ...string) (*DiagItem, *Check),
	set func(key, code, title, detail string, next ...string)) bool {
	if !d.VM.Slow || it == nil || c == nil {
		return false
	}
	top := ""
	if w, _ := find("na-where", "Time spent here", "bad"); w != nil {
		top = strings.TrimPrefix(w.Link, "#")
	}
	fits := func(ok ...string) bool { return top == "" || in(top, ok...) }
	lun := fmt.Sprintf("LUN %s answers in %s%s. ", it.Name, msText(c.Now), againstNorm(c.Normal))
	// Every rule that fires is recorded (diagnose_rank.go weighs them); the
	// first is the fallback verdict, as before.
	hit := false
	done := func(key, code, title, detail string, next ...string) {
		set(key, code, title, detail, next...)
		hit = true
	}
	// Front end: link errors on the owning node's FC port (the fabric rules
	// name the switch port when its side shows the errors too).
	if n, e := find("na-inside", "FC port link errors", "bad"); n != nil && fits("network", "frontend", "other") && !fabricOff(find) {
		port := strings.SplitN(strings.TrimPrefix(e.Note, "port "), ":", 2)[0]
		done("na-inside", "na-fcp-link-errors", fmt.Sprintf("NetApp node %s's FC port %s has link errors (%s in one minute)", n.Name, port, num(e.Now)),
			lun+"The front end of the array is the problem: a bad optic, cable or switch port corrupts frames or drops the link. The host only notices when an I/O times out and is sent again, so some I/Os take seconds.",
			fmt.Sprintf("Check the port on the cluster: network fcp adapter show -node %s -adapter %s -instance (System Manager: Network > FC ports).", n.Name, port),
			"Replace or reseat the optic and cable of that port and of its switch port; check the switch port's CRC and Rx power.")
	}
	// Back end: one disk far busier than its peers.
	if a, m := find("na-inside", "Busiest disk in the aggregate", "bad", "warn"); a != nil && strings.Contains(m.Note, "lags") && m.State == "bad" && fits("disk", "suspend") {
		node := strings.TrimSpace(a.Sub[strings.LastIndex(a.Sub, "node ")+5:])
		title := fmt.Sprintf("One disk in NetApp aggregate %s is slow: the busiest disk is at %s", a.Name, pctText(m.Now))
		disk, find1, fail := "", fmt.Sprintf("Find the disk: node run -node %s statit -b, wait 30 s, then node run -node %s statit -e (the disk with the high ut%%).", node, node), "<disk>"
		if dt, ok := d.naDiskOf(a.Name); ok {
			disk, fail = dt.disk, dt.disk
			rg := ""
			if dt.rg != "" {
				rg = ", " + dt.rg
			}
			title = fmt.Sprintf("Disk %s in NetApp aggregate %s is slow: %s busy while its peers average %s", dt.disk, a.Name, pctText(&dt.busy), pctText(&dt.avg))
			find1 = fmt.Sprintf("Confirm it on the node: node run -node %s statit -b, wait 30 s, then statit -e: disk %s%s has the high ut%%.", node, dt.disk, rg)
		}
		_ = disk
		done("na-inside", "na-slow-disk", title,
			lun+fmt.Sprintf("Inside the array the time goes to the disks of aggregate %s, and one disk is %s busy while the aggregate averages %s. RAID reads and writes whole stripes, so every I/O waits for the slowest disk; a disk far busier than its peers is usually failing (retries, media errors) before ONTAP fails it.",
				a.Name, pctText(m.Now), pctText(findCheck(a, "Aggregate disk busy").Now)),
			find1,
			"Check it: storage disk show -broken, and event log show -message-name disk.* for media errors.",
			"If it is failing, fail it so ONTAP rebuilds on a spare (storage disk fail -disk "+fail+"), once a spare is there, and replace it.")
	}
	// What loads the node: a SnapMirror transfer from this volume or aggregate.
	stressed := func() bool {
		for _, l := range []string{"Aggregate disk busy", "Busiest disk", "Node CPU busy", "Busiest CPU domain", "Back-to-back consistency points"} {
			if x, _ := find("na-inside", l, "bad", "warn"); x != nil {
				return true
			}
		}
		_, h := find("na-node", "Aggregate", "bad", "warn")
		_, n := find("na-node", "Node CPU headroom", "bad", "warn")
		return h != nil || n != nil
	}
	if v, x := find("na-inside", "SnapMirror transfer running", "warn"); v != nil && fits("disk", "data", "suspend") && stressed() {
		where := "from the LUN's own volume " + v.Name
		if x.Note != "the LUN's own volume" {
			where = "from volume " + v.Name + ", on the same aggregate"
		}
		done("na-inside", "na-snapmirror-transfer", "A SnapMirror transfer "+where+" loads the disks and CPU under the LUN",
			lun+"A SnapMirror update reads every block that changed since the last one and sends it to the destination. While it runs it competes with the LUN for the aggregate's disks and the node's CPU; the step below shows which is busy.",
			"See the transfer: snapmirror show -source-volume "+v.Name+" -fields status,total-progress,lag-time (System Manager: Protection > Relationships).",
			"Move its schedule out of business hours, or slow it: snapmirror modify -throttle <KB/s>.")
	}
	// A noisy neighbour: another volume on the aggregate jumped; this LUN's own IOPS did not.
	if v, x := find("na-inside", "Neighbour volume IOPS", "bad"); v != nil && fits("disk", "data", "suspend", "frontend") {
		if io := findCheck(it, "IOPS"); io == nil || io.State != "warn" {
			done("na-inside", "na-neighbour", fmt.Sprintf("Volume %s on the same NetApp aggregate is doing %s its usual IOPS", v.Name, strings.TrimSuffix(x.Note, " its normal, on the same aggregate")),
				lun+fmt.Sprintf("Its own IOPS is normal, but volume %s (%s) is at %s against %s normally. Volumes on one aggregate share its disks and their node's CPU, so this LUN waits behind it: a noisy neighbour.",
					v.Name, v.Sub, valText(x.Now, "iops"), valText(x.Normal, "iops")),
				naNeighbourNext(d, v.Name)...)
		}
	}
	// WAFL: back-to-back consistency points.
	if n, b := find("na-inside", "Back-to-back consistency points", "bad"); n != nil && fits("suspend", "disk", "nvlog") {
		why := ""
		if i := strings.Index(b.Note, "; "); i >= 0 {
			var f float64
			if _, err := fmt.Sscanf(b.Note[i+2:], "%f%%", &f); err == nil {
				disks := false
				if _, dc := find("na-inside", "Aggregate disk busy", "bad", "warn"); dc != nil {
					disks = true
				}
				switch {
				case f >= 50 && disks:
					why = fmt.Sprintf(" %.0f%% of each CP is spent flushing to the disks, and the disks are busy: they cannot keep up with the writes.", f)
				case f >= 50:
					why = fmt.Sprintf(" %.0f%% of each CP is spent flushing to disk, yet the aggregate's disks are not busy: NVRAM fills faster than any CP can drain it, so a large write stream, not slow disks, is the cause.", f)
				default:
					why = fmt.Sprintf(" Only %.0f%% of each CP is flushing to disk; the rest is write allocation, so the node's CPU or a full, fragmented aggregate slows the CP.", f)
				}
			}
		}
		title, who, next := fmt.Sprintf("NetApp node %s runs back-to-back consistency points (%s of CPs)", n.Name, pctText(b.Now)), "", []string{
			fmt.Sprintf("Watch it live: node run -node %s sysstat -x 1 (the CP ty column shows B or b).", n.Name),
			"Find the volumes whose writes grew on this node (Harvest volume write throughput) and spread them to another aggregate or the HA partner."}
		if w := d.naCulFor("write MB/s", n.Name, ""); w != nil {
			title = fmt.Sprintf("NetApp node %s runs back-to-back consistency points (%s of CPs): %s fills its NVRAM", n.Name, pctText(b.Now), w.who())
			who = " The writer: " + w.text() + ". Few, large writes fill NVRAM as fast as many small ones, so it does not stand out by IOPS."
			next = naWriterNext(w, n.Name)
		}
		done("na-inside", "na-back-to-back-cp", title,
			lun+"ONTAP acknowledges a write once it is in NVRAM, then writes NVRAM to disk in a consistency point (CP). A back-to-back CP means the other half of NVRAM filled before the last CP finished, so new writes wait for that CP."+why+who,
			next...)
	}
	// WAFL: NVLog-full CPs at twice their rate while the node is busy in CPs:
	// writes come in faster than CPs finish. Writes only: CPs do not slow reads.
	writes := !d.VM.SlowRead
	if n, c := find("na-inside", "CPs started by a full NVLog", "bad"); n != nil && writes && fits("suspend", "disk", "nvlog") {
		done("na-inside", "na-cp-nvlog-full", fmt.Sprintf("NetApp node %s takes in writes faster than its consistency points finish (NVLog-full CPs %s)", n.Name, valText(c.Now, "per minute")),
			naWriterWho(d, n.Name)+lun+"ONTAP logs each write in NVLog (NVRAM) and starts a consistency point (CP) when half of it fills or every 10 seconds. Now "+c.Note+". When writes fill one half before the CP of the other half is on disk, new writes wait: the write load, not a fault, is what the node cannot keep up with.",
			fmt.Sprintf("Watch it live: node run -node %s sysstat -x 1 (CP ty: F = NVLog full, B = back to back).", n.Name),
			"Find the volumes whose writes grew (Harvest volume write IOPS and throughput on this node) and spread them to the HA partner or another aggregate; a QoS maximum on a bulk writer protects the rest.")
	}
	// WAFL: deferred back-to-back CPs, one step before writes wait.
	if n, b := find("na-inside", "Deferred back-to-back consistency points", "bad"); n != nil && writes && fits("suspend", "disk", "nvlog") {
		done("na-inside", "na-cp-deferred-b2b", fmt.Sprintf("NetApp node %s runs deferred back-to-back consistency points (%s of CPs)", n.Name, pctText(b.Now)),
			naWriterWho(d, n.Name)+lun+"A deferred back-to-back CP is one ONTAP needed while the last was still writing to disk, and could hold back for a moment. CPs are running into each other: the disks or the node's CPU finish each CP late, and the step after this is real back-to-back CPs, where writes stop.",
			fmt.Sprintf("Watch it live: node run -node %s sysstat -x 1 (the CP ty column shows b for deferred, B for back to back).", n.Name),
			"Check the aggregate's disks and the node's CPU in the steps above; spread the write load to another aggregate or the HA partner.")
	}
	// WAFL: the node is in a CP nearly all the time, without one of the above.
	if n, u := find("na-inside", "Time in consistency points", "bad"); n != nil && writes && fits("suspend", "disk", "nvlog") {
		norm := ""
		if u.Normal != nil {
			norm = " against " + pctText(u.Normal) + " normally"
		}
		done("na-inside", "na-cp-time", fmt.Sprintf("NetApp node %s is in a consistency point %s of the time", n.Name, pctText(u.Now)),
			naWriterWho(d, n.Name)+lun+"Writing NVLog to disk (consistency points) takes "+pctText(u.Now)+" of the node's time"+norm+". With CPs running almost back to back there is no slack: any burst of writes makes the next CP wait for this one, and writes wait with it. Long CPs come from busy or slow disks, a busy CPU, or a full, fragmented aggregate.",
			fmt.Sprintf("Watch it live: node run -node %s sysstat -x 1 (CP time and CP ty columns).", n.Name),
			"Check the aggregate's disks and free space (keep it under 80-85% full) and the node's CPU in the steps above.")
	}
	// CPU: serialized work first (it limits with cores to spare), then the domain that grew.
	if n, k := find("na-inside", "Serialized work (kahuna", "bad"); n != nil && fits("data", "frontend") {
		done("na-inside", "na-cpu-kahuna", fmt.Sprintf("NetApp node %s is held up by serialized work: kahuna at %s", n.Name, pctText(k.Now)),
			lun+"Inside the node the time goes to the CPU, in the kahuna domain: work ONTAP cannot spread over cores and runs one thread at a time. When it is busy, every I/O that needs it queues, even with idle cores. Usually many metadata operations at once: snapshot deletes, SnapMirror updates, volume moves, file deletes.",
			fmt.Sprintf("Watch it live: node run -node %s sysstat -M 1 (the Kahuna column).", n.Name),
			"Find the job that started with the slowdown (snapshot deletes, SnapMirror, volume moves) and move it out of business hours, or move busy volumes to the HA partner.")
	}
	if n, k := find("na-inside", "Busiest CPU domain", "bad"); n != nil && fits("data", "frontend") {
		dom := strings.TrimPrefix(k.Label, "Busiest CPU domain: ")
		cpu := ""
		if b := findCheck(n, "Node CPU busy"); b != nil && b.Now != nil {
			cpu = fmt.Sprintf("The node's CPU is %s busy; ", pctText(b.Now))
		}
		grew := fmt.Sprintf("the %s domain is at %s", dom, pctText(k.Now))
		if k.Normal != nil {
			grew += fmt.Sprintf(" against %s normally", pctText(k.Normal))
		}
		head := lun + cpu + grew + " (domains add up all cores, so they pass 100%). "
		switch naDomainGroup(dom) {
		case "kahuna":
			done("na-inside", "na-cpu-kahuna", fmt.Sprintf("NetApp node %s is held up by serialized work: kahuna at %s", n.Name, pctText(k.Now)),
				head+"Kahuna is work ONTAP runs one thread at a time; when it grows every I/O that needs it queues.",
				fmt.Sprintf("Watch it live: node run -node %s sysstat -M 1 (the Kahuna column).", n.Name),
				"Find the job that started with the slowdown (snapshot deletes, SnapMirror, volume moves).")
		case "wafl":
			done("na-inside", "na-cpu-wafl", fmt.Sprintf("NetApp node %s's CPU is busy in WAFL (%s)", n.Name, dom),
				head+"WAFL is the file system under every LUN. Its exempt domain also runs the background scanners: deduplication, compression, compaction, snapshot deletion and free-space reclaim; when it grows several times its normal while the LUNs' own load does not, those scanners took the CPU. "+
					"SANset does not read which volumes' efficiency jobs run or when they are scheduled (Harvest's default templates carry no efficiency state), so it cannot name the volume: the node is as deep as its numbers go.",
				fmt.Sprintf("See which efficiency jobs run on node %s now and since when: volume efficiency show -fields node,state,progress,schedule,last-op-begin (System Manager: Storage > Volumes > Storage efficiency).", n.Name),
				"Schedule them at night, or run them at background priority: volume efficiency policy modify -policy <p> -qos-policy background.")
		case "protocol":
			done("na-inside", "na-cpu-protocol", fmt.Sprintf("NetApp node %s's CPU is busy taking I/O in (%s)", n.Name, dom),
				head+"The protocol domains handle every FC or iSCSI command before WAFL sees it. They grow with the number of commands, not their size: many small I/Os, many hosts or paths per LUN, or a storm of SCSI commands (reservations, rescans, path checks)."+naChattyWho(d, n.Name),
				naChattyNext(d, n.Name)...)
		case "raid":
			done("na-inside", "na-cpu-raid", fmt.Sprintf("NetApp node %s's CPU is busy in RAID and storage (%s)", n.Name, dom),
				head+"The RAID and storage domains compute parity and drive the disks; they grow with back-end work: a reconstruction, a RAID scrub, disk firmware updates or a burst of writes.",
				"Check for a reconstruction or scrub: storage aggregate show-status, and storage aggregate scrub -aggregate <aggr> -action status.",
				"Let a reconstruction finish; stop a scrub in business hours (storage aggregate scrub -aggregate <aggr> -action suspend).")
		}
	}
	// Back end: every disk of the aggregate busy.
	if a, b := find("na-inside", "Aggregate disk busy", "bad"); a != nil && fits("disk", "suspend") {
		title, who, next := fmt.Sprintf("NetApp aggregate %s's disks are busy: %s on average", a.Name, pctText(b.Now)), "", []string{
			"See which volumes drive it (the aggregate page lists its volumes and VMs, busiest first) and move one to a quieter aggregate (volume move start, System Manager: Volumes > Move).",
			"Look for a scrub, reconstruction or SnapMirror transfer on the aggregate."}
		if w := naDiskLoader(d, a.Name); w != nil {
			title = fmt.Sprintf("NetApp aggregate %s's disks are busy (%s on average): %s loads them", a.Name, pctText(b.Now), w.who())
			who = " Who loads them: " + w.text() + "."
			next = []string{
				fmt.Sprintf("Move LUN %s to a volume on a quieter aggregate (or move its volume: volume move start -vserver %s -volume %s -destination-aggregate <aggr>), or cap it with its own QoS policy (qos policy-group create ... -max-throughput <N>iops; lun modify -vserver %s -path /vol/%s/%s -qos-policy-group <new>).", w.lun, w.svm, w.volume, w.svm, w.volume, w.lun),
				"Ask its owners what started then (a report, a scan, a restore).",
			}
		}
		done("na-inside", "na-disks-busy", title,
			naLunText(d, it, c)+"Inside the array the time goes to the disks: every disk of the aggregate is working most of the time, so I/O queues at them. The aggregate is asked for more than its disks can do."+who+naReconText(d, a.Name, who != ""),
			next...)
	}
	return hit
}
