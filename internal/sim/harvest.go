package sim

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// SimVol is one ONTAP volume a fake Harvest exporter reports.
type SimVol struct {
	Cluster, SVM, Name, Aggr, Node string
	Type, AutosizeMode             string
	Size, SnapUsed, Overwrite, Max int64
	ReservePct                     float64
	LUNs                           []SimLUN
	NS                             []SimNS // NVMe namespaces (nvme.go)
}

// SimLUN is one ONTAP LUN: its name, 12-character serial and sizes.
type SimLUN struct {
	Name, Serial string
	Size, Used   int64
}

// ONTAPName is the name of the i-th ONTAP cluster.
func ONTAPName(i int) string { return fmt.Sprintf("ntap-%02d", i+1) }

const (
	sGiB = int64(1) << 30
	sTiB = int64(1) << 40
)

// ONTAPVolumes lays out the volumes of ONTAP cluster idx: LUN volumes with
// 1 to 6 LUNs (most sized right, about one in eight too big, one in twelve
// too small, one in twenty a thick LUN with fractional reserve), a few NAS
// volumes without LUNs and SnapMirror destinations. The LUNs ESXi sees
// (NetAppLUNs) go to their cluster round robin.
//
// Names repeat across clusters, as they do at the site: every cluster has
// svm_san1..3 with vol_san_0000... and lun_0000_0..., nodes' aggregates are
// aggr1_01..04 everywhere. vol_san_0000 (svm_san1, with ESXi LUNs) is always
// on node 01, so on a bad day it sits on the hot aggregate of the hot
// clusters and on a healthy one elsewhere: the same svm/volume/lun names,
// different numbers.
func (e *Estate) ONTAPVolumes(idx int) []SimVol {
	s := e.Scale
	if s.ONTAPClusters == 0 {
		return nil
	}
	cl := ONTAPName(idx)
	esx := []string{}
	for i, sn := range e.NetAppLUNs {
		if i%s.ONTAPClusters == idx {
			esx = append(esx, sn)
		}
	}
	want := s.ONTAPLUNs / s.ONTAPClusters
	var vols []SimVol
	n := 0
	for v := 0; n < want; v++ {
		key := fmt.Sprintf("%s/%d", cl, v)
		node := fmt.Sprintf("%s-%02d", cl, 1+fnvIdx(key, 4))
		if v == 0 {
			node = cl + "-01" // the clash pair: see above
		}
		if len(esx) > 0 && v > 0 { // LUNs ESXi sees sit on the HA pair whose LIFs the hosts are zoned to (LIFsPerFabric)
			node = fmt.Sprintf("%s-%02d", cl, 1+fnvIdx(key, 2))
		}
		vol := SimVol{Cluster: cl, SVM: fmt.Sprintf("svm_san%d", 1+v%3), Name: fmt.Sprintf("vol_san_%04d", v), Node: node,
			Aggr: "aggr1_" + strings.TrimPrefix(node, cl+"-"), Type: "rw", AutosizeMode: "off"}
		var total int64
		for l := 0; l < 1+fnvIdx(key+"n", 6) && n < want; l++ {
			sn := fmt.Sprintf("80Kv%02d%06d", idx, n)
			if len(esx) > 0 { // the LUNs ESXi sees come first
				sn, esx = esx[0], esx[1:]
			}
			size := int64(100*(1+fnvIdx(key+fmt.Sprint(l), 20))) * sGiB
			vol.LUNs = append(vol.LUNs, SimLUN{Name: fmt.Sprintf("lun_%04d_%d", v, l), Serial: sn, Size: size, Used: size * int64(30+fnvIdx(sn, 60)) / 100})
			total += size
			n++
		}
		snap := total * int64(fnvIdx(key+"s", 6)) / 100
		over := 112 + fnvIdx(key+"o", 6) // % of the LUNs
		switch {
		case v%8 == 3: // too big
			over = 140 + fnvIdx(key+"b", 120)
		case v%12 == 5: // snapshots spill
			snap, over = total*int64(15+fnvIdx(key+"x", 10))/100, 105
		case v%20 == 9: // thick, fractional reserve 100%
			vol.Overwrite = total
			over = 205 + fnvIdx(key+"t", 3)
		case v%25 == 11: // autosize on, a little tight
			vol.AutosizeMode, vol.Max, over = "grow", total*2, 104
		case v%10 == 7: // snapshot reserve 20%, sized for it
			vol.ReservePct, over = 20, 140+fnvIdx(key+"r", 5)
		}
		vol.Size = (total*int64(over)/100 + sGiB - 1) / sGiB * sGiB
		vol.SnapUsed = snap
		vols = append(vols, vol)
	}
	if ns := e.namespacesOf(idx); len(ns) > 0 {
		vols = append(vols, SimVol{Cluster: cl, SVM: "svm_san1", Name: "vol_nvme_00", Node: cl + "-01", Aggr: "aggr1_01", Type: "rw", AutosizeMode: "off", Size: 8 * sTiB, NS: ns})
	}
	for v := 0; v < 6; v++ { // NAS volumes and mirrors: no right-sizing
		node := fmt.Sprintf("%s-%02d", cl, 1+v%4)
		vol := SimVol{Cluster: cl, SVM: "svm_nas", Name: fmt.Sprintf("vol_nas_%02d", v), Node: node, Aggr: "aggr1_" + strings.TrimPrefix(node, cl+"-"),
			Type: "rw", AutosizeMode: "grow_shrink", Size: 10 * sTiB, SnapUsed: sTiB / 2, Max: 20 * sTiB}
		if v >= 4 {
			vol.SVM, vol.Name, vol.Type = "svm_dr", fmt.Sprintf("vol_dst_%02d", v), "dp"
			vol.LUNs = []SimLUN{{Name: "lun_dst", Serial: fmt.Sprintf("80Kw%02d%06d", idx, v), Size: sTiB, Used: sTiB / 3}}
		}
		vols = append(vols, vol)
	}
	return vols
}

