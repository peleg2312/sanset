package api

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

// The non-PowerMax half of "why is it slow": PowerFlex volumes, NetApp ONTAP
// LUNs (through Harvest's metrics in the same store), and the ESXi host the
// VM runs on. docs/diagnosis.md lists the rules and where they come from.

// Limits beyond the PowerMax and fabric ones.
const (
	diskWarn, diskBad         = 5.0, 15.0   // PowerFlex disk latency, ms (flash)
	rebuildMBs                = 10.0        // PowerFlex rebuild traffic that counts as "rebuilding", MB/s
	rebalanceMBs              = 100.0       // PowerFlex rebalance traffic that competes with users, MB/s
	indirectWarn, indirectBad = 5.0, 20.0   // ONTAP LUN I/O through the partner node, %
	headWarn, headBad         = 85.0, 100.0 // ONTAP headroom used: % of the optimal point
	oioWarn, oioBad           = 32.0, 64.0  // VM outstanding I/O (vSCSI queue 32-64 per disk)
	readyWarn, readyBad       = 5.0, 10.0   // VM CPU ready, %
	partialWarn, partialBad   = 10.0, 30.0  // ONTAP LUN writes that are not 4 KB aligned, %
	fcpUtilWarn, fcpUtilBad   = 70.0, 90.0  // ONTAP FC target port utilisation, %
	fcpFullWarn, fcpFullBad   = 1.0, 10.0   // ONTAP FC target port over its command limit, per second
	netappNAA                 = "naa.600a0980"
)

// pfRef is a PowerFlex volume behind one of the VM's devices.
type pfRef struct{ system, volume, pool string }

// vsRef is one VAST block volume, or with file set one VAST view (volume
// holds its path: an OpenShift PV's directory); source is the SANset source
// (metric label instance).
type vsRef struct {
	source, cluster, volume, view string
	file                          bool
}

// key is the maps' key: topology.VASTStatKey's form.
func (r vsRef) key() string {
	if r.file {
		return r.source + "|p|" + r.volume
	}
	return r.source + "|v|" + r.volume
}

// naLun is one ONTAP LUN as Harvest's lun_labels names it.
type naLun struct{ cluster, svm, volume, lun, node string }

// naNodeSub is a NetApp node's line in the diagnosis: which of the VM's LUNs
// it owns. A VM with LUNs on both nodes of an HA pair gets one line each,
// each naming its own LUNs, not "the node owning the LUN" twice.
func naNodeSub(na []naLun, cluster, node string) string {
	var own []string
	for _, l := range na {
		if l.cluster == cluster && l.node == node && !slices.Contains(own, l.lun) {
			own = append(own, l.lun)
		}
	}
	switch {
	case len(own) == 0:
		return "node, cluster " + cluster
	case len(own) == 1:
		return "owns LUN " + own[0] + ", cluster " + cluster
	case len(own) == 2:
		return "owns LUNs " + own[0] + " and " + own[1] + ", cluster " + cluster
	}
	return fmt.Sprintf("owns LUNs %s and %d more, cluster %s", own[0], len(own)-1, cluster)
}

// platformData is what the extra queries return.
type platformData struct {
	at      time.Time // when the diagnosis is for (evalAt)
	pf      []pfRef
	vs      []vsRef // VAST volumes behind the VM's eui.* devices
	serials []string
	nsNA    []naLun // NVMe namespaces behind the VM's eui.* devices (topology): no lun_labels serial to find them by
	na      []naLun
	host    string
	hostVMs []string // VM keys (vc/name) of the host's other VMs
	vi      vmIndex

	pfW, pfWNorm, pfWPk, pfR, pfRNorm, pfIO, pfIONorm map[string]float64
	vsW, vsWNorm, vsWPk, vsR, vsRNorm, vsIO, vsIONorm map[string]float64 // VAST volume: source/volume
	vsCW, vsCWNorm, vsCIO, vsCIONorm                  map[string]float64 // VAST cluster: source
	vsDown                                            map[string]float64 // source -> CNodes/DNodes down
	vsMerge                                           []func()           // view numbers into the vs maps (platformData.into)
	poolRebuild, poolRebal, poolDeg, poolIO, poolIOn  map[string]float64
	sdsDisk, sdsDiskPk                                map[string]float64

	naW, naWNorm, naWPk, naR, naIO, naIONorm, naRemote, naQFull map[string]float64
	// ONTAP keys start with the cluster: SVM, volume, LUN and aggregate
	// names repeat across clusters (naKey).
	naPartial          map[string]float64 // cluster/svm/volume/lun -> % of writes not aligned
	fcpUtil, fcpFull   map[string]float64 // cluster/node/port -> %, per second
	naDelay            map[string]float64 // cluster/svm/volume/resource -> ms
	nodeHead, aggrHead map[string]float64 // cluster/node, cluster/aggr
	// Headroom, deeper (netapp_pressure.go): latency now and at the optimal
	// point (ms), and the daily EWMA of headroom used (%).
	nodeLat, nodeLatOpt, nodeDaily map[string]float64 // cluster/node
	aggrLat, aggrLatOpt, aggrDaily map[string]float64 // cluster/aggr
	aggrOf                         map[string]float64 // cluster/svm/volume/aggr -> 1

	oio, ready, hostNow, hostNorm map[string]float64
	// The VM's own limits from vCenter (sanset_vm_disk_iops_limit by disk,
	// sanset_vm_cpu_limit_mhz) and its IOPS now: limits.go-style checks in hostChecks.
	diskLimit, cpuLimit, vmRIOPS, vmWIOPS map[string]float64

	pfMixV, naMixV [4]map[string]float64 // I/O size and read share (iomix.go)

	ems []OntapEvent // ONTAP EMS events of the last day on the LUNs, their volumes, aggregates or nodes

	// HA takeovers, aggregate space, the host's SDC (diagnose_arrays.go).
	arr arrState
	// PowerFlex mapping limits, pool settings, SDS maintenance (diagnose_pflex_risk.go).
	pfRisk pfRiskData

	t     *topology.Snapshot // for the NetApp culprit's VMs and LIFs (diagnose_ontap_culprit.go)
	vmKey string             // vc/name of the VM diagnosed
	cul   naCul              // the LUN, VM, LIF, disk or policy a NetApp cause is laid on (diagnose_ontap_culprit.go)

	deep naDeep // inside the ONTAP node: CPU domains, CPs, disks, FC port errors, SnapMirror, neighbours (diagnose_ontap_deep.go)

	lifState map[string]float64 // cluster/svm/lif\x00state (fc_lif_labels, live; pickLIFStates)

	// PowerFlex SDSs of the VM's pools (diagnose_pflex_sds.go): from the
	// topology, the live state metric and per-SDS rebalance traffic.
	pfSDS               map[string][]pfSDSRow // system/pool -> its SDSs (topology)
	sdsStateNow, sdsReb map[string]float64    // system/sds\x00state; system/pool/sds -> bytes/s

	poolWIO, poolWIOn map[string]float64 // system/pool: write IOPS now and normally (poolIO is reads + writes)
	dell              *dellDiag          // the pool's loudest volume and its VM, when rebuild or rebalance began (diagnose_dell_culprit.go)
}

// netappSerial is the ONTAP serial (hex) inside a NetApp device id, or "".
// ONTAP builds the NAA as 600a0980 followed by the hex of the LUN serial,
// which Harvest exports as lun_labels{serial_hex}.
func netappSerial(naa string) string {
	naa = strings.ToLower(naa)
	if !strings.HasPrefix(naa, netappNAA) || len(naa) != len(netappNAA)+24 {
		return ""
	}
	return naa[len(netappNAA):]
}

// naKeyStr joins ONTAP names into a map key that starts with the cluster.
// ONTAP object names cannot hold "/", so the parts stay apart.
func naKeyStr(parts ...string) string { return strings.Join(parts, "/") }

