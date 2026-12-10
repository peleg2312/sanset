package sim

import (
	"fmt"
	"sort"
)

// Inside the ONTAP node (internal/api/diagnose_ontap_deep.go): the series
// Harvest's default RestPerf/ZapiPerf templates export for it, normal on
// every node and aggregate, and one fault mode per cause, planted on
// ntap-01's first node (ntap-01-01) and its aggregate aggr1_01, where
// vol_san_0000 and its ESXi LUNs sit. Names (docs/vendor/harvest.md, "Inside
// the node"): SystemNode node_cpu_busy, node_cpu_domain_busy{metric};
// WAFL wafl_cp_count{metric}, wafl_total_cp_util, wafl_cp_phase_times{metric};
// Disk (Aggregator, Max plugins) aggr_disk_busy, aggr_disk_max_busy;
// FcpPort fcp_invalid_crc, fcp_link_failure, ...; Volume volume_total_ops;
// SnapMirror snapmirror_labels{relationship_status}. The names are the same
// in every Harvest release from 22.02 to today's main (read in each
// template), so -harvest-version changes none of them. KeyPerf's
// SystemNode has node_avg_processor_busy only: both CPU names are served.
const (
	FaultONTAPDeepFcpErrors  = "ontap-deep-fcp-link-errors"     // CRC and link failures on ntap-01-01's port 0e
	FaultONTAPDeepSlowDisk   = "ontap-deep-slow-disk"           // aggr1_01's busiest disk at 95%, the others ~25%
	FaultONTAPDeepSnapMirror = "ontap-deep-snapmirror-transfer" // a transfer from vol_san_0000 runs; aggr1_01 disks at 60%
	FaultONTAPDeepNeighbour  = "ontap-deep-neighbour"           // another volume on aggr1_01 at 6x its IOPS
	FaultONTAPDeepB2B        = "ontap-deep-back-to-back-cp"     // ntap-01-01 in back-to-back CPs
	FaultONTAPDeepKahuna     = "ontap-deep-cpu-kahuna"          // kahuna at 90%
	FaultONTAPDeepWAFL       = "ontap-deep-cpu-wafl"            // CPU 97%, wafl_exempt +250
	FaultONTAPDeepProtocol   = "ontap-deep-cpu-protocol"        // CPU 97%, nwk_exempt +150
	FaultONTAPDeepRAID       = "ontap-deep-cpu-raid"            // CPU 97%, raid +120
	FaultONTAPDeepDisksBusy  = "ontap-deep-disks-busy"          // every disk of aggr1_01 at ~85%
	FaultONTAPCPNVLogFull    = "ontap-cp-nvlog-full"            // ntap-01-01: NVLog-full CPs at 5x their rate, in CPs 85% of the time
	FaultONTAPCPDeferredB2B  = "ontap-cp-deferred-b2b"          // ntap-01-01: deferred back-to-back CPs ~30% of CPs
	FaultONTAPCPTime         = "ontap-cp-time"                  // ntap-01-01 in a CP 95% of the time
)

var ontapDeepFaults = []string{FaultONTAPDeepFcpErrors, FaultONTAPDeepSlowDisk, FaultONTAPDeepSnapMirror, FaultONTAPDeepNeighbour,
	FaultONTAPDeepB2B, FaultONTAPDeepKahuna, FaultONTAPDeepWAFL, FaultONTAPDeepProtocol, FaultONTAPDeepRAID, FaultONTAPDeepDisksBusy,
	FaultONTAPCPNVLogFull, FaultONTAPCPDeferredB2B, FaultONTAPCPTime}

func init() { FaultModes = append(FaultModes, ontapDeepFaults...) }

