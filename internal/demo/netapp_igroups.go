package demo

import (
	"strings"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// naIgroups gives the ESXi NetApp LUNs igroups and LUN maps as a real site has
// them (one FC igroup per ESXi cluster holding every HBA of its hosts, each LUN
// mapped to the igroups of the clusters that see it, reported by its node and
// that node's HA partner), so the igroup and LIF pages have something to show.
// The fabric cases with LIFs of their own (HotLIF, OwnLIF, SmartZone) keep
// their own layout: no map is added for them. Every host that sees a NetApp LUN
// is in an igroup: an HBA in no FC igroup of the SVM is taken for iSCSI (ethernet_lanes.go).
func (e *Estate) naIgroups(inv *ontap.Inventory) {
	special := map[string]bool{}
	for _, l := range e.NALuns {
		if l.HotLIF || l.OwnLIF || l.SmartZone {
			special["naa.600a0980"+strings.ToLower(l.Serial)] = true
		}
	}
	byNAA := map[string]NALun{}
	for _, l := range e.NALuns {
		byNAA["naa.600a0980"+strings.ToLower(l.Serial)] = l
	}
	members := map[string]map[string]bool{} // igroup -> initiators
	maps := map[string]map[string]bool{}    // naa -> igroups
	for _, ex := range e.Exports {
		for _, h := range ex.ESX {
			ig := ""
			for _, naa := range h.LUNs {
				if _, ok := byNAA[naa]; !ok {
					continue
				}
				if ig == "" {
					ig = "ig_" + strings.ToLower(strings.NewReplacer(" ", "_", "/", "_").Replace(h.Cluster))
				}
				if special[naa] {
					continue // in the igroup (an FC host of the SVM), but no map: its paths stay as planted
				}
				if maps[naa] == nil {
					maps[naa] = map[string]bool{}
				}
				maps[naa][ig] = true
			}
			if ig == "" {
				continue
			}
			if members[ig] == nil {
				members[ig] = map[string]bool{}
			}
			for _, w := range h.PWWNs {
				members[ig][w] = true
			}
		}
	}
	for _, ig := range sortedKeys(members) {
		inv.Igroups = append(inv.Igroups, ontap.Igroup{Cluster: naCluster, SVM: naSVM, Name: ig, Protocol: "fcp", Initiators: sortedKeys(members[ig])})
	}
	for _, naa := range sortedKeys(maps) {
		l := byNAA[naa]
		nodes := []string{l.Node, naPartner(l.Node)}
		if l.Node != naNodes[0] && l.Node != naNodes[1] {
			// The ESXi LIFs are on nodes 01 and 02: a LUN on another HA pair (the "node"
			// case) is also reported there (lun mapping add-reporting-nodes), as its hosts
			// reach it through them (indirect I/O); otherwise SLM hides it from them.
			nodes = append(nodes, naNodes[0], naNodes[1])
		}
		for _, ig := range sortedKeys(maps[naa]) {
			inv.LunMaps = append(inv.LunMaps, ontap.LunMap{Cluster: l.Cluster, SVM: l.SVM, Volume: l.Volume, LUN: l.LUN, Igroup: ig, Nodes: nodes})
		}
	}
}

// naPartner is a demo node's HA partner: 01-02, 03-04, ...
func naPartner(node string) string {
	n := len(node)
	if n < 2 {
		return node
	}
	d := node[n-1]
	if (d-'0')%2 == 1 {
		return node[:n-1] + string(d+1)
	}
	return node[:n-1] + string(d-1)
}