// platformQueries finds the VM's PowerFlex and ONTAP devices and queues the
// queries for them and for the VM's host.
func (s *Server) platformQueries(q *queries, t *topology.Snapshot, d *topology.VMDetail) *platformData {
	p := &platformData{host: d.Host}
	p.t, p.vmKey = t, d.VC+"/"+d.Name
	// Every disk: the home datastore, the VM's other datastores (a data disk
	// on PowerFlex or NetApp while home is on PowerMax), every extent, RDMs.
	naas := append([]string{d.DatastoreNAA}, d.RDMs...)
	for _, x := range d.Datastores {
		naas = append(naas, x.NAAs...)
	}
	for _, p := range d.Paths {
		naas = append(naas, p.NAA)
	}
	seenPF, seenNA, seen := map[pfRef]bool{}, map[string]bool{}, map[string]bool{}
	seenVS := map[vsRef]bool{}
	for _, n := range naas {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		if sr := netappSerial(n); sr != "" && !seenNA[sr] {
			seenNA[sr] = true
			p.serials = append(p.serials, sr)
		}
		if t != nil && strings.HasPrefix(strings.ToLower(n), "eui.") {
			if l, err := t.LUN(q.ctx, n); err == nil && l != nil && l.NetApp != nil && l.NetApp.NVMe {
				p.nsNA = append(p.nsNA, naLun{l.NetApp.Cluster, l.NetApp.SVM, l.NetApp.Volume, l.NetApp.LUN, l.NetApp.Node})
			}
			if l, err := t.LUN(q.ctx, n); err == nil && l != nil && l.VAST != nil && l.VAST.Source != "" {
				r := vsRef{source: l.VAST.Source, cluster: l.VAST.Cluster, volume: l.VAST.Name, view: l.VAST.View}
				if !seenVS[r] {
					seenVS[r] = true
					p.vs = append(p.vs, r)
				}
			}
			if v, err := t.PowerFlexVolume(q.ctx, n); err == nil && v != nil {
				r := pfRef{v.System, v.Name, v.Pool}
				if !seenPF[r] {
					seenPF[r] = true
					p.pf = append(p.pf, r)
				}
			}
		}
	}
	sort.Slice(p.pf, func(i, j int) bool { return p.pf[i].system+p.pf[i].volume < p.pf[j].system+p.pf[j].volume })
	sort.Strings(p.serials)
	p.arr.sdcs = pfSDCsOf(q.ctx, t, d, p.pf) // the host's SDC on those systems (diagnose_arrays.go)

	// The VM's host: its other VMs, to tell "this VM" from "this host".
	if t != nil && d.Host != "" {
		if h, err := t.Host(q.ctx, d.VC, d.Host); err == nil {
			for _, n := range h.VMNames {
				if n != d.Name {
					p.hostVMs = append(p.hostVMs, vmKey(d.VC, n))
				}
			}
		}
	}
	p.vi = s.vmNameIndex(t)
	vmSel := p.vi.sel1(d.VC, d.Name)
	one := func(map[string]string) string { return "" }
	q.run("max(avg_over_time(sanset_vm_outstanding_io"+vmSel+"[15m]))", one, &p.oio)
	q.run("max(avg_over_time(sanset_vm_cpu_ready_pct"+vmSel+"[15m]))", one, &p.ready)
	q.run("min by (disk) (last_over_time(sanset_vm_disk_iops_limit"+strings.TrimSuffix(vmSel, "}")+`,disk!=""}[1h]))`, func(l map[string]string) string { return l["disk"] }, &p.diskLimit)
	q.run("min(last_over_time(sanset_vm_cpu_limit_mhz"+vmSel+"[1h]))", one, &p.cpuLimit)
	q.run("max(avg_over_time(sanset_vm_read_iops"+vmSel+"[15m]))", one, &p.vmRIOPS)
	q.run("max(avg_over_time(sanset_vm_write_iops"+vmSel+"[15m]))", one, &p.vmWIOPS)
	if len(p.hostVMs) > 0 {
		sel := p.vi.sel(p.hostVMs)
		q.run("max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms"+sel+"[15m]))", vmKeyOf, &p.hostNow)
		q.run(norm28("max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_latency_ms"+sel+"[28d]))"), vmKeyOf, &p.hostNorm)
	}

	// PowerFlex.
	if len(p.pf) > 0 {
		var sys, vols, pools []string
		for _, r := range p.pf {
			sys, vols, pools = append(sys, r.system), append(vols, r.volume), append(pools, r.pool)
		}
		vs := fmt.Sprintf("{system=~%s,volume=~%s}", metricRE(uniq(sys)), metricRE(uniq(vols)))
		vk := func(l map[string]string) string { return l["system"] + "/" + l["volume"] }
		by := "max by (system, volume) "
		q.run(by+"(avg_over_time(sanset_powerflex_volume_write_latency_ms"+vs+"[15m]))", vk, &p.pfW)
		q.run(norm28(by+"(quantile_over_time(0.5, sanset_powerflex_volume_write_latency_ms"+vs+"[28d]))"), vk, &p.pfWNorm)
		q.run(by+"(max_over_time(sanset_powerflex_volume_write_latency_ms"+vs+"[24h]))", vk, &p.pfWPk)
		q.run(by+"(avg_over_time(sanset_powerflex_volume_read_latency_ms"+vs+"[15m]))", vk, &p.pfR)
		q.run(norm28(by+"(quantile_over_time(0.5, sanset_powerflex_volume_read_latency_ms"+vs+"[28d]))"), vk, &p.pfRNorm)
		q.run("sum by (system, volume) (avg_over_time({__name__=~\"sanset_powerflex_volume_(read|write)_iops\",system=~"+metricRE(uniq(sys))+",volume=~"+metricRE(uniq(vols))+"}[15m]))", vk, &p.pfIO)
		q.run(norm28("sum by (system, volume) (quantile_over_time(0.5, {__name__=~\"sanset_powerflex_volume_(read|write)_iops\",system=~"+metricRE(uniq(sys))+",volume=~"+metricRE(uniq(vols))+"}[28d]))"), vk, &p.pfIONorm)
		for i, mq := range pfMix.queries("system, volume", vs) {
			q.run(mq, vk, &p.pfMixV[i])
		}
		ps := fmt.Sprintf("{system=~%s,pool=~%s}", metricRE(uniq(sys)), metricRE(uniq(pools)))
		pk := func(l map[string]string) string { return l["system"] + "/" + l["pool"] }
		pby := "max by (system, pool) "
		q.run(pby+"(avg_over_time(sanset_powerflex_pool_rebuild_bytes_per_second"+ps+"[15m]))", pk, &p.poolRebuild)
		q.run(pby+"(avg_over_time(sanset_powerflex_pool_rebalance_bytes_per_second"+ps+"[15m]))", pk, &p.poolRebal)
		q.run(pby+"(avg_over_time(sanset_powerflex_pool_degraded_bytes"+ps+"[15m]))", pk, &p.poolDeg)
		// Pool IOPS (reads + writes, as the pool page) and writes, the loudest volume (diagnose_dell_culprit.go).
		s.pflexDellQueries(q, t, p, uniq(sys), ps)
		sk := func(l map[string]string) string { return l["system"] + "/" + l["pool"] + "/" + l["sds"] }
		q.run("max by (system, pool, sds) (avg_over_time(sanset_powerflex_sds_disk_write_latency_ms"+ps+"[15m]))", sk, &p.sdsDisk)
		q.run("max by (system, pool, sds) (max_over_time(sanset_powerflex_sds_disk_write_latency_ms"+ps+"[24h]))", sk, &p.sdsDiskPk)
		p.pfSDSQueries(q, t, uniq(sys), ps, sk) // SDS state and per-SDS rebalance (diagnose_pflex_sds.go)
		p.pfRiskQueries(q, t, d)                // mapping limits, pool settings, SDS maintenance (diagnose_pflex_risk.go)
	}

	// VAST: the volume, its whole cluster (every volume shares the CNodes
	// and the DBoxes) and whether nodes are down.
	if len(p.vs) > 0 {
		vastQueries(q, p)
	}

	// ONTAP: find the LUNs by serial first, then read them, their volume and node.
	if len(p.serials) > 0 || len(p.nsNA) > 0 {
		q.wg.Add(1)
		go func() {
			defer logx.Recover("diagnose_platforms:175")
			defer q.wg.Done()
			s.ontapQueries(q, p)
		}()
	}
	return p
}