// Harvest serves what a Harvest poller's Prometheus exporter serves for one
// ONTAP cluster: the Volume and Lun objects of the Rest collector, with
// Harvest's metric and label names.
func (e *Estate) harvestBase(idx int) http.Handler {
	vols := e.ONTAPVolumes(idx)
	var b bytes.Buffer
	esc := func(s string) string { return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) }
	line := func(name string, l map[string]string, v float64) {
		keys := make([]string, 0, len(l))
		for k := range l {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString(name)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `%s="%s"`, k, esc(l[k]))
		}
		fmt.Fprintf(&b, "} %g\n", v)
	}
	for _, v := range vols {
		vl := map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "volume": v.Name, "aggr": v.Aggr, "node": v.Node, "style": "flexvol"}
		line("volume_size", vl, float64(v.Size))
		line("volume_snapshot_reserve_percent", vl, v.ReservePct)
		line("volume_snapshots_size_used", vl, float64(v.SnapUsed))
		line("volume_overwrite_reserve_total", vl, float64(v.Overwrite))
		line("volume_autosize_maximum_size", vl, float64(v.Max))
		snaps := 5 + fnvIdx(v.Cluster+v.Name+"snaps", 40)
		if idx == 0 && v.Name == "vol_nas_00" {
			snaps = 320 // snapshot sprawl
		}
		line("volume_snapshot_count", vl, float64(snaps))
		// ARP state as the Rest volume template's anti_ransomware.state label
		// (name assumed, docs/ransomware.md): most SAN volumes on, some learning, mirrors off.
		arp := []string{"enabled", "enabled", "enabled", "dry_run", "disabled"}[fnvIdx(v.Cluster+v.Name+"arp", 5)]
		if v.Type == "dp" {
			arp = "disabled"
		}
		ll := map[string]string{"type": v.Type, "autosize_mode": v.AutosizeMode, "snapshot_policy": "default", "snapshot_autodelete": "false", "antiRansomwareState": arp}
		for k, x := range vl {
			ll[k] = x
		}
		line("volume_labels", ll, 1)
		if v.Type == "dp" { // SnapMirror destination: Harvest's SnapMirror object
			src := strings.Replace(v.Name, "vol_dst_", "vol_san_00", 1)
			lag, healthy := 1800+float64(fnvIdx(v.Cluster+v.Name, 1800)), "true"
			if idx == 0 && strings.HasSuffix(v.Name, "05") {
				lag = 3.2 * 3600 // hourly schedule, over twice behind
			}
			sl := map[string]string{"datacenter": "sim", "cluster": v.Cluster, "relationship_id": fmt.Sprintf("%08x-%s", fnvIdx(v.Cluster, 1<<30), v.Name),
				"source_cluster": v.Cluster, "source_vserver": "svm_san1", "source_volume": src, "destination_vserver": v.SVM, "destination_volume": v.Name,
				"schedule": "hourly", "policy_type": "async_mirror", "relationship_status": "idle", "healthy": healthy, "unhealthy_reason": ""}
			line("snapmirror_labels", sl, 1)
			ml := map[string]string{"datacenter": "sim", "cluster": v.Cluster, "relationship_id": sl["relationship_id"],
				"destination_vserver": v.SVM, "destination_volume": v.Name}
			line("snapmirror_lag_time", ml, lag)
			line("snapmirror_last_transfer_size", ml, float64(fnvIdx(v.Name, 50)+1)*float64(sGiB))
			line("snapmirror_last_transfer_end_timestamp", ml, float64(time.Now().Unix())-lag)
		}
		for _, l := range v.LUNs {
			lb := map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "volume": v.Name, "lun": l.Name, "node": v.Node, "qtree": ""}
			line("lun_size", lb, float64(l.Size))
			line("lun_size_used", lb, float64(l.Used))
			lb["serial_hex"] = hex.EncodeToString([]byte(l.Serial))
			lb["state"] = "online"
			line("lun_labels", lb, 1)
			// SANset's lun_map template (api/protocols/san/lun-maps): the LUN as its
			// path, reported by its node and the HA partner (Selective LUN Map default).
			var nn int
			fmt.Sscanf(strings.TrimPrefix(v.Node, v.Cluster+"-"), "%d", &nn)
			partner := fmt.Sprintf("%s-%02d", v.Cluster, nn+1-2*((nn+1)%2))
			line("lun_map_labels", map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "lun": "/vol/" + v.Name + "/" + l.Name,
				"igroup": "ig_sim", "reporting_nodes": v.Node + "," + partner}, 1)
		}
	}
	e.namespaceLines(idx, vols, line)
	// FC LIFs (SANset's fc_lif template over /api/network/fc/interfaces).
	for f := 0; f < 2; f++ {
		for k := 0; k < LIFsPerFabric; k++ {
			name, node, port := NetAppLIFName(idx, f, k)
			curNode := node
			if idx == 0 && f == 1 && k == 0 { // ntap-01's lif_fc_b1 failed over to its HA partner: home and current differ
				curNode = ONTAPName(idx) + "-02"
			}
			line("fc_lif_labels", map[string]string{"datacenter": "sim", "cluster": ONTAPName(idx), "svm": "svm_san1", "lif": name,
				"wwpn": NetAppLIF(idx, f, k), "home_node": node, "home_port": port, "node": curNode, "port": port, "state": "up"}, 1)
		}
	}
	// Initiator groups (Harvest's default Rest Igroup object, igroup_labels):
	// one FC igroup per host zoned to the ONTAP LIFs, with its HBA WWPNs.
	for _, h := range e.Hosts {
		if e.NetAppHosts[h.Name] && e.ipCluster() != "" && h.Cluster == e.ipCluster() { // ip-hosts: iSCSI igroup
			line("igroup_labels", map[string]string{"datacenter": "sim", "cluster": ONTAPName(idx), "svm": "svm_san1",
				"igroup": "ig_" + strings.SplitN(h.Name, ".", 2)[0], "protocol": "iscsi", "os_type": "vmware",
				"initiator": ipHostIQN(h), "connection_state": "ok"}, 1)
		} else if e.NetAppHosts[h.Name] {
			line("igroup_labels", map[string]string{"datacenter": "sim", "cluster": ONTAPName(idx), "svm": "svm_san1",
				"igroup": "ig_" + strings.SplitN(h.Name, ".", 2)[0], "protocol": "fcp", "os_type": "vmware",
				"initiator": h.HBA[0] + "," + h.HBA[1], "connection_state": "ok"}, 1)
		}
	}
	// Aggregates (Harvest's Aggregate object): the volumes on each, plus headroom.
	type ag struct{ node, aggr string }
	aggrUsed := map[ag]int64{}
	for _, v := range vols {
		aggrUsed[ag{v.Node, v.Aggr}] += v.Size
	}
	aggrs := make([]ag, 0, len(aggrUsed))
	for k := range aggrUsed {
		aggrs = append(aggrs, k)
	}
	sort.Slice(aggrs, func(i, j int) bool { return aggrs[i].aggr < aggrs[j].aggr })
	for _, k := range aggrs {
		al := map[string]string{"datacenter": "sim", "cluster": ONTAPName(idx), "node": k.node, "aggr": k.aggr}
		used := aggrUsed[k]
		line("aggr_space_used", al, float64(used))
		line("aggr_space_total", al, float64(used*int64(140+fnvIdx(k.aggr+al["cluster"], 60))/100))
		line("aggr_labels", al, 1)
	}
	e.ontapHealthLines(idx, vols, line)            // nodes with HA partners, disks, volume used (harvest_health.go)
	body := e.ontapFaultBody(idx, vols, b.Bytes()) // ONTAP fault modes (faults_ontap.go)
	body = e.ontapLIFFaultBody(idx, body)          // faults_feports.go
	body = e.ontapPollerFaultBody(idx, body)       // faults_ontap_perf.go
	body = e.harvestReleaseBody(idx, body)         // faults_harvest3.go
	body = e.harvestVserverBody(body)              // faults_harvest.go
	// Array state faults: a full aggregate, HA alerts (faults_arrays.go).
	body = e.harvestArrBody(idx, body)
	victim := ontapDeleteVictim(idx, vols)
	var mu sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		if e.ontapGone(idx, w) { // faults_netapp3.go
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		w.Write(e.ontapServe(victim, body))
		// The perf part (RestPerf), moving every 5 minutes.
		mu.Lock()
		defer mu.Unlock()
		b = bytes.Buffer{}
		var lunLines []promLine // volume perf and QoS fold the LUNs' numbers (harvest_volperf.go)
		e.harvestPerf(vols, time.Now().Unix(), func(n string, l map[string]string, v float64) {
			if strings.HasPrefix(n, "lun_") {
				lunLines = append(lunLines, promLine{name: n, l: l, v: v})
			}
			line(n, l, v)
		})
		harvestVolPerf(vols, lunLines, line)
		e.ontapDeepPerf(idx, vols, time.Now().Unix(), line) // inside the node (faults_ontap_deep.go)
		harvestEMS(idx, time.Now().Unix(), line)
		e.ontapPerfFault(idx, &b) // faults_ontap_perf.go
		e.ontapPerfStopped(idx, &b)
		// ^ ontap-perf-stopped: faults_netapp3.go
		b = *bytes.NewBuffer(e.harvestReleaseBody(idx, b.Bytes()))
		b = *bytes.NewBuffer(e.harvestVserverBody(b.Bytes())) // faults_harvest.go
		w.Write(e.ontapServe(victim, b.Bytes()))
	})
}

