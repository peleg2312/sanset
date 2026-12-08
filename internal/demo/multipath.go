package demo

import (
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// ESXi multipathing for the demo (docs/multipath.md): every host's PowerMax
// and NetApp LUNs carry a record as the kuparashit esx export might give it
// (Round Robin, IOPS 1 on PowerMax, the vendor SATP, 4 active paths, queue
// depth 64) and every HBA its model, driver and firmware. A few hosts with no
// slow VM break one rule each, for the Health checks page, and the
// host-psp-not-rr case's host sends everything down one path (MRU). One
// cluster with no slow VM has a third of its hosts on an older HBA driver and
// firmware (check hba_mixed_cluster).

var (
	mpGood   = map[string]kuparashit.PathInfo{"pmax": kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1, 64, 4, 4, 0, 0), "netapp": kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_ALUA", 1000, 64, 4, 2, 0, 0)}
	mpPlants = []struct {
		check string
		pm    kuparashit.PathInfo
		n     int // LUNs it touches (0: all)
	}{
		{"mp_not_rr", kuparashit.NewPathInfo("VMW_PSP_FIXED", "VMW_SATP_SYMM", -1, 64, 4, 4, 0, 0), 0},
		{"mp_rr_iops", kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1000, 64, 4, 4, 0, 0), 0},
		{"mp_satp", kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_DEFAULT_AA", 1, 64, 4, 4, 0, 0), 6},
		{"mp_paths_down", kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1, 64, 4, 2, 0, 2), 0},
		{"mp_paths_uneven", kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1, 64, 2, 2, 0, 0), 12},
		{"mp_queue_depth", kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1, 16, 4, 4, 0, 0), 0},
	}
	mpMRU = kuparashit.NewPathInfo("VMW_PSP_MRU", "VMW_SATP_SYMM", -1, 64, 4, 4, 0, 0)
)

// HBA driver and firmware: the estate's version and the older one the mixed
// cluster's odd hosts run.
var (
	hbaModel         = "Cisco VIC 1440"
	hbaNew, hbaNewFW = "nfnic 5.0.0.43", "5.2(3c)"
	hbaOld, hbaOldFW = "nfnic 5.0.0.37", "5.2(1a)"
)

// HBAMixedCluster is the "vc/cluster" planted with mixed HBA driver and
// firmware.
func (e *Estate) HBAMixedCluster() string { return e.hbaMixed }

// MPPlanted names the host that breaks each multipath check ("vc/host").
func (e *Estate) MPPlanted() map[string]string { return e.mpPlanted }

// fillMultipath sets every host's records, aligned with its final LUN list.
func (e *Estate) fillMultipath() {
	busy := map[string]bool{faultHost: true, unzonedHost: true}
	for _, v := range e.VMs {
		if v.Hot > 0 || v.RDMs > 0 {
			busy[v.VC+"/"+v.Host] = true
		}
	}
	type hk struct{ vc, name, cluster string }
	var free []hk
	size := map[string]int{}
	for _, x := range e.Exports {
		for name, h := range x.ESX {
			size[x.VC+"/"+h.Cluster]++
			if !busy[x.VC+"/"+name] && !busy[name] && len(h.LUNs) >= 12 && h.Cluster != "" {
				free = append(free, hk{x.VC, name, h.Cluster})
			}
		}
	}
	sort.Slice(free, func(i, j int) bool { return free[i].vc+"/"+free[i].name < free[j].vc+"/"+free[j].name })
	// Mixed HBA versions: the first cluster of 4+ hosts with no busy host.
	clusterHosts := map[string][]string{}
	quiet := map[string]bool{}
	for _, x := range e.Exports {
		for name, h := range x.ESX {
			if h.Cluster == "" {
				continue
			}
			k := x.VC + "/" + h.Cluster
			if _, ok := quiet[k]; !ok {
				quiet[k] = true
			}
			clusterHosts[k] = append(clusterHosts[k], name)
			if busy[x.VC+"/"+name] || busy[name] {
				quiet[k] = false
			}
		}
	}
	e.hbaMixed = ""
	for _, k := range sortedKeys(clusterHosts) {
		if quiet[k] && len(clusterHosts[k]) >= 4 {
			e.hbaMixed = k
			break
		}
	}
	oldHBA := map[string]bool{}
	if hs := clusterHosts[e.hbaMixed]; len(hs) > 0 {
		sort.Strings(hs)
		vc, _, _ := strings.Cut(e.hbaMixed, "/")
		for i, n := range hs {
			if i%3 == 1 {
				oldHBA[vc+"/"+n] = true
			}
		}
	}
	plant := map[string]int{} // vc/host -> index in mpPlants
	e.mpPlanted = map[string]string{}
	used := map[string]bool{}
	for i, p := range mpPlants {
		for _, h := range free {
			k := h.vc + "/" + h.name
			// one plant per host, in clusters of at least 3 hosts (path counts compare peers)
			if used[k] || size[h.vc+"/"+h.cluster] < 3 {
				continue
			}
			used[k] = true
			plant[k] = i
			e.mpPlanted[p.check] = k
			break
		}
	}
	for _, x := range e.Exports {
		for name, h := range x.ESX {
			k := x.VC + "/" + name
			h.MP = make([]kuparashit.PathInfo, len(h.LUNs))
			pi, planted := plant[k]
			n := 0
			for i, naa := range h.LUNs {
				var p kuparashit.PathInfo
				switch {
				case strings.HasPrefix(naa, "naa.6000097"):
					p = mpGood["pmax"]
				case strings.HasPrefix(naa, "naa.600a0980"):
					p = mpGood["netapp"]
				default:
					continue // PowerFlex through the SDC: not multipathed by ESXi
				}
				if bad, ok := e.mpHost[k]; ok {
					p = bad
				} else if planted && strings.HasPrefix(naa, "naa.6000097") && (mpPlants[pi].n == 0 || n < mpPlants[pi].n) {
					p = mpPlants[pi].pm
					n++
				}
				h.MP[i] = p
			}
			h.HBAs = nil
			for _, w := range h.PWWNs {
				drv, fw := hbaNew, hbaNewFW
				if oldHBA[k] {
					drv, fw = hbaOld, hbaOldFW
				}
				h.HBAs = append(h.HBAs, kuparashit.HBAInfo{WWPN: w, Model: hbaModel, Driver: drv, Firmware: fw})
			}
			x.ESX[name] = h
		}
	}
}