// ontapQueries runs in two steps: lun_labels by serial, then the LUN, delay
// center, node and aggregate numbers for what it found.
func (s *Server) ontapQueries(q *queries, p *platformData) {
	fail := func(err error) {
		q.mu.Lock()
		q.errs = append(q.errs, "ontap: "+err.Error())
		q.mu.Unlock()
	}
	lk := func(l map[string]string) string {
		return strings.Join([]string{l["cluster"], l["svm"], l["volume"], l["lun"], l["node"]}, "\x00")
	}
	var err error
	var lsets []map[string]string
	if len(p.serials) > 0 {
		lsets = lunLabelsBySerial(func(qs string, key func(map[string]string) string) map[string]float64 {
			v, e := s.instant(q.ctx, qs, key)
			if e != nil && err == nil {
				err = e
			}
			return v
		}, p.serials, "cluster", "svm", "volume", "lun", "node")
	}
	if err != nil {
		fail(err)
		return
	}
	labels := map[string]bool{}
	for _, l := range lsets {
		labels[lk(l)] = true
	}
	for _, l := range p.nsNA { // namespaces come from the topology: their numbers are namespace_* (naBoth)
		labels[lk(map[string]string{"cluster": l.cluster, "svm": l.svm, "volume": l.volume, "lun": l.lun, "node": l.node})] = true
	}
	for k := range labels {
		f := strings.Split(k, "\x00")
		p.na = append(p.na, naLun{f[0], f[1], f[2], f[3], f[4]})
	}
	sort.Slice(p.na, func(i, j int) bool {
		a, b := p.na[i], p.na[j]
		return naKeyStr(a.cluster, a.svm, a.volume, a.lun) < naKeyStr(b.cluster, b.svm, b.volume, b.lun)
	})
	if len(p.na) == 0 {
		return
	}
	var clusters, svms, vols, luns, nodes []string
	for _, l := range p.na {
		clusters, svms, vols, luns, nodes = append(clusters, l.cluster), append(svms, l.svm), append(vols, l.volume), append(luns, l.lun), append(nodes, l.node)
	}
	// Every read is by cluster too: SVM, volume, LUN and aggregate names
	// repeat across clusters, and without it the healthy cluster's LUN
	// would show the hot one's numbers.
	cl := "cluster=~" + metricRE(uniq(clusters))
	sub := &queries{s: s, ctx: q.ctx, sem: q.sem}
	// By cluster, volume and name, grouped by every label that may name a
	// LUN and keyed as the inventory keys it (ontaplabels.go): a lun_* perf
	// template with the full path in lun, or vserver for svm, still matches.
	ls := naLUNSel(clusters, vols, luns)
	nss := naNSSel(clusters, vols, luns) // NVMe namespaces: namespace_* of the same rows
	lkey := naLUNKey
	by := "max by (" + naLUNBy + ") "
	// Harvest LUN latency is in microseconds; the API wants ms.
	win := func(fn, tail string) func(m string, isNS bool) string {
		return func(m string, isNS bool) string {
			sl := ls
			if isNS {
				sl = nss
			}
			return fn + "(" + m + sl + tail + ")"
		}
	}
	sub.run(by+naBoth("lun_avg_write_latency", win("avg_over_time", "[15m]"))+" / 1000", lkey, &p.naW)
	sub.run(norm28(by+naBoth("lun_avg_write_latency", win("quantile_over_time", "[28d]"))+" / 1000"), lkey, &p.naWNorm)
	sub.run(by+naBoth("lun_avg_write_latency", win("max_over_time", "[24h]"))+" / 1000", lkey, &p.naWPk)
	sub.run(by+naBoth("lun_avg_read_latency", win("avg_over_time", "[15m]"))+" / 1000", lkey, &p.naR)
	sub.run(by+naBoth("lun_total_ops", win("avg_over_time", "[15m]")), lkey, &p.naIO)
	sub.run(norm28(by+naBoth("lun_total_ops", func(m string, isNS bool) string {
		sl := ls
		if isNS {
			sl = nss
		}
		return "quantile_over_time(0.5, " + m + sl + "[28d])"
	})), lkey, &p.naIONorm)
	sub.run(by+"(avg_over_time(lun_remote_ops"+ls+"[15m]))", lkey, &p.naRemote)
	sub.run(by+"(avg_over_time(lun_queue_full"+ls+"[15m]))", lkey, &p.naQFull)
	sub.run(lifStateQ(uniq(clusters)), lifStateKey, &p.lifState) // LIF oper state every poll (obj_netapp_lif.go)
	sub.run(by+"(avg_over_time(lun_write_partial_blocks"+ls+"[15m]))", lkey, &p.naPartial)
	for i, mq := range naMix.queries(naLUNBy, ls) {
		sub.run(mq, lkey, &p.naMixV[i])
	}
	vs := fmt.Sprintf("{%s,volume=~%s}", cl, metricRE(uniq(vols))) // no svm matcher: the label may be vserver; the keys below carry svm
	dk := func(l map[string]string) string { return naKeyStr(l["cluster"], l["svm"], l["volume"], l["resource"]) }
	// Where ONTAP spends the time (delay centers), from Harvest's workload
	// detail templates; µs. Volumes in a QoS policy and autovol volumes.
	sub.run("max by (cluster, svm, volume, resource) (avg_over_time({__name__=~\"qos_detail_resource_latency|qos_detail_volume_resource_latency\","+strings.TrimPrefix(vs, "{")+"[15m])) / 1000", dk, &p.naDelay)
	ak := func(l map[string]string) string { return naKeyStr(l["cluster"], l["svm"], l["volume"], l["aggr"]) }
	sub.run("max by (cluster, svm, volume, aggr) (last_over_time(volume_labels"+vs+"[2h]))", ak, &p.aggrOf)
	ns := fmt.Sprintf("{%s,node=~%s}", cl, metricRE(uniq(nodes)))
	nk := func(l map[string]string) string { return naKeyStr(l["cluster"], l["node"]) }
	// Headroom: how far the node CPU is along its latency/throughput curve, 100% = the optimal point.
	sub.run("max by (cluster, node) (avg_over_time(headroom_cpu_current_utilization"+ns+"[15m]) / avg_over_time(headroom_cpu_optimal_point_utilization"+ns+"[15m])) * 100", nk, &p.nodeHead)
	sub.run(naHeadLatQ("cpu", "node", "current_latency", ns), nk, &p.nodeLat)
	sub.run(naHeadLatQ("cpu", "node", "optimal_point_latency", ns), nk, &p.nodeLatOpt)
	sub.run(naHeadDailyQ("cpu", "node", ns), nk, &p.nodeDaily)
	// The node's FC target ports (Harvest fcp object): how busy each is and
	// how often it had more commands outstanding than it takes.
	pk := func(l map[string]string) string { return naKeyStr(l["cluster"], l["node"], l["port"]) }
	sub.run("max by (cluster, node, port) (avg_over_time(fcp_util_percent"+ns+"[15m]))", pk, &p.fcpUtil)
	sub.run("max by (cluster, node, port) (avg_over_time(fcp_threshold_full"+ns+"[15m]))", pk, &p.fcpFull)
	sub.wg.Wait()
	var aggrs []string
	for k := range p.aggrOf {
		if a := k[strings.LastIndex(k, "/")+1:]; a != "" {
			aggrs = append(aggrs, a)
		}
	}
	if len(aggrs) > 0 {
		// Aggregate names repeat too (aggr1_01 on every cluster): by cluster.
		as := fmt.Sprintf("{%s,aggr=~%s}", cl, metricRE(uniq(aggrs)))
		sub.run("max by (cluster, aggr) (avg_over_time(headroom_aggr_current_utilization"+as+"[15m]) / avg_over_time(headroom_aggr_optimal_point_utilization"+as+"[15m])) * 100",
			func(l map[string]string) string { return naKeyStr(l["cluster"], l["aggr"]) }, &p.aggrHead)
		ak := func(l map[string]string) string { return naKeyStr(l["cluster"], l["aggr"]) }
		sub.run(naHeadLatQ("aggr", "aggr", "current_latency", as), ak, &p.aggrLat)
		sub.run(naHeadLatQ("aggr", "aggr", "optimal_point_latency", as), ak, &p.aggrLatOpt)
		sub.run(naHeadDailyQ("aggr", "aggr", as), ak, &p.aggrDaily)
		sub.wg.Wait()
	}
	naDeepQueries(sub, p, cl, nodes, aggrs) // inside the node (diagnose_ontap_deep.go)
	naArrQueries(sub, p, cl, nodes, aggrs)  // HA takeovers, aggregate space (diagnose_arrays.go)
	s.naCulQueries(sub, p, cl, nodes)       // who loads what the LUNs share (diagnose_ontap_culprit.go)
	if len(sub.errs) > 0 {
		q.mu.Lock()
		q.errs = append(q.errs, sub.errs...)
		q.mu.Unlock()
	}
	// ONTAP EMS events of the last day (one cached read shared by every page).
	if es, err := s.loadEMS(24*time.Hour, "24h"); err != nil {
		fail(fmt.Errorf("events: %w", err))
	} else {
		p.ems = p.emsOnLUNs(es)
	}
}

// emsOnLUNs keeps the events that touch one of the VM's NetApp LUNs.
func (p *platformData) emsOnLUNs(es []ontap.Event) []OntapEvent {
	var out []OntapEvent
	for _, e := range es {
		for _, l := range p.na {
			nl := &topology.NALUN{Cluster: l.cluster, SVM: l.svm, Volume: l.volume, LUN: l.lun, Node: l.node}
			vk := naKeyStr(l.cluster, l.svm, l.volume)
			for k := range p.aggrOf {
				if strings.HasPrefix(k, vk+"/") {
					nl.Aggr = strings.TrimPrefix(k, vk+"/")
				}
			}
			if why := emsWhy(e, nl); why != "" {
				out = append(out, OntapEvent{Event: e, Text: e.Text(), Why: why + " (" + l.lun + ")"})
				break
			}
		}
		if len(out) >= 20 {
			break
		}
	}
	return out
}

// emsStrong: an event that explains a slow LUN by itself: the LUN, its
// volume's space, a port, the aggregate or a disk, still active or cleared
// within the hour, error or worse.
func emsStrong(e ontap.Event, now time.Time) bool {
	switch e.Category {
	case "lun", "space", "port", "aggregate", "disk":
	default:
		return false
	}
	recent := e.Active || (!e.Cleared.IsZero() && now.Sub(e.Cleared) < time.Hour)
	return recent && ontap.SevAtLeast(e.Severity, "error")
}

// emsHop lists the events as one step; nil when there are none.
func (p *platformData) emsHop(now time.Time) *DiagHop {
	if len(p.ems) == 0 {
		return nil
	}
	h := &DiagHop{Key: "na-events", Layer: "ONTAP events (EMS)"}
	for _, e := range p.ems {
		st := "ok"
		switch {
		case emsStrong(e.Event, now), emsLUNOffline(e.Event):
			st = "bad"
		case ontap.SevAtLeast(e.Severity, "error"):
			st = "warn"
		}
		when := "raised " + e.At.Local().Format("Jan 2 15:04 MST")
		switch {
		case e.Active:
			when += ", still active"
		case !e.Cleared.IsZero():
			when += ", cleared " + e.Cleared.Local().Format("15:04")
		}
		h.Items = append(h.Items, DiagItem{Name: e.Name, Sub: e.Object() + ", " + e.Why, Link: "#ems-" + e.Category,
			Checks: []Check{{Label: "Event", Unit: "text", State: st, Note: when}}})
	}
	return h
}

// emsLUNOffline: ONTAP took the LUN (or its volume's LUNs) offline and it
// still is. ONTAP logs LUN.offline at notice severity, yet a LUN that is
// offline is no I/O at all for the hosts: as strong as any error.
func emsLUNOffline(e ontap.Event) bool {
	return e.Category == "lun" && e.Active && strings.Contains(strings.ToLower(e.Name), "offline")
}

// emsVerdictText explains an ONTAP EMS event as a cause, per category.
var emsVerdictText = map[string]struct {
	detail string
	next   []string
}{
	"space": {"The volume ran out of space, so ONTAP holds or fails writes until space is freed.",
		[]string{"Grow the volume or free space (snapshots, autosize limit).", "Check the LUN's space reservation and the volume's fractional reserve."}},
	"port": {"An FC port or LIF on the LUN's node went down: the hosts lost those paths and the others carry all the I/O.",
		[]string{"Check the ONTAP port and the switch port it plugs into.", "Check every host still has paths on both fabrics (Health checks)."}},
	"lun": {"ONTAP changed the LUN's state (offline or online): I/O stopped or was retried while it happened.",
		[]string{"Find what took it offline: an admin, a full volume, or a volume move.", "Check the hosts rescanned and every path is back."}},
	"aggregate": {"The aggregate under the LUN's volume reported a fault: every volume on it slows down.",
		[]string{"Check the aggregate's RAID state on the cluster (storage aggregate show-status).", "Look for a reconstruction or a full aggregate."}},
	"disk": {"A disk in the aggregate under the LUN failed or is out of service: reconstruction slows every volume on it.",
		[]string{"Check the reconstruction progress (storage aggregate show-status) and replace the disk."}},
}

// arrayWorst is the slowest device latency now on the VM's PowerFlex and ONTAP devices.
func (p *platformData) arrayWorst() *float64 {
	var w *float64
	for _, m := range []map[string]float64{p.pfW, p.naW, p.vsW} {
		for _, v := range m {
			if w == nil || v > *w {
				v := v
				w = &v
			}
		}
	}
	return w
}