// harvestEMS writes the ems_events Harvest's EMS collector exports (1 while
// raised, 0 once its bookend cleared it), with the labels Harvest's default
// ems.yaml gives them. Cluster 1: LUN lun_0003_0 goes offline for the first
// 10 minutes of every hour (LUN.offline / LUN.online), volume vol_san_0005
// is full, an FC port went down and came back, ransomware protection is
// learning, and one non-storage event SANset must drop. Cluster 2: a
// SnapMirror relationship is out of sync.
func harvestEMS(idx int, now int64, line func(string, map[string]string, float64)) {
	cl := ONTAPName(idx)
	ev := func(name, sev string, v float64, kv ...string) {
		l := map[string]string{"datacenter": "sim", "cluster": cl, "message": name, "severity": sev, "node": cl + "-01"}
		for i := 0; i+1 < len(kv); i += 2 {
			l[kv[i]] = kv[i+1]
		}
		line("ems_events", l, v)
	}
	switch idx {
	case 0:
		off := 0.0
		if (now/60)%60 < 10 {
			off = 1
		}
		ev("LUN.offline", "error", off, "svm", "svm_san1", "volume", "vol_san_0003", "lun_path", "/vol/vol_san_0003/lun_0003_0", "object_type", "LUN")
		ev("wafl.vol.full", "alert", 1, "svm", "svm_san3", "volume", "vol_san_0005")
		ev("fcp.link.down", "error", 0, "node", cl+"-02", "port", "0e")
		ev("arw.volume.state", "notice", 1, "svm", "svm_nas", "volume", "vol_nas_01", "op", "learning")
		ev("callhome.battery.low", "alert", 1, "node", cl+"-02")
	case 1:
		ev("sms.status.out.of.sync", "error", 1, "svm", "svm_dr", "volume", "vol_dst_04")
	}
}
