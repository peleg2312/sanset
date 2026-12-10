package sim

import (
	"fmt"
	"strings"
)

// harvestVolPerf adds what Harvest's Volume perf object and QoS templates
// export for the object pages (internal/api/obj_netapp.go): per volume its
// read/write IOPS, bytes and latencies, folded from its LUNs' numbers the
// harvestPerf pass just wrote; and fixed QoS policy groups (qos_policy_fixed
// template: qos_policy_fixed_labels with max_throughput and the numeric
// max/min IOPS and MB/s, plus qos_workload_labels naming each volume's policy).
// One volume in fifteen has a policy; on the first cluster vol_san_0004 sits
// at its max (throttled). lunLines are the lun_* lines of harvestPerf.
func harvestVolPerf(vols []SimVol, lunLines []promLine, line func(string, map[string]string, float64)) {
	type acc struct{ rops, wops, rb, wb, rlat, wlat float64 }
	by := map[string]*acc{}
	for _, p := range lunLines {
		k := p.l["cluster"] + "/" + p.l["svm"] + "/" + p.l["volume"] + "/" + p.l["lun"]
		a := by[k]
		if a == nil {
			a = &acc{}
			by[k] = a
		}
		switch p.name {
		case "lun_read_ops":
			a.rops = p.v
		case "lun_write_ops":
			a.wops = p.v
		case "lun_read_data":
			a.rb = p.v
		case "lun_write_data":
			a.wb = p.v
		case "lun_avg_read_latency":
			a.rlat = p.v
		case "lun_avg_write_latency":
			a.wlat = p.v
		}
	}
	for _, v := range vols {
		if len(v.LUNs) == 0 {
			continue
		}
		var t acc
		var rw, ww float64 // latency weighted by ops
		for _, l := range v.LUNs {
			a := by[v.Cluster+"/"+v.SVM+"/"+v.Name+"/"+l.Name]
			if a == nil {
				continue
			}
			t.rops += a.rops
			t.wops += a.wops
			t.rb += a.rb
			t.wb += a.wb
			rw += a.rlat * a.rops
			ww += a.wlat * a.wops
		}
		vl := map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "volume": v.Name, "aggr": v.Aggr, "node": v.Node, "style": "flexvol"}
		rl, wl := 0.0, 0.0
		if t.rops > 0 {
			rl = rw / t.rops
		}
		if t.wops > 0 {
			wl = ww / t.wops
		}
		avg := 0.0
		if t.rops+t.wops > 0 {
			avg = (rw + ww) / (t.rops + t.wops)
		}
		line("volume_read_ops", vl, t.rops)
		line("volume_write_ops", vl, t.wops)
		line("volume_read_data", vl, t.rb)
		line("volume_write_data", vl, t.wb)
		line("volume_read_latency", vl, rl)
		line("volume_write_latency", vl, wl)
		line("volume_avg_latency", vl, avg)
		// QoS: one volume in fifteen in a fixed policy with room, vol_san_0004 of
		// the first cluster at its max.
		n := 0
		fmt.Sscanf(strings.TrimPrefix(v.Name, "vol_san_"), "%d", &n)
		if !strings.HasPrefix(v.Name, "vol_san_") || n%15 != 4 {
			continue
		}
		ops := t.rops + t.wops
		max := float64(int((ops*2.5)/100+1) * 100)
		if v.Cluster == ONTAPName(0) && v.Name == "vol_san_0004" {
			max = float64(int(ops/100+1) * 100)
		}
		pg := "pg_" + strings.TrimPrefix(v.Name, "vol_")
		line("qos_policy_fixed_labels", map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "policy_group": pg,
			"max_throughput": fmt.Sprintf("%.0fIOPS", max), "min_throughput": "0IOPS", "is_shared": "true", "object_count": "1"}, 1)
		pl := map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "policy_group": pg}
		line("qos_policy_fixed_max_throughput_iops", pl, max)
		line("qos_policy_fixed_min_throughput_iops", pl, 0)
		line("qos_workload_labels", map[string]string{"datacenter": "sim", "cluster": v.Cluster, "svm": v.SVM, "volume": v.Name,
			"policy_group": pg, "workload": v.Name + "-wid" + fmt.Sprint(n), "workload_class": "user_defined"}, 1)
	}
}