// delayCenter names an ONTAP delay center in plain words, with a short code the verdict uses.
func delayCenter(resource string) (code, name string) {
	r := strings.ToLower(resource)
	switch {
	case strings.Contains(r, "qos_min") || strings.Contains(r, "qos min"):
		return "qosmin", "Other workloads' QoS minimum"
	case strings.Contains(r, "throttle") || strings.Contains(r, "qos"):
		return "throttle", "QoS limit (throttle)"
	case strings.Contains(r, "nvlog") || strings.Contains(r, "nvram"):
		return "nvlog", "NVRAM mirroring to the HA partner"
	case strings.Contains(r, "disk"):
		return "disk", "Disks of the aggregate"
	case strings.Contains(r, "cluster") || strings.Contains(r, "interconnect"):
		return "cluster", "Cluster interconnect (indirect I/O)"
	case strings.Contains(r, "sync") || strings.Contains(r, "repl"):
		return "sync", "SnapMirror Synchronous"
	case strings.Contains(r, "cloud"):
		return "cloud", "FabricPool cloud tier"
	case strings.Contains(r, "flexcache"):
		return "flexcache", "FlexCache origin"
	case strings.Contains(r, "suspend") || r == "cp" || strings.Contains(r, "wafl_susp"):
		return "suspend", "WAFL suspends (consistency points)"
	case strings.Contains(r, "backend") || strings.Contains(r, "dblade") || strings.Contains(r, "data") || strings.Contains(r, "wafl"):
		return "data", "Data processing (node CPU, WAFL)"
	case strings.Contains(r, "frontend") || strings.Contains(r, "nblade") || strings.Contains(r, "protocol"):
		return "frontend", "Protocol processing (node CPU)"
	case strings.Contains(r, "network"):
		return "network", "Network (waiting on the host or fabric)"
	case strings.Contains(r, "cop") || strings.Contains(r, "activation"):
		return "cop", "Volume activation"
	}
	return "other", resource
}

// platformHops builds the PowerFlex and ONTAP hops.
func (p *platformData) platformHops(out *Diagnosis) []DiagHop {
	var hops []DiagHop
	out.naPorts = p.naPortNumbers()
	out.naCul, out.naDeep = &p.cul, &p.deep
	out.naLIFState = map[string]string{} // cluster/lif -> live state; a LIF name taken twice in a cluster shows the one not up
	for k, v := range pickLIFStates(p.lifState) {
		parts := strings.SplitN(k, "/", 3)
		if len(parts) != 3 {
			continue
		}
		ck := parts[0] + "/" + parts[2]
		if old, ok := out.naLIFState[ck]; !ok || lifUp(old) && !lifUp(v) {
			out.naLIFState[ck] = v
		}
	}
	if len(p.pf) > 0 {
		if p.dell != nil { // the PowerMax reads may have one already
			if out.dell == nil {
				out.dell = &dellDiag{}
			}
			out.dell.pfLoud, out.dell.pfSince = p.dell.pfLoud, p.dell.pfSince
		}
		var vols, pools, disks []DiagItem
		poolSeen := map[string]bool{}
		for _, r := range p.pf {
			id := r.system + "/" + r.volume
			now, norm := ptr(p.pfW, id), ptr(p.pfWNorm, id)
			lat := Check{Label: "Write latency", Unit: "ms", Now: now, Peak: ptr(p.pfWPk, id), Normal: norm, State: storageLatCheck(now, norm)}
			if lat.State == "bad" || lat.State == "warn" {
				lat.Note = normNote(now, norm)
			}
			rn := ptr(p.pfRNorm, id)
			rd := Check{Label: "Read latency", Unit: "ms", Now: ptr(p.pfR, id), Normal: rn, State: storageLatCheck(ptr(p.pfR, id), rn)}
			vols = append(vols, DiagItem{Name: r.volume, Sub: "PowerFlex " + r.system + ", pool " + r.pool, Link: objHref("pflex-volume", "system", r.system, "volume", r.volume),
				Checks: []Check{lat, rd, iopsCheck(ptr(p.pfIO, id), ptr(p.pfIONorm, id)), ioSizeCheck(pfMix.mix(p.pfMixV, id), lat.State)}})
			pk := r.system + "/" + r.pool
			if poolSeen[pk] {
				continue
			}
			poolSeen[pk] = true
			mb := func(m map[string]float64) *float64 {
				if v, ok := m[pk]; ok {
					v /= 1 << 20
					return &v
				}
				return nil
			}
			reb := limitCheck("Rebuild traffic", "MB/s", mb(p.poolRebuild), nil, rebuildMBs, rebuildMBs)
			if reb.State == "bad" {
				reb.Note = "PowerFlex is re-protecting data after a disk or node failure"
			}
			bal := limitCheck("Rebalance traffic", "MB/s", mb(p.poolRebal), nil, rebalanceMBs/2, rebalanceMBs)
			deg := Check{Label: "Data not fully protected", Unit: "GB", State: "nodata"}
			if v, ok := p.poolDeg[pk]; ok {
				g := v / (1 << 30)
				deg.Now, deg.State = &g, "ok"
				if g > 0 {
					deg.State, deg.Note = "bad", "degraded or failed capacity: a rebuild is due or running"
				}
			}
			pools = append(pools, DiagItem{Name: r.pool, Sub: "pool on " + r.system, Link: objHref("pflex-pool", "system", r.system, "pool", r.pool), Checks: []Check{reb, bal, deg, pfPoolIOPSCheck(ptr(p.poolIO, pk), ptr(p.poolIOn, pk), ptr(p.poolWIO, pk), ptr(p.poolWIOn, pk))}})
			if items := p.pfSDSItems(r.system, r.pool, pk); items != nil { // state, disk and rebalance per SDS (diagnose_pflex_sds.go)
				disks = append(disks, items...)
				continue
			}
			// The slowest disk of each SDS in the pool, worst first.
			type sd struct {
				sds string
				ms  float64
			}
			var list []sd
			for k, v := range p.sdsDisk {
				if strings.HasPrefix(k, pk+"/") {
					list = append(list, sd{strings.TrimPrefix(k, pk+"/"), v})
				}
			}
			sort.Slice(list, func(i, j int) bool {
				return list[i].ms > list[j].ms || list[i].ms == list[j].ms && list[i].sds < list[j].sds
			})
			for i, x := range list {
				if i >= 6 {
					break
				}
				ms := x.ms
				c := limitCheck("Slowest disk, write", "ms", &ms, ptr(p.sdsDiskPk, pk+"/"+x.sds), diskWarn, diskBad)
				if c.State == "bad" {
					c.Note = "every volume in the pool has data on this disk"
				}
				disks = append(disks, DiagItem{Name: x.sds, Sub: "SDS in pool " + r.pool, Link: objHref("pflex-sds", "system", r.system, "sds", x.sds), Checks: []Check{c}})
			}
		}
		if h := p.pfSDCHop(); h != nil { // the host's SDC (diagnose_arrays.go)
			hops = append(hops, *h)
		}
		hops = append(hops, DiagHop{Key: "pf-volume", Layer: "PowerFlex volume", Items: vols},
			DiagHop{Key: "pf-pool", Layer: "PowerFlex pool", Items: pools})
		hops = append(hops, p.pfRiskHops()...) // mapping limit, pool settings and maintenance (diagnose_pflex_risk.go)
		if len(disks) > 0 {
			hops = append(hops, DiagHop{Key: "pf-disk", Layer: "PowerFlex disks", Items: disks})
		} else {
			out.NotCollected = append(out.NotCollected, "PowerFlex per-disk latency: the gateway did not report it (needs the SDS and device lists).")
		}
		out.NotCollected = append(out.NotCollected,
			"PowerFlex network between this host (SDC) and the SDSs, the SDS-to-SDS data network (every write is mirrored from one SDS to another before it is acknowledged), SDS CPU, and data role-switching: the REST API does not report them. When the volume is slow and the pool, the SDSs and their disks are fine, look there.")
	}
	if len(p.vs) > 0 {
		hops = append(hops, p.vastHops(out)...)
	}
	if len(p.serials) > 0 || len(p.nsNA) > 0 {
		if len(p.na) == 0 {
			out.NotCollected = append(out.NotCollected, fmt.Sprintf("NetApp LUN numbers: Harvest has no LUN with serial %s (lun_labels): the cluster may not be polled, or the LUN template is off.", strings.Join(p.serials, ", ")))
			return hops
		}
		var luns, where, nodes []DiagItem
		volSeen, nodeSeen := map[string]bool{}, map[string]bool{}
		for _, l := range p.na {
			id := naKeyStr(l.cluster, l.svm, l.volume, l.lun)
			now, norm := ptr(p.naW, id), ptr(p.naWNorm, id)
			lat := Check{Label: "Write latency", Unit: "ms", Now: now, Peak: ptr(p.naWPk, id), Normal: norm, State: storageLatCheck(now, norm)}
			if lat.State == "bad" || lat.State == "warn" {
				lat.Note = normNote(now, norm)
			}
			rd := Check{Label: "Read latency", Unit: "ms", Now: ptr(p.naR, id), State: stateOf(ptr(p.naR, id))}
			ind := Check{Label: "I/O through the partner node", Unit: "%", State: "nodata"}
			if tot, ok := p.naIO[id]; ok && tot > 0 {
				ind = limitCheck(ind.Label, "%", pctOf(p.naRemote[id], tot), nil, indirectWarn, indirectBad)
				if ind.State != "ok" {
					ind.Note = "the host uses non-optimised paths (ALUA): I/O crosses the cluster interconnect"
				}
			}
			qf := limitCheck("Queue full answers", "count", ptr(p.naQFull, id), nil, 1, 100)
			if qf.State != "ok" && qf.State != "nodata" {
				qf.Note = "the LUN told the host to back off"
			}
			mis := limitCheck("Misaligned writes", "%", ptr(p.naPartial, id), nil, partialWarn, partialBad)
			if mis.State == "bad" || mis.State == "warn" {
				mis.Note = "writes that do not start on a 4 KB block: ONTAP reads the block first (read-modify-write)"
			}
			luns = append(luns, DiagItem{Name: l.lun, Sub: fmt.Sprintf("NetApp %s, SVM %s, volume %s", l.cluster, l.svm, l.volume),
				Checks: []Check{lat, rd, iopsCheck(ptr(p.naIO, id), ptr(p.naIONorm, id)), ind, qf, mis, ioSizeCheck(naMix.mix(p.naMixV, id), lat.State)}})
			vk := naKeyStr(l.cluster, l.svm, l.volume)
			if !volSeen[vk] {
				volSeen[vk] = true
				var total float64
				type dc struct {
					code, name string
					ms         float64
				}
				var dcs []dc
				for k, v := range p.naDelay {
					if strings.HasPrefix(k, vk+"/") {
						code, name := delayCenter(strings.TrimPrefix(k, vk+"/"))
						dcs = append(dcs, dc{code, name, v})
						total += v
					}
				}
				sort.Slice(dcs, func(i, j int) bool { return dcs[i].ms > dcs[j].ms })
				for i, x := range dcs {
					if x.ms < 0.05 && i > 0 {
						continue
					}
					ms := x.ms
					c := Check{Label: "Time spent here", Unit: "ms", Now: &ms, State: "ok"}
					if total > 0 {
						c.Note = fmt.Sprintf("%.0f%% of the volume's latency", 100*ms/total)
						if i == 0 && ms >= 1 && ms >= 0.4*total {
							c.State = "bad"
						}
					}
					where = append(where, DiagItem{Name: x.name, Sub: "volume " + l.volume + " on " + l.cluster, Link: "#" + x.code, Checks: []Check{c}})
				}
			}
			if nk := naKeyStr(l.cluster, l.node); !nodeSeen[nk] {
				nodeSeen[nk] = true
				lat, opt := ptr(p.nodeLat, nk), ptr(p.nodeLatOpt, nk)
				c := headCheck("Node CPU headroom used", "node", ptr(p.nodeHead, nk), latPctOf(lat, opt), ptr(p.nodeDaily, nk))
				items := []Check{c}
				if lc := headLatCheck("Node latency, % of its optimal point's", lat, opt); lc.Label != "" {
					items = append(items, lc)
				}
				for k := range p.aggrOf {
					if strings.HasPrefix(k, vk+"/") {
						a := strings.TrimPrefix(k, vk+"/")
						akk := naKeyStr(l.cluster, a)
						alat, aopt := ptr(p.aggrLat, akk), ptr(p.aggrLatOpt, akk)
						items = append(items, headCheck("Aggregate "+a+" headroom used", "aggregate", ptr(p.aggrHead, akk), latPctOf(alat, aopt), ptr(p.aggrDaily, akk)))
						if lc := headLatCheck("Latency of aggregate "+a+", % of its optimal point's", alat, aopt); lc.Label != "" {
							items = append(items, lc)
						}
					}
				}
				items = append(items, p.fcpChecks(nk)...)
				nodes = append(nodes, DiagItem{Name: l.node, Sub: naNodeSub(p.na, l.cluster, l.node), Checks: items})
			}
		}
		hops = append(hops, DiagHop{Key: "na-lun", Layer: "NetApp LUN", Items: luns})
		if len(where) > 0 {
			hops = append(hops, DiagHop{Key: "na-where", Layer: "Where ONTAP spends the time", Items: where})
		} else {
			out.NotCollected = append(out.NotCollected, "Where ONTAP spends the time (delay centers): Harvest's WorkloadDetail templates are not enabled, so node and aggregate headroom stand in.")
		}
		hops = append(hops, DiagHop{Key: "na-node", Layer: "NetApp node and aggregate", Items: nodes})
		if h := p.naArrHop(); h != nil { // HA takeovers, aggregate space (diagnose_arrays.go)
			hops = append(hops, *h)
		}
		if h := p.naDeepHop(); h != nil { // inside the node (diagnose_ontap_deep.go)
			hops = append(hops, *h)
		}
		if h := p.emsHop(p.at); h != nil {
			hops = append(hops, *h)
		}
	}
	for i := range hops {
		for j := range hops[i].Items {
			hops[i].Items[j].Status = worst(hops[i].Items[j].Checks)
		}
	}
	return hops
}

