package demo

import (
	"fmt"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// NAVol is one ONTAP volume as Harvest's Rest Volume and Lun templates
// report it, for the NetApp right-sizing tab of the Reclaim page.
type NAVol struct {
	Cluster, SVM, Volume, Aggr, Node string
	Type                             string // rw, dp
	Size                             int64  // volume_size
	ReservePct                       float64
	SnapUsed, Overwrite              int64
	AutosizeMode                     string // off, grow, grow_shrink
	AutosizeMax                      int64
	Policy                           string
	SnapCount                        float64 // volume_snapshot_count
	LUNs                             []NASizeLUN
	Used                             int64 // volume_size_used (0: the LUNs' written bytes, or 60%)
	Idle                             bool  // no client I/O (idle.go)
}

// NASizeLUN is one LUN's lun_size and lun_size_used.
type NASizeLUN struct {
	Name       string
	Size, Used int64
}

const (
	dGiB = int64(1) << 30
	dTiB = int64(1) << 40
)

// netappVolumes gives every case LUN its own volume, sized right, and adds a
// second cluster with one volume per right-sizing case plus ordinary volumes.
// The cases (ntap-02, svm_app):
//
//	vol_bkp_oversized   1 TiB of LUNs in a 4 TiB volume                     -> shrink
//	vol_ora_arch_rsv    oversized, snapshot reserve 20% kept at 20%         -> shrink
//	vol_exch_snapspill  snapshots spill past a 0% reserve into LUN space    -> grow
//	vol_vdi_overcommit  6 TiB of thin LUNs in a 4 TiB volume, no autosize   -> grow
//	vol_web_autosize    tight, but autosize can grow it                     -> grow, covered
//	vol_sap_thick       thick LUNs, fractional reserve 100%, no room left   -> grow
//	vol_home_nas        NAS volume, no LUNs                                 -> not checked
//	vol_ora_dr_mirror   SnapMirror destination, oversized                   -> not checked
func (e *Estate) netappVolumes() {
	seen := map[string]int{}
	for _, l := range e.NALuns {
		size := l.Size
		if size == 0 {
			size = 500 * dGiB
		}
		k := l.Cluster + "/" + l.SVM + "/" + l.Volume
		lun := NASizeLUN{l.LUN, size, int64(float64(size) * (0.3 + 0.6*frac(l.LUN+"u")))}
		if i, ok := seen[k]; ok { // one more LUN in a volume that holds several
			v := &e.NAVols[i]
			v.LUNs = append(v.LUNs, lun)
			v.Size += roundGiB(float64(size) * (1.12 + 0.06*frac(l.LUN)))
			v.SnapUsed += int64(float64(size) * 0.03 * frac(l.LUN+"s"))
			continue
		}
		seen[k] = len(e.NAVols)
		e.NAVols = append(e.NAVols, NAVol{Cluster: l.Cluster, SVM: l.SVM, Volume: l.Volume, Aggr: l.Aggr, Node: l.Node, Type: "rw",
			Size: roundGiB(float64(size) * (1.12 + 0.06*frac(l.LUN))), SnapUsed: int64(float64(size) * 0.03 * frac(l.LUN+"s")),
			AutosizeMode: "off", Policy: "default", LUNs: []NASizeLUN{lun}})
	}
	add := func(name string, v NAVol, luns ...int64) {
		v.Cluster, v.SVM, v.Volume = "ntap-02", "svm_app", name
		v.Node = []string{"ntap-02-01", "ntap-02-02"}[h32(name)%2]
		v.Aggr = "aggr1_" + strings.TrimPrefix(v.Node, "ntap-02-")
		if v.Type == "" {
			v.Type = "rw"
		}
		if v.AutosizeMode == "" {
			v.AutosizeMode = "off"
		}
		if v.Policy == "" {
			v.Policy = "default"
		}
		for i, s := range luns {
			n := fmt.Sprintf("%s_lun%02d", strings.TrimPrefix(name, "vol_"), i+1)
			v.LUNs = append(v.LUNs, NASizeLUN{n, s, int64(float64(s) * (0.35 + 0.5*frac(n)))})
		}
		e.NAVols = append(e.NAVols, v)
	}
	add("vol_bkp_oversized", NAVol{Size: 4 * dTiB, SnapUsed: 30 * dGiB}, 512*dGiB, 512*dGiB)
	add("vol_ora_arch_rsv", NAVol{Size: 4 * dTiB, ReservePct: 20, SnapUsed: 40 * dGiB, Policy: "hourly_7d"}, 512*dGiB, 512*dGiB, 512*dGiB, 512*dGiB)
	add("vol_exch_snapspill", NAVol{Size: 3379 * dGiB, SnapUsed: 640 * dGiB, Policy: "daily_30d"}, dTiB, dTiB, dTiB)
	add("vol_vdi_overcommit", NAVol{Size: 4 * dTiB, SnapUsed: 60 * dGiB}, 2*dTiB, 2*dTiB, 2*dTiB)
	add("vol_web_autosize", NAVol{Size: 1126 * dGiB, ReservePct: 5, SnapUsed: 50 * dGiB, AutosizeMode: "grow", AutosizeMax: 2 * dTiB}, 512*dGiB, 512*dGiB)
	add("vol_sap_thick", NAVol{Size: 4198 * dGiB, Overwrite: 2 * dTiB, SnapUsed: 90 * dGiB, Policy: "none"}, dTiB, dTiB)
	add("vol_home_nas", NAVol{Size: 8 * dTiB, SnapUsed: 300 * dGiB})
	add("vol_ora_dr_mirror", NAVol{Size: 10 * dTiB, Type: "dp", AutosizeMode: "grow_shrink", AutosizeMax: 12 * dTiB}, dTiB)
	// Ordinary volumes: most sized right, a few with room to give back.
	for i := 1; i <= 36; i++ {
		name := fmt.Sprintf("vol_esx_ds%02d", i)
		var luns []int64
		var total int64
		for j := 0; j < 1+int(h32(name)%4); j++ {
			s := int64(256+256*int(h32(fmt.Sprint(name, j))%8)) * dGiB
			luns = append(luns, s)
			total += s
		}
		v := NAVol{SnapUsed: int64(float64(total) * 0.04 * frac(name+"s"))}
		over := 1.12 + 0.05*frac(name)
		if i%9 == 4 { // generous by a third or more
			over = 1.45 + 0.5*frac(name+"o")
		}
		if i%12 == 7 {
			v.ReservePct = 10
			over = 1.25 + 0.04*frac(name)
		}
		v.Size = roundGiB(float64(total) * over)
		add(name, v, luns...)
	}
}

func roundGiB(b float64) int64 { return (int64(b) + dGiB - 1) / dGiB * dGiB }

// ontapInventory is what the collector would save from Harvest's labels
// (sources/ontap): every volume, and every LUN with its serial, as the demo's
// lun_labels report them.
func (e *Estate) ontapInventory() {
	inv := &ontap.Inventory{Collected: time.Now()}
	for _, v := range e.NAVols {
		inv.Volumes = append(inv.Volumes, ontap.Volume{Cluster: v.Cluster, SVM: v.SVM, Name: v.Volume, Aggr: v.Aggr, Node: v.Node, Type: v.Type, SizeBytes: v.Size})
		if v.Cluster == naCluster {
			continue // the ESXi LUNs below
		}
		for _, l := range v.LUNs {
			inv.LUNs = append(inv.LUNs, ontap.LUN{Cluster: v.Cluster, SVM: v.SVM, Volume: v.Volume, Name: l.Name, Node: v.Node, SerialHex: naSerial(l.Name), SizeBytes: l.Size})
		}
	}
	for _, l := range e.NALuns {
		size := l.Size
		if size == 0 {
			size = 500 * dGiB
		}
		inv.LUNs = append(inv.LUNs, ontap.LUN{Cluster: l.Cluster, SVM: l.SVM, Volume: l.Volume, Name: l.LUN, Node: l.Node, SerialHex: strings.ToLower(l.Serial), SizeBytes: size})
	}
	// Trident's FlexVols (OpenShift ontap-san): the volumes of the OpenShift clusters' SVMs.
	seen := map[string]bool{}
	for _, n := range e.NANamespaces {
		if k := n.Cluster + "/" + n.SVM + "/" + n.Volume; n.Volume != "" && !seen[k] {
			seen[k] = true
			inv.Volumes = append(inv.Volumes, ontap.Volume{Cluster: n.Cluster, SVM: n.SVM, Name: n.Volume, Node: n.Node(), Aggr: n.Aggr(), Type: "rw", SizeBytes: n.Size})
		}
	}
	// FC LIFs (Harvest fc_lif_labels): the ESXi cluster's LIFs, home on nodes
	// 01 and 02 (0e on fabric A, 0f on B), and the fabric case's own pair on node 03.
	for f := 0; f < 2; f++ {
		port := []string{"0e", "0f"}[f]
		for k, w := range e.naLIFs[f] {
			inv.LIFs = append(inv.LIFs, ontap.LIF{Cluster: naCluster, SVM: naSVM, Name: fmt.Sprintf("lif_fc_%c%d", 'a'+f, k+1), WWPN: w,
				HomeNode: naNodes[k%2], HomePort: port, State: "up"})
		}
		for j, w := range e.naMoreLIF[f] { // the same pair on the site's other switches
			inv.LIFs = append(inv.LIFs, ontap.LIF{Cluster: naCluster, SVM: naSVM, Name: fmt.Sprintf("lif_fc_%c%d", 'a'+f, 6+j), WWPN: w,
				HomeNode: naNodes[j%2], HomePort: port, State: "up"})
		}
		for k, w := range e.naPortLIF[f] {
			inv.LIFs = append(inv.LIFs, ontap.LIF{Cluster: naCluster, SVM: naSVM, Name: fmt.Sprintf("lif_fc_%c%d", 'a'+f, 4+k), WWPN: w,
				HomeNode: portLIFNodes[k], HomePort: port, State: "up"})
		}
		for j, w := range e.naSmartLIF[f] {
			inv.LIFs = append(inv.LIFs, ontap.LIF{Cluster: naCluster, SVM: naSVM, Name: fmt.Sprintf("lif_sz_%c%d", 'a'+f, j+1), WWPN: w,
				HomeNode: naNodes[j%4], HomePort: port, State: "up"})
		}
		for j, pair := range e.naFabMore {
			inv.LIFs = append(inv.LIFs, ontap.LIF{Cluster: naCluster, SVM: naSVM, Name: fmt.Sprintf("lif_fc_%c%d", 'a'+f, 21+j), WWPN: pair[f],
				HomeNode: naNodes[2], HomePort: port, State: "up"})
		}
		if w := e.naFabLIF[f]; w != "" {
			inv.LIFs = append(inv.LIFs, ontap.LIF{Cluster: naCluster, SVM: naSVM, Name: fmt.Sprintf("lif_fc_%c3", 'a'+f), WWPN: w,
				HomeNode: naNodes[2], HomePort: port, State: "up"})
		}
	}
	// Selective LUN Map for the smart-zoning case: its LUN (node 01) is reported by
	// nodes 01 and 02 only, so the 4 zoned LIFs on nodes 03 and 04 carry none of its I/O.
	for _, l := range e.NALuns {
		if l.SmartZone {
			inv.LunMaps = append(inv.LunMaps, ontap.LunMap{Cluster: naCluster, SVM: naSVM, Volume: l.Volume, LUN: l.LUN, Igroup: "ig_smart", Nodes: []string{naNodes[0], naNodes[1]}})
		}
	}
	e.naIgroups(inv) // igroups and LUN maps for the ESXi LUNs (netapp_igroups.go)
	e.Inputs.ONTAP = inv
}