// ontapDeepPerf writes the inside-the-node series of cluster idx.
func (e *Estate) ontapDeepPerf(idx int, vols []SimVol, now int64, line func(string, map[string]string, float64)) {
	if len(vols) == 0 {
		return
	}
	t := now / 300
	cl := vols[0].Cluster
	on := func(f string) bool { return idx == 0 && e.Fault(f) }
	hotNode, hotAggr := cl+"-01", "aggr1_01"
	nodes, aggrs := map[string]bool{}, map[string]string{}
	for _, v := range vols {
		nodes[v.Node] = true
		aggrs[v.Aggr] = v.Node
	}
	ns := make([]string, 0, len(nodes))
	for n := range nodes {
		ns = append(ns, n)
	}
	sort.Strings(ns)
	for _, n := range ns {
		nl := func(kv ...string) map[string]string {
			l := map[string]string{"datacenter": "sim", "cluster": cl, "node": n}
			for i := 0; i+1 < len(kv); i += 2 {
				l[kv[i]] = kv[i+1]
			}
			return l
		}
		hot := n == hotNode
		cpu := 30 + 20*noise(cl+n+"cpu", t)
		if hot && (on(FaultONTAPDeepWAFL) || on(FaultONTAPDeepProtocol) || on(FaultONTAPDeepRAID)) {
			cpu = 95 + 3*noise(cl+n+"cpu", t)
		}
		line("node_cpu_busy", nl(), cpu)
		line("node_avg_processor_busy", nl(), cpu*0.9)
		for d, base := range map[string]float64{"idle": 220, "kahuna": 15, "wafl_exempt": 60, "wafl_xcleaner": 6, "nwk_exempt": 20,
			"protocol": 5, "target": 8, "raid": 6, "storage": 4, "cluster": 3, "exempt": 10} {
			v := base * (0.8 + 0.4*noise(cl+n+d, t))
			switch {
			case hot && d == "kahuna" && on(FaultONTAPDeepKahuna):
				v += 75
			case hot && d == "wafl_exempt" && on(FaultONTAPDeepWAFL):
				v += 250
			case hot && d == "nwk_exempt" && on(FaultONTAPDeepProtocol):
				v += 150
			case hot && d == "raid" && on(FaultONTAPDeepRAID):
				v += 120
			}
			line("node_cpu_domain_busy", nl("metric", d), v)
		}
		b2b := hot && on(FaultONTAPDeepB2B)
		nvf, dfr, cpt := hot && on(FaultONTAPCPNVLogFull), hot && on(FaultONTAPCPDeferredB2B), hot && on(FaultONTAPCPTime)
		// CPs per minute by type, RestPerf's cp_count labels.
		for typ, base := range map[string]float64{"wafl_timer_generated_CP": 4, "full_NV_log_generated_CP": 2, "dirty_blk_cnt_generated_CP": 1,
			"back_to_back_CP": 0, "deferred_back_to_back_CP": 0} {
			v := base * (0.8 + 0.4*noise(cl+n+typ, t))
			switch {
			case b2b && typ == "back_to_back_CP":
				v += 5
			case b2b && typ == "deferred_back_to_back_CP":
				v++
			case dfr && typ == "deferred_back_to_back_CP":
				v += 3
			case nvf && typ == "full_NV_log_generated_CP":
				v += 8
			}
			line("wafl_cp_count", nl("metric", typ), v)
		}
		util, flush := 20+20*noise(cl+n+"cp", t), 55+10*noise(cl+n+"p2", t)
		switch {
		case b2b:
			util, flush = 98, 82
		case cpt:
			util = 95
		case nvf:
			util = 85
		case dfr:
			util = 80
		}
		line("wafl_total_cp_util", nl(), util)
		line("wafl_cp_phase_times", nl("metric", "P2_FLUSH"), flush)
		for _, pt := range []string{"0c", "0d", "0e", "0f"} {
			pl := nl("port", pt)
			crc, lf := 0.0, 0.0
			if hot && pt == "0e" && on(FaultONTAPDeepFcpErrors) {
				crc, lf = 20+10*noise(cl+n+pt, t), 1
			}
			line("fcp_invalid_crc", pl, crc)
			line("fcp_invalid_transmission_word", pl, crc*2)
			line("fcp_link_failure", pl, lf)
			line("fcp_loss_of_sync", pl, lf)
			line("fcp_loss_of_signal", pl, 0)
		}
	}
	for a, n := range aggrs {
		al := map[string]string{"datacenter": "sim", "cluster": cl, "node": n, "aggr": a}
		avg := 15 + 20*noise(cl+a+"disk", t)
		mx := avg * (1.2 + 0.2*noise(cl+a+"dmax", t))
		if a == hotAggr {
			switch {
			case on(FaultONTAPDeepDisksBusy):
				avg, mx = 82+6*noise(cl+a+"disk", t), 92
			case on(FaultONTAPDeepSnapMirror):
				avg, mx = 60, 72
			case on(FaultONTAPDeepSlowDisk):
				avg, mx = 25, 95
			}
		}
		line("aggr_disk_busy", al, avg)
		line("aggr_disk_max_busy", al, mx)
	}
	// Volume IOPS (Harvest's Volume perf object) and the noisy neighbour.
	noisy := ""
	for _, v := range vols {
		if v.Aggr == hotAggr && v.Name != "vol_san_0000" && (noisy == "" || v.Name < noisy) {
			noisy = v.Name
		}
	}
	for _, v := range vols {
		ops := 200 + 1800*noise(cl+v.SVM+v.Name+"vops", t)
		if v.Name == noisy && on(FaultONTAPDeepNeighbour) {
			ops = 6 * 2000
		}
		line("volume_total_ops", map[string]string{"datacenter": "sim", "cluster": cl, "svm": v.SVM, "volume": v.Name, "aggr": v.Aggr, "node": v.Node, "style": "flexvol"}, ops)
	}
	e.ontapHeadroomPerf(idx, vols, now, line) // faults_ontap_headroom.go
	if on(FaultONTAPDeepSnapMirror) {
		line("snapmirror_labels", map[string]string{"datacenter": "sim", "cluster": cl, "relationship_id": fmt.Sprintf("%08x-deep", fnvIdx(cl, 1<<30)),
			"source_cluster": cl, "source_vserver": "svm_san1", "source_volume": "vol_san_0000", "destination_vserver": "svm_dr",
			"destination_volume": "vol_san_0000_dst", "schedule": "hourly", "policy_type": "async_mirror", "relationship_status": "transferring",
			"healthy": "true", "unhealthy_reason": ""}, 1)
	}
}