// fcpChecks are the busiest FC target port of an ONTAP node ("cluster/node"):
// utilisation and how often it ran out of command slots (queue full to the hosts).
func (p *platformData) fcpChecks(node string) []Check {
	worstOf := func(m map[string]float64) (port string, v *float64) {
		for k, x := range m {
			if pt, ok := strings.CutPrefix(k, node+"/"); ok && !strings.Contains(pt, "/") && (v == nil || x > *v || x == *v && pt < port) {
				x := x
				port, v = pt, &x
			}
		}
		return port, v
	}
	up, u := worstOf(p.fcpUtil)
	fp, f := worstOf(p.fcpFull)
	if u == nil && f == nil {
		return nil
	}
	uc := limitCheck("FC target port utilisation", "%", u, nil, fcpUtilWarn, fcpUtilBad)
	if up != "" {
		uc.Note = "busiest port " + up
	}
	fc := limitCheck("FC target port queue full", "per s", f, nil, fcpFullWarn, fcpFullBad)
	if fc.State == "bad" || fc.State == "warn" {
		fc.Note = "port " + fp + ": more commands outstanding than it takes, so hosts are told to wait"
	}
	return []Check{uc, fc}
}

// hostChecks are the VM-side checks: its queued I/O, CPU ready and how many
// other VMs on the same host are slow too.
func (p *platformData) hostChecks() []Check {
	oio := limitCheck("Outstanding I/O (queued in ESXi)", "count", ptr(p.oio, ""), nil, oioWarn, oioBad)
	if oio.State == "bad" || oio.State == "warn" {
		oio.Note = "more I/O in flight than the virtual disks can queue: it waits in ESXi (KAVG/QAVG)"
	}
	rdy := limitCheck("CPU ready", "%", ptr(p.ready, ""), nil, readyWarn, readyBad)
	if rdy.State == "bad" || rdy.State == "warn" {
		rdy.Note = "the VM waits for a physical CPU: the application is slow even when storage is not"
	}
	others := Check{Label: "Other VMs on this host that are slow", Unit: "count", State: "nodata"}
	if p.hostNow != nil { // the host's VMs only, not their namesakes elsewhere
		p.hostNow, p.hostNorm = p.vi.pick(p.hostNow, p.hostVMs), p.vi.pick(p.hostNorm, p.hostVMs)
	}
	if len(p.hostNow) > 0 {
		n := 0
		for vm, v := range p.hostNow {
			v := v
			if isSlow(&v, ptr(p.hostNorm, vm)) {
				n++
			}
		}
		f := float64(n)
		others.Now, others.State = &f, "ok"
		others.Note = fmt.Sprintf("%d of %d", n, len(p.hostNow))
		if n >= 2 && float64(n) >= 0.3*float64(len(p.hostNow)) {
			others.State, others.Note = "bad", fmt.Sprintf("%d of the %d other VMs on %s are slow", n, len(p.hostNow), p.host)
		}
	}
	return append([]Check{oio, rdy, others}, p.limitChecks()...)
}

// limitChecks are the VM's own limits set in vCenter, only where one is
// set: each capped virtual disk ("scsi0:1: 150 IOPS limit, the VM does 150",
// bad when the VM's IOPS sit at 90% of the disk's limit or more: ESXi holds
// the rest back in its queue) and its CPU limit (a value to read next to CPU ready).
func (p *platformData) limitChecks() []Check {
	var out []Check
	if len(p.diskLimit) > 0 {
		disks := make([]string, 0, len(p.diskLimit))
		for d := range p.diskLimit {
			disks = append(disks, d)
		}
		sort.Strings(disks)
		low := math.Inf(1)
		var parts []string
		for _, d := range disks {
			low = min(low, p.diskLimit[d])
			parts = append(parts, fmt.Sprintf("%s at %s IOPS", d, kNum(p.diskLimit[d]))) // no ": " (Detective keeps a note up to it)
		}
		// a text check: the cell reads the disks and their limits (Detective keeps a text check's value)
		c := Check{Label: "Virtual disk IOPS limit (vCenter)", Unit: "text", Now: &low, State: "ok", Note: strings.Join(parts, ", ")}
		r, ok1 := p.vmRIOPS[""]
		w, ok2 := p.vmWIOPS[""]
		if io := r + w; ok1 || ok2 {
			c.Note += fmt.Sprintf("; the VM does %s IOPS", kNum(io))
			if io >= 0.9*low {
				c.State = "bad"
			}
		}
		out = append(out, c)
	}
	if v, ok := p.cpuLimit[""]; ok && v > 0 {
		out = append(out, Check{Label: "CPU limit (vCenter)", Unit: "MHz", Now: &v, State: "ok", Note: "a cap set on the VM: it never gets more CPU than this"})
	}
	return out
}

func iopsCheck(now, norm *float64) Check {
	c := Check{Label: "IOPS", Unit: "iops", Now: now, Normal: norm, State: stateOf(now)}
	if now != nil && norm != nil && *norm > 0 && *now / *norm >= lim().IOPSJump {
		c.State, c.Note = "warn", ratioText(*now / *norm)+" its normal: the workload grew"
	}
	return c
}

func pctOf(part, total float64) *float64 {
	v := 100 * part / total
	if math.IsNaN(v) {
		return nil
	}
	return &v
}

// fabricOff tells whether a switch port on the path has a fault the fabric
// rules explain (credit loss, TxWait, CRC errors, line rate).
func fabricOff(find func(k, label string, states ...string) (*DiagItem, *Check)) bool {
	for _, side := range []string{"host-port", "array-port"} {
		for _, l := range []string{"Credit loss", "TxWait", "CRC errors", "Utilisation"} {
			if it, _ := find(side, l, "bad"); it != nil {
				return true
			}
		}
	}
	return false
}

