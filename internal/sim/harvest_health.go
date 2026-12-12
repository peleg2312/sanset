package sim

import (
	"fmt"
	"sort"
	"strings"
)

// NetApp components and volume space as Harvest exports them (internal/api/
// netapp_box.go, netapp_volfill.go, netapp_ha.go; docs/netapp-health.md):
// node_labels with ha_partner, model and serial (Rest Node template),
// disk_labels per disk (Rest Disk template: no state, no aggregate, as stock
// Harvest), volume_size_used and volume_size_total. Every cluster, normal
// values. Fault mode netapp-health plants on ntap-01: a broken disk on -01,
// no spare on -02, aggr1_01 rebuilding (a site template's raid_status), the
// -03/-04 pair too busy to carry a takeover (faults_ontap_headroom.go), and
// an overcommitted aggregate aggr9_01 with three LUN volumes that fill.
const FaultNetAppHealth = "netapp-health"

func init() { FaultModes = append(FaultModes, FaultNetAppHealth) }

// naHealthFillVols are the netapp-health fault's LUN volumes on aggr9_01.
func naHealthFillVols(cl string) []SimVol {
	mk := func(name string, size int64, max int64, mode string, luns ...int64) SimVol {
		v := SimVol{Cluster: cl, SVM: "svm_san1", Name: name, Node: cl + "-01", Aggr: "aggr9_01", Type: "rw", AutosizeMode: mode, Size: size, Max: max}
		for i, s := range luns {
			v.LUNs = append(v.LUNs, SimLUN{Name: fmt.Sprintf("%s_l%d", name, i), Serial: fmt.Sprintf("80Kfil%02d%04d", i, fnvIdx(name, 9999)), Size: s, Used: s * 8 / 10})
		}
		return v
	}
	return []SimVol{
		mk("vol_fill_sql", 1100*sGiB, 0, "off", 450*sGiB, 450*sGiB),
		mk("vol_fill_gold", 2400*sGiB, 4*sTiB, "grow", 2048*sGiB),
		mk("vol_fill_redo", 620*sGiB, 0, "off", 256*sGiB, 256*sGiB),
	}
}

// naHealthUsed: volume_size_used of a volume (share of its size).
func naHealthUsed(v SimVol, fault bool) float64 {
	if fault {
		switch v.Name {
		case "vol_fill_sql":
			return 0.93
		case "vol_fill_gold":
			return 0.88
		case "vol_fill_redo":
			return 0.72
		}
	}
	return 0.45 + 0.25*float64(fnvIdx(v.Cluster+v.Name+"used", 100))/100
}

// ontapHealthLines writes the series above for cluster idx.
func (e *Estate) ontapHealthLines(idx int, vols []SimVol, line func(string, map[string]string, float64)) {
	if len(vols) == 0 {
		return
	}
	cl := vols[0].Cluster
	fault := idx == 0 && e.Fault(FaultNetAppHealth)
	all := vols
	if fault {
		fill := naHealthFillVols(cl)
		all = append(append([]SimVol{}, vols...), fill...)
		var sub int64
		for _, v := range fill {
			sub += v.Size
		}
		al := map[string]string{"datacenter": "sim", "cluster": cl, "node": cl + "-01", "aggr": "aggr9_01"}
		total := sub * 3 / 4 // given out 133% of its size
		line("aggr_space_total", al, float64(total))
		line("aggr_space_used", al, float64(total*86/100))
		line("aggr_labels", al, 1)
		for _, v := range fill {
			vl := map[string]string{"datacenter": "sim", "cluster": cl, "svm": v.SVM, "volume": v.Name, "aggr": v.Aggr, "node": v.Node, "style": "flexvol"}
			line("volume_size", vl, float64(v.Size))
			line("volume_autosize_maximum_size", vl, float64(v.Max))
			ll := map[string]string{"type": v.Type, "autosize_mode": v.AutosizeMode}
			for k, x := range vl {
				ll[k] = x
			}
			line("volume_labels", ll, 1)
			for _, l := range v.LUNs {
				lb := map[string]string{"datacenter": "sim", "cluster": cl, "svm": v.SVM, "volume": v.Name, "lun": l.Name, "node": v.Node, "qtree": ""}
				line("lun_size", lb, float64(l.Size))
				line("lun_size_used", lb, float64(l.Used))
				lb["serial_hex"] = fmt.Sprintf("%x", l.Serial)
				lb["state"] = "online"
				line("lun_labels", lb, 1)
			}
		}
	}
	for _, v := range all {
		vl := map[string]string{"datacenter": "sim", "cluster": cl, "svm": v.SVM, "volume": v.Name, "aggr": v.Aggr, "node": v.Node, "style": "flexvol"}
		data := float64(v.Size) * (1 - v.ReservePct/100)
		line("volume_size_total", vl, data)
		line("volume_size_used", vl, data*naHealthUsed(v, fault))
	}
	nodes := map[string]bool{}
	for _, v := range all {
		nodes[v.Node] = true
	}
	ns := simNodes(cl, nodes)
	for _, n := range ns {
		nl := map[string]string{"datacenter": "sim", "cluster": cl, "node": n, "ha_partner": simPartner(cl, n), "model": "AFF-A800",
			"serial": fmt.Sprintf("9619%08d", fnvIdx(cl+n, 99999999)), "healthy": "true", "state": "up", "version": "NetApp Release 9.14.1: sim"}
		line("node_labels", nl, 1)
		spares, broken := 2, 0
		if fault && n == cl+"-01" {
			spares, broken = 1, 1
		}
		if fault && n == cl+"-02" {
			spares = 0
		}
		disk := func(i int, ct, state string) {
			l := map[string]string{"datacenter": "sim", "cluster": cl, "node": n, "owner_node": n, "disk": fmt.Sprintf("%d.%d.%d", 1+fnvIdx(n, 4), i/24, i%24),
				"container_type": ct, "type": "SSD", "shelf": fmt.Sprint(i / 24), "shelf_bay": fmt.Sprint(i % 24), "model": "X4011WNMD3T84NTF", "failed": fmt.Sprint(ct == "broken")}
			if fault { // ntap-01 under the fault: a site template with state and aggregate (as the direct ONTAP reader writes)
				l["state"] = state
				if ct == "aggregate" {
					l["aggr"] = "aggr1_" + strings.TrimPrefix(n, cl+"-")
				}
			}
			line("disk_labels", l, 1)
		}
		i := 0
		for ; i < 22; i++ {
			st := "present"
			if fault && n == cl+"-01" && i == 3 {
				st = "reconstructing"
			}
			disk(i, "aggregate", st)
		}
		for k := 0; k < spares; k, i = k+1, i+1 {
			disk(i, "spare", "spare")
		}
		for k := 0; k < broken; k, i = k+1, i+1 {
			disk(i, "broken", "broken")
		}
	}
}

// simPartner: ntap-01-01 <-> ntap-01-02, -03 <-> -04.
func simPartner(cl, n string) string {
	var k int
	fmt.Sscanf(strings.TrimPrefix(n, cl+"-"), "%d", &k)
	if k == 0 {
		return ""
	}
	return fmt.Sprintf("%s-%02d", cl, k+1-2*((k+1)%2))
}

// simNodes: the nodes and their HA partners, sorted.
func simNodes(cl string, nodes map[string]bool) []string {
	set := map[string]bool{}
	for n := range nodes {
		set[n] = true
		if p := simPartner(cl, n); p != "" {
			set[p] = true
		}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