// platformVerdict explains a slow VM on PowerFlex or ONTAP. It is called
// with the same set/find helpers as the PowerMax rules.
func platformVerdict(d *Diagnosis, find func(k, label string, states ...string) (*DiagItem, *Check),
	set func(key, code, title, detail string, next ...string)) {
	if !d.VM.Slow {
		return
	}
	vmNow := d.VM.WriteNow
	// carries: the volume is slow itself or holds half the VM's latency.
	// A bad array-side cause (rebuild, slow disk, queue full) only needs the
	// volume off its normal: the rest of the VM's latency may sit elsewhere,
	// but the array's fault is still real and named first.
	carries := func(c *Check) bool {
		return c != nil && (c.State == "bad" || vmNow == nil || *c.Now >= 0.5**vmNow)
	}
	if vastVerdict(find, set, carries) {
		return
	}
	// PowerFlex. Every fault rule that fires is recorded (diagnose_rank.go weighs them).
	fired := false
	fired = pfSDCVerdict(d, find, set) // the host's SDC cut off from the MDM (diagnose_arrays.go)
	// A mapping limit, an unlimited rebuild, an SDS in maintenance (diagnose_pflex_risk.go).
	fired = pfRiskVerdict(d, find, set) || fired
	if it, c := find("pf-volume", "Write latency", "bad", "warn"); it != nil {
		failed := pfFailedSDS(d) // the SDS the rebuild re-protects (diagnose_dell_culprit.go)
		if p, r := find("pf-pool", "Rebuild traffic", "bad"); p != nil {
			title, detail, next := pfRebuildWords(d, p, r, it, c, failed)
			set("pf-pool", "pf-rebuild", title, detail, next...)
			fired = true
		}
		if p, r := find("pf-pool", "Data not fully protected", "bad"); p != nil {
			title, first := fmt.Sprintf("PowerFlex pool %s is degraded", p.Name), "In PowerFlex Manager, find the failed or removed SDS or disk."
			if failed != nil {
				title += fmt.Sprintf(": SDS %s is %s", failed.Name, strings.ToLower(sdsStateOf(failed)))
				first = fmt.Sprintf("Bring SDS %s back (PowerFlex Manager > SDSs: network, power or the SDS service), or replace it; its data is being re-protected on the other SDSs.", failed.Name)
			}
			set("pf-pool", "pf-degraded", title,
				fmt.Sprintf("%s of data in the pool is not fully protected, so PowerFlex is or will be rebuilding it. That work competes with the VMs' I/O.", valText(r.Now, "GB")),
				first,
				"Check the pool's rebuild I/O priority and SDS network throttling (Dell KB 000059280).")
			fired = true
		}
		if p, r := find("pf-pool", "Rebalance traffic", "bad"); p != nil {
			title, detail, next := pfRebalanceWords(d, p, r)
			set("pf-pool", "pf-rebalance", title, detail, next...)
			fired = true
		}
		if s, r := find("pf-disk", "Slowest disk", "bad"); s != nil {
			set("pf-disk", "pf-disk", fmt.Sprintf("A disk on PowerFlex SDS %s is slow: %s", s.Name, msText(r.Now)),
				"PowerFlex spreads every volume over every disk in the pool, so one slow disk slows all of them.",
				"Check that disk's errors and SMART health on the SDS (scli --query_device).",
				"If it is failing, take it out of the pool; PowerFlex rebuilds its data on the others.")
			fired = true
		}
		// What is left when no fault fired: the pool's load, the SDS network, the volume alone.
		if fired || !carries(c) {
			goto ontap
		}
		if p, r := find("pf-pool", "IOPS", "warn"); p != nil {
			title, detail, next := pfPoolLoadWords(d, p, r)
			set("pf-pool", "pf-pool-load", title, detail, next...)
			return
		}
		if r := findCheck(it, "Read latency"); r != nil && r.State == "ok" {
			// Writes go to two SDSs (the primary mirrors to the secondary);
			// reads come from the primary only. Slow writes with normal reads
			// point at the SDS-to-SDS network.
			set("pf-volume", "pf-sds-network", fmt.Sprintf("PowerFlex writes to %s are slow while reads are normal", it.Name),
				fmt.Sprintf("Writes take %s%s; reads are normal at %s. Every write is copied from one SDS to another before it is acknowledged, reads are not, so the time is lost between the SDSs: no rebuild, no rebalance and no slow disk.", msText(c.Now), againstNorm(c.Normal), msText(r.Now))+largeIOText(findCheck(it, "I/O size")),
				"Check the SDS-to-SDS data network: retransmits, drops, MTU, and the switch ports between the SDS nodes (often after switch maintenance).",
				"On each SDS: scli --query_diag_counters, a climbing NET_LONG_RCV_GRP_PROCESS points at this (Dell KB 000223654).")
			return
		}
		set("pf-volume", "pf-volume", fmt.Sprintf("PowerFlex volume %s is slow, but its pool and disks are fine", it.Name),
			fmt.Sprintf("The volume answers in %s%s with no rebuild, no rebalance and no slow disk. What is left is what SANset cannot see: the network between this host and the SDSs, or the SDSs' CPU.", msText(c.Now), againstNorm(c.Normal))+largeIOText(findCheck(it, "I/O size")),
			"Check the data network between this ESXi host and the SDSs: drops, errors, MTU.",
			"Check SDS CPU and memory, and data role-switching (Dell KB 000450312).")
		return
	}
ontap:
	// ONTAP.
	if it, c := find("na-lun", "Write latency", "bad", "warn"); it != nil {
		fired := false
		// An EMS event on the LUN, its volume, aggregate or node that is
		// active (or cleared within the hour) names the cause outright.
		if ev, ec := find("na-events", "Event", "bad"); ev != nil {
			naEMSVerdict(d, it, c, ev, ec, set)
			fired = true
		}
		if n, fc := find("na-node", "FC target port queue full", "bad"); n != nil {
			set("na-node", "na-fcp-port", fmt.Sprintf("NetApp node %s's FC target port is out of command slots", n.Name),
				fmt.Sprintf("Its FC port %s ran out of command slots %s times a second, so ONTAP answered queue full and the hosts held their I/O back. The LUN, node and disks are not the limit.", strings.SplitN(strings.TrimPrefix(fc.Note, "port "), ":", 2)[0], num(fc.Now)),
				"Spread the hosts over more ONTAP FC ports or LIFs (zoning and portsets), so no single port carries too many initiators.",
				"Check the ESXi HBA queue depth: many hosts with a deep queue on one port overrun it.")
			fired = true
		}
		if l, mc := find("na-lun", "Misaligned writes", "bad"); l != nil {
			who, fix := naMisalignedWho(d, l.Name) // the VM whose new writes are misaligned (diagnose_ontap_culprit.go)
			title := fmt.Sprintf("NetApp LUN %s gets misaligned writes", l.Name)
			next := []string{"Check the LUN's OS type (lun show -fields ostype) matches the host: vmware for VMFS datastores, the guest OS for RDMs.",
				"Check the guest's partition starts on a 4 KB boundary (old Windows 2003 or Linux partitions start at sector 63)."}
			if who != "" {
				title = fmt.Sprintf("NetApp LUN %s gets misaligned writes from VM %s", l.Name, d.naCul.misVM.vm)
				next = append([]string{fix}, next[0])
			}
			set("na-lun", "na-misaligned", title,
				fmt.Sprintf("%s of its writes do not start on a 4 KB block, so ONTAP reads each block before writing it. That turns one write into a read and a write.", pctText(mc.Now))+who,
				next...)
			fired = true
		}
		// Inside the node (diagnose_ontap_deep.go): port errors, a slow disk, a
		// SnapMirror transfer, a noisy neighbour, back-to-back CPs, a CPU domain,
		// busy disks. Before the delay centers: each rule fires only when the top
		// delay center agrees, and names the place more precisely than it.
		fired = naArrVerdict(d, it, c, find, set) || fired // a takeover, a full aggregate (diagnose_arrays.go)
		deep := naDeepVerdict(d, it, c, find, set)
		fired = fired || deep
		// The delay center alone is the coarse form of what the deep rules name.
		if w, wc := find("na-where", "Time spent here", "bad"); w != nil && !deep {
			code := strings.TrimPrefix(w.Link, "#")
			if code == "network" && fabricOff(find) {
				return // ONTAP waits on the fabric: the switch port rules below name the port
			}
			share := wc.Note
			type txt struct {
				title, detail string
				next          []string
			}
			t := map[string]txt{
				"throttle": {"NetApp holds the LUN back on purpose: its QoS limit",
					"ONTAP delays the LUN's I/O to keep it under the maximum of a QoS policy set on the LUN or on its volume. It is a setting, not a fault.",
					[]string{"Find where the policy sits (lun show -fields qos-policy-group, volume show -fields qos-policy-group) and check its maximum (qos policy-group show) against what the application needs now. \"What changed\" on the VM page says when it was set.", "See which VMs on the datastore drive the IOPS."}},
				"qosmin": {"Other volumes' QoS minimums take the node's capacity",
					"Volumes with a QoS minimum (floor) are served first, so volumes without one wait.",
					[]string{"Review the QoS minimums on this node."}},
				"disk": {"The NetApp aggregate's disks are busy",
					"Most of the time is spent reading from or writing to the aggregate's disks.",
					[]string{"Check the aggregate's disk utilisation and headroom (Harvest disk dashboard).", "Look for a disk reconstruction, scrub or a volume move on the aggregate; move a busy volume to a quieter aggregate."}},
				"data": {"The NetApp node's data processing (WAFL) is the bottleneck",
					"Most of the time is spent in the node's CPU handling the data.",
					[]string{"Check the node's CPU headroom and what else runs on it (deduplication, compression, SnapMirror).", "Move busy volumes to the HA partner."}},
				"suspend": {"NetApp writes wait on consistency points",
					"WAFL suspends I/O while it writes consistency points: usually back-to-back CPs, the disks cannot keep up with the write rate.",
					[]string{"Check the aggregate's disk utilisation and back-to-back CPs.", "Spread the write load to another aggregate."}},
				"nvlog": {"NetApp writes wait for NVRAM mirroring to the HA partner",
					"Every write is mirrored to the partner node's NVRAM before it is acknowledged; that step is slow.",
					[]string{"Check the HA partner's load and the HA interconnect."}},
				"cluster": {"NetApp I/O takes the indirect path through the cluster interconnect",
					"The host sends I/O to a node that does not own the LUN, so every I/O crosses to the owner.",
					[]string{"Check the ESXi path policy uses the active-optimised paths (ALUA) to the owning node.", "This often follows a volume move or a takeover."}},
				"network": {"NetApp waits on the host or fabric for the data",
					"ONTAP is waiting for the host to send write data (after XFER_RDY) or to take read data: the delay is outside the array.",
					[]string{"Check the switch ports on the path (rows above) for TxWait and errors.", "Check the HBA queue and driver on the host."}},
				"frontend": {"The NetApp node's protocol processing is busy",
					"The node's CPU is busy handling FC or iSCSI protocol work.",
					[]string{"Check the node's CPU headroom and spread LUNs to the HA partner."}},
				"sync": {"NetApp writes wait for SnapMirror Synchronous",
					"Each write waits for the remote copy before it is acknowledged.",
					[]string{"Check the replication link latency and the destination cluster."}},
				"cloud": {"NetApp reads come from the FabricPool cloud tier",
					"The data was cold and tiered out; reading it back from the object store is slow.",
					[]string{"Check the volume's tiering policy."}},
			}[code]
			if t.title == "" {
				t = txt{"NetApp spends the time in " + strings.ToLower(w.Name), "This part of ONTAP takes most of the LUN's latency.", []string{"Look at that part of the node in Harvest."}}
			}
			if code == "throttle" { // the policy, where it sits, who shares it and who used it up (diagnose_ontap_culprit.go)
				if ti, de, nx, ok := naThrottleText(d, it); ok {
					t = txt{ti, de, nx}
				}
			}
			set("na-where", "na-"+code, t.title, naWhereText(c, wc, w.Name, share, t.detail), t.next...)
			fired = true
		}
		if n, nc := find("na-node", "Node CPU headroom", "bad"); n != nil {
			set("na-node", "na-node", fmt.Sprintf("NetApp node %s is past its optimal point (CPU at %s of it)", n.Name, pctText(nc.Now)),
				fmt.Sprintf("Its CPU is at %s of its optimal point%s. ONTAP measures where each node sits on its own latency/utilisation curve; past the optimal point a little more work costs a lot more latency, so every LUN the node owns slows down.%s",
					pctText(nc.Now), naHeadLatWords(findCheck(n, "Node latency")), naHeadTrendWords(nc)),
				"Find what else the node is doing (Harvest node dashboard, or the step below): busy volumes, efficiency jobs, SnapMirror.",
				fmt.Sprintf("Watch it live: qos statistics resource cpu show -node %s; move busy volumes to the HA partner.", n.Name))
			fired = true
		}
		if n, nc := naAggrHead(find); n != nil {
			a := strings.TrimSuffix(strings.TrimPrefix(nc.Label, "Aggregate "), " headroom used")
			who, next := "", []string{"See which volumes drive it (the aggregate page lists its volumes and VMs, busiest first) and move a busy one to a quieter aggregate (volume move start).",
				"Look for a scrub, reconstruction or SnapMirror transfer on the aggregate."}
			if w := naDiskLoader(d, a); w != nil { // the LUN that loads it (diagnose_ontap_culprit.go)
				who = " Who loads it: " + w.text() + "."
				next = []string{fmt.Sprintf("Move LUN %s to a quieter aggregate (its volume: volume move start -vserver %s -volume %s -destination-aggregate <aggr>) or cap it with its own QoS policy.", w.lun, w.svm, w.volume), next[1]}
			}
			set("na-node", "na-aggr", fmt.Sprintf("NetApp aggregate %s is past its optimal point (%s of it)", a, pctText(nc.Now)),
				fmt.Sprintf("Aggregate %s's disks are at %s of their optimal point%s. Past that point ONTAP says latency climbs fast for little more work: its disks are the limit.%s",
					a, pctText(nc.Now), naHeadLatWords(findCheck(n, "Latency of aggregate "+a)), naHeadTrendWords(nc))+who,
				next...)
			fired = true
		}
		if l, lc := find("na-lun", "I/O through the partner node", "bad"); l != nil {
			if ti, de, nx, ok := naIndirectText(d, l); ok { // the owning node's LIFs are down (diagnose_ontap_culprit.go)
				set("na-lun", "na-indirect", ti, fmt.Sprintf("%s of the LUN's I/O arrives on the node that does not own it. ", pctText(lc.Now))+de, nx...)
			} else {
				set("na-lun", "na-indirect", "NetApp I/O takes the indirect path through the partner node",
					fmt.Sprintf("%s of the LUN's I/O arrives on the node that does not own it and crosses the cluster interconnect. The owning node's FC LIFs read up, so the host itself picks the partner's paths.", pctText(lc.Now)),
					"Check the host's paths to this LUN from vCenter (vSphere Client: host > Configure > Storage Devices > Paths, or PowerCLI Get-ScsiLunPath): the paths to the owning node should be Active (I/O) under VMW_SATP_ALUA; a LUN moved to another node (volume move, takeover) needs a rescan.")
			}
			fired = true
		}
		if !carries(c) {
			return
		}
		// The LUN's own workload grew: recorded beside the faults too (it is
		// what loads the node or aggregate they name).
		if l, lc := find("na-lun", "IOPS", "warn"); l != nil {
			key := "na-lun"
			if fired {
				key = "?na-lun" // behind a fault above: a candidate, never the fallback
			}
			set(key, "na-lun-load", fmt.Sprintf("NetApp LUN %s is slow because its own workload grew", l.Name), "Its IOPS is "+lc.Note+". The node and aggregate are within limits.",
				"Find which VMs on the datastore drive the extra IOPS.")
			return
		}
		if fired {
			return // the catch-alls below say "nothing else is": not when a rule above fired
		}
		if w, _ := find("na-where", "Time spent here", "ok", "warn", "bad", "nodata"); w == nil {
			// No delay centers: Harvest's WorkloadDetail templates are off, so
			// ONTAP's own split (disk, CPU, network, QoS) is not known.
			set("na-lun", "na-lun-nodetail", fmt.Sprintf("NetApp LUN %s is slow; ONTAP's breakdown of where the time goes is not collected", it.Name),
				fmt.Sprintf("The LUN answers in %s%s, and the node and aggregate are within limits. Without the per-volume delay centers SANset cannot tell disk, CPU, network or a QoS limit apart.", msText(c.Now), againstNorm(c.Normal))+largeIOText(findCheck(it, "I/O size")),
				"On the cluster: qos statistics volume latency show -vserver <svm> -volume <volume> splits the latency the same way.",
				"Turn on Harvest's WorkloadDetailVolume template (it reads the per-volume workloads ONTAP keeps for every volume, QoS policy or not).")
			return
		}
		set("na-lun", "na-lun", fmt.Sprintf("NetApp LUN %s is slow, and nothing else on the path is", it.Name),
			fmt.Sprintf("The LUN answers in %s%s while the node and aggregate are within limits.", msText(c.Now), againstNorm(c.Normal))+largeIOText(findCheck(it, "I/O size")),
			"Turn on Harvest's WorkloadDetail templates to see where ONTAP spends the time.",
			"Check the volume in ONTAP: QoS policy, SnapMirror, efficiency jobs.")
	}
}

// naWhereText: the LUN's latency, then where its volume spends its time. The
// share is of the VOLUME's latency (ONTAP's per-volume breakdown), so it is
// not put next to the LUN's number ("11 ms of the LUN's 15 ms ... (99%)").
func naWhereText(lun, where *Check, name, share, detail string) string {
	if share != "" {
		share = " (" + share + ")"
	}
	if name != "" {
		name = lowerFirst(name)
	}
	return fmt.Sprintf("The LUN answers in %s (%s). Its volume spends %s per I/O in %s%s. %s",
		msText(lun.Now), normText(lun.Normal), msText(where.Now), name, share, detail)
}

// naPortNums are one ONTAP FC target port's queue full answers per second
// and its link errors (worst poll of the last hour); nil when not read.
type naPortNums struct{ Full, Err *float64 }

// naPortNumbers keys the node FC port numbers by cluster/node/port.
func (p *platformData) naPortNumbers() map[string]naPortNums {
	out := map[string]naPortNums{}
	for k, v := range p.fcpFull {
		v := v
		n := out[k]
		n.Full = &v
		out[k] = n
	}
	for k, v := range p.deep.fcpErr {
		v := v
		n := out[k]
		n.Err = &v
		out[k] = n
	}
	return out
}

// naTportChecks adds to each NetApp LIF of the "Array target ports, per
// path" step its home port's queue full and link errors, so the step names
// the port (0e or 0f) that refuses commands or corrupts frames.
func naTportChecks(h *DiagHop, ports []TargetPortHealth, nums map[string]naPortNums, lifState map[string]string) {
	if h == nil || len(nums)+len(lifState) == 0 {
		return
	}
	for i := range h.Items {
		if i >= len(ports) || ports[i].Platform != "netapp" || ports[i].Name != h.Items[i].Name {
			continue
		}
		if st, ok := lifState[ports[i].System+"/"+ports[i].Name]; ok {
			c := Check{Label: "LIF state", Unit: "text", State: "ok", Note: st}
			if !lifUp(st) {
				c.State = "bad"
				// A down LIF carries nothing: its busy and throughput are not a load.
				// The node port's busy % and latency and the MDS port's numbers
				// belong to the port it shares with other LIFs: not shown on it.
				for j := range h.Items[i].Checks {
					ck := &h.Items[i].Checks[j]
					switch {
					case ck.Label == "Busy" || ck.Label == "Latency" || strings.HasPrefix(ck.Label, "MDS port"):
						ck.Now, ck.Peak, ck.State, ck.Note = nil, nil, "nodata", "LIF down"
					case ck.State != "nodata":
						ck.State = "ok"
					}
				}
			}
			h.Items[i].Checks = append([]Check{c}, h.Items[i].Checks...)
			h.Items[i].Status = worst(h.Items[i].Checks)
		}
		node, port, ok := strings.Cut(ports[i].Sub, " ")
		if !ok {
			continue
		}
		n, ok := nums[naKeyStr(ports[i].System, node, port)]
		if !ok {
			continue
		}
		it := &h.Items[i]
		if n.Full != nil {
			c := limitCheck("Queue full answers (port "+port+")", "per s", n.Full, nil, fcpFullWarn, fcpFullBad)
			if c.State == "bad" || c.State == "warn" {
				c.Note = "more commands outstanding than the port takes: hosts are told to wait"
			}
			it.Checks = append(it.Checks, c)
		}
		if n.Err != nil {
			c := limitCheck("Link errors (port "+port+", worst minute of the last hour)", "count", n.Err, nil, naFcpErrWarn, naFcpErrBad)
			if c.State != "ok" {
				c.Note = "CRC, invalid words, loss of sync or signal, link failures"
			}
			it.Checks = append(it.Checks, c)
		}
		it.Status = worst(it.Checks)
	}
}

// naEMSPick is the EMS event the verdict names among the bad ones: a full
// volume first (it explains a LUN that went offline after it), then a LUN
// state change, then the rest in the step's order. off is an active
// LUN-offline event when there is one beside it.
func naEMSPick(d *Diagnosis) (ev *DiagItem, ec *Check, off *DiagItem) {
	rank := map[string]int{"space": 0, "lun": 1}
	best := 99
	for i := range d.Hops {
		if d.Hops[i].Key != "na-events" {
			continue
		}
		for j := range d.Hops[i].Items {
			it := &d.Hops[i].Items[j]
			c := findCheck(it, "Event")
			if c == nil || c.State != "bad" {
				continue
			}
			cat := strings.TrimPrefix(it.Link, "#ems-")
			if cat == "lun" && strings.Contains(strings.ToLower(it.Name), "offline") && strings.Contains(c.Note, "still active") && off == nil {
				off = it
			}
			r, ok := rank[cat]
			if !ok {
				r = 2
			}
			if r < best {
				best, ev, ec = r, it, c
			}
		}
	}
	return
}

// naEMSVerdict names the cause an EMS event gives: for a full volume the
// volume, whether ONTAP took the LUN offline, and the fix in order (space,
// LUN online, rescan from vCenter); the dead paths the hosts logged are
// the effect. first, firstC: the bad event find returned (the fallback).
func naEMSVerdict(d *Diagnosis, it *DiagItem, c *Check, first *DiagItem, firstC *Check, set setFn) {
	ev, ec, off := naEMSPick(d)
	if ev == nil {
		ev, ec = first, firstC
	}
	cat := strings.TrimPrefix(ev.Link, "#ems-")
	t := emsVerdictText[cat]
	obj := strings.SplitN(ev.Sub, ", ", 2)[0]
	title := fmt.Sprintf("ONTAP logged %s on %s", ev.Name, obj)
	detail := fmt.Sprintf("%s The LUN answers in %s%s; the event was %s.", t.detail, msText(c.Now), againstNorm(c.Normal), ec.Note)
	next := t.next
	cl, svm, vol := naItemLoc(it)
	if vol == "" {
		_, vol, _ = strings.Cut(obj, ":")
	}
	paths := naDeadPathsText(d)
	lunPath := fmt.Sprintf("/vol/%s/%s", vol, it.Name)
	rescan := "Then rescan storage on every host of the datastore from the vSphere Client (host > Configure > Storage Adapters > Rescan Storage) or PowerCLI (Get-VMHost | Get-VMHostStorage -RescanAllHba -RescanVmfs), so the device and its paths come back."
	switch {
	case cat == "space" && vol != "":
		title = fmt.Sprintf("NetApp volume %s is full: writes to LUN %s fail", vol, it.Name)
		gone := "A thin LUN in a full volume cannot take new writes, so ONTAP holds or fails them until space is freed."
		if off != nil {
			title = fmt.Sprintf("NetApp volume %s is full, so ONTAP took LUN %s offline", vol, it.Name)
			gone = fmt.Sprintf("A thin LUN in a full volume cannot take new writes, so ONTAP took LUN %s offline to protect it (%s, %s): the hosts lost the device and its VMs froze.", it.Name, off.Name, noteOf(off))
		}
		detail = fmt.Sprintf("ONTAP logged %s on volume %s (%s, cluster %s), %s. %s The free space vSphere shows is inside the datastore (VMFS); what ran out is the NetApp volume under the LUN. The LUN answers in %s%s.",
			ev.Name, vol, orStr(svm, "its SVM"), orStr(cl, "its cluster"), ec.Note, gone, msText(c.Now), againstNorm(c.Normal))
		if paths != "" {
			detail += " " + paths + " the effect: the LUN went away on every path at once, not a fabric fault."
		}
		next = []string{
			fmt.Sprintf("Free space in volume %s: grow it (volume modify -vserver %s -volume %s -size +<N>g) or delete old snapshots (volume snapshot show -volume %s; volume snapshot delete -vserver %s -volume %s -snapshot <name>).", vol, orStr(svm, "<svm>"), vol, vol, orStr(svm, "<svm>"), vol),
		}
		if off != nil {
			next = append(next, fmt.Sprintf("Bring the LUN back: lun online -vserver %s -path %s. %s", orStr(svm, "<svm>"), lunPath, rescan))
		}
		next = append(next, fmt.Sprintf("So it cannot fill again: turn on autogrow (volume autosize -vserver %s -volume %s -mode grow -maximum-size <N>g) and snapshot autodelete (volume snapshot autodelete modify -vserver %s -volume %s -enabled true).", orStr(svm, "<svm>"), vol, orStr(svm, "<svm>"), vol))
	case cat == "lun" && off != nil:
		title = fmt.Sprintf("ONTAP took LUN %s offline (%s on %s)", it.Name, ev.Name, obj)
		detail = fmt.Sprintf("LUN %s in volume %s is offline since %s: the hosts lost the device. The LUN answers in %s%s.", it.Name, orStr(vol, "its volume"), strings.TrimPrefix(ec.Note, "raised "), msText(c.Now), againstNorm(c.Normal))
		if paths != "" {
			detail += " " + paths + " the effect: the LUN went away on every path at once, not a fabric fault."
		}
		next = []string{
			fmt.Sprintf("Find what took it offline (event log show -message-name LUN.*; a full volume, an admin, a volume move) and fix that first: volume show -vserver %s -volume %s -fields percent-used,autosize-mode.", orStr(svm, "<svm>"), orStr(vol, "<volume>")),
			fmt.Sprintf("Bring it back: lun online -vserver %s -path %s. %s", orStr(svm, "<svm>"), lunPath, rescan),
		}
	}
	set("na-events", "na-ems-"+cat, title, detail, next...)
}

// noteOf is the first check's note of it.
func noteOf(it *DiagItem) string {
	if it == nil || len(it.Checks) == 0 {
		return ""
	}
	return it.Checks[0].Note
}

// naDeadPathsText counts the paths the ESXi log saw die and the devices it
// saw lost, with its verb ("The 2 dead paths in the ESXi log are"), "" when none.
func naDeadPathsText(d *Diagnosis) string {
	paths, devs := 0, 0
	for _, h := range d.Hops {
		if h.Key != "log" {
			continue
		}
		for _, it := range h.Items {
			for _, ck := range it.Checks {
				if ck.State != "bad" || ck.Now == nil || *ck.Now <= 0 {
					continue
				}
				switch {
				case strings.HasPrefix(ck.Label, "Paths dead"):
					paths++
				case strings.HasPrefix(ck.Label, "All paths down"):
					devs++
				}
			}
		}
	}
	var parts []string
	switch {
	case paths == 1:
		parts = append(parts, "the dead path")
	case paths > 1:
		parts = append(parts, fmt.Sprintf("the %d dead paths", paths))
	}
	switch {
	case devs == 1:
		parts = append(parts, "the lost device")
	case devs > 1:
		parts = append(parts, fmt.Sprintf("the %d lost devices", devs))
	}
	if len(parts) == 0 {
		return ""
	}
	verb := " is"
	if paths+devs > 1 {
		verb = " are"
	}
	return upperFirst(strings.Join(parts, " and ")) + " in the ESXi log" + verb
}

// naAfterExplain marks, on a NetApp verdict, what is not the cause: the
// dead paths in the ESXi log when the array took the LUN or its node away
// (their effect), and findings under their limit (a warning only) beside a
// cause that has its own over-limit numbers: they leave Evidence and are
// tagged in Also, so a reader does not take them for a second fault.
func naAfterExplain(d *Diagnosis, v *Verdict) {
	if v.State != "cause" || !strings.HasPrefix(v.Case, "na-") {
		return
	}
	effect := map[string]string{
		"na-ems-space": "the LUN went away on every path when ONTAP took it offline: the effect of the full volume, not the cause",
		"na-ems-lun":   "the LUN went away on every path when ONTAP took it offline: the effect, not the cause",
		"na-takeover":  "the taken-over node's LIFs went down with it: the effect of the takeover, not the cause",
	}[v.Case]
	tags := map[string]string{}
	for _, h := range d.Hops {
		if h.Key == v.Layer || h.Key == "vm" {
			continue
		}
		line := h.Layer + ": " + h.Why
		if h.Key == "log" && effect != "" {
			tags[line] = line + " (" + effect + ")"
			continue
		}
		worst := ""
		for _, it := range h.Items {
			for _, c := range it.Checks {
				switch {
				case c.State == "bad", c.State == "warn" && (c.Bad <= 0 || c.Unit == "text"):
					worst = "bad" // over its limit, or a state with no limit: not for this tag
				case c.State == "warn" && (c.Now == nil || *c.Now >= c.Bad):
					worst = "bad" // a warning past its own limit (a spike rule): not under it
				case c.State == "warn" && worst == "":
					worst = "warn"
				}
			}
		}
		if worst == "warn" {
			tags[line] = line + " (under its limit: not the cause)"
		}
	}
	for i, a := range v.Also {
		if t, ok := tags[a]; ok {
			v.Also[i] = t
		}
	}
	// Evidence: the cause step's warning-only lines go when it has over-limit ones.
	var warn []string
	hasBad := false
	for _, h := range d.Hops {
		if h.Key != v.Layer {
			continue
		}
		for _, it := range h.Items {
			for _, c := range it.Checks {
				switch c.State {
				case "bad":
					hasBad = true
				case "warn":
					if c.Bad > 0 && c.Unit != "text" && c.Now != nil && *c.Now < c.Bad {
						warn = append(warn, evidenceLine(it, c))
					}
				}
			}
		}
	}
	if !hasBad || len(warn) == 0 {
		return
	}
	out := v.Evidence[:0:0]
	for _, e := range v.Evidence {
		if slices.Contains(warn, e) {
			v.Also = append(v.Also, e+" (under its limit: not the cause)")
			continue
		}
		out = append(out, e)
	}
	v.Evidence = out
}
