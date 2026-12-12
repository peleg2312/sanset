package demo

// OpenShift PV causes (internal/api/diagnose_ocp.go): every Bound PowerMax
// PV with a pod gets a node (workers 1-19), 4 paths through its array's 4
// target ports under multipath, and an attachment to that node. On
// ocp-prod-01 five PVs move to workers 20-24, one cause each, nodes no other
// PV uses:
//
//	ocp-node-over-device  worker-21: its device waits 18 ms on the node, the array is fine
//	ocp-path-lost         worker-22: 2 of 4 paths
//	ocp-no-multipath      worker-23: 4 sd devices, no multipath device
//	ocp-node-fenced       worker-24: out-of-service taint
//	ocp-attach-stale      worker-20: still attached, its pod runs on worker-03
//
// The node-side await of every other device is 0.5-1.5 ms (Metrics.ocpNodeSeries).

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ocp"
)

// PVScenario is one OpenShift PV whose page must name Cause.
type PVScenario struct {
	Cluster, PV, Cause, Story string
}

// ocpNodeLat is one node device with its node-side await and IOPS.
type ocpNodeLat struct {
	cluster, node, naa string
	ms, iops           float64
}

// ocpTargets are an array's 4 FC target ports.
func ocpTargets(naa string) []string {
	arr := naa[len("naa.60000970") : len("naa.60000970")+12]
	out := make([]string, 4)
	for i := range out {
		out[i] = fmt.Sprintf("0x50000973%06x%02x", h32(arr)&0xffffff, 4*i+1)
	}
	return out
}

func ocpPaths(naa string, lun int, keep int) []string {
	var out []string
	for i, t := range ocpTargets(naa)[:keep] {
		hba := []string{"3b", "3b", "d8", "d8"}[i]
		out = append(out, fmt.Sprintf("pci-0000:%s:00.0-fc-%s-lun-%d", hba, t, lun))
	}
	slices.Sort(out)
	return out
}

// ocpNodeCases plants the node view and the five cases (after openShift).
func (e *Estate) ocpNodeCases() {
	now := time.Now()
	for _, inv := range e.Inputs.OpenShift {
		node := func(i int) *ocp.Node {
			name := fmt.Sprintf("%s-worker-%02d", inv.Cluster, i)
			for k := range inv.Nodes {
				if inv.Nodes[k].Name == name {
					return &inv.Nodes[k]
				}
			}
			return nil
		}
		if node(24) == nil {
			continue
		}
		inv.NodeLUNsRead = true
		lun := map[string]int{}
		type pick struct {
			i    int
			code string
			w    int
		}
		var picks []pick
		cases := []string{"ocp-node-over-device", "ocp-path-lost", "ocp-no-multipath", "ocp-node-fenced", "ocp-attach-stale"}
		caseNode := map[string]int{"ocp-node-over-device": 21, "ocp-path-lost": 22, "ocp-no-multipath": 23, "ocp-node-fenced": 24, "ocp-attach-stale": 3}
		for i := range inv.PVs {
			pv := &inv.PVs[i]
			if pv.NAA == "" || !strings.HasPrefix(pv.NAA, "naa.60000970") || pv.Phase != "Bound" || len(pv.Pods) == 0 || strings.HasPrefix(pv.Claim, "restore/") {
				continue
			}
			w := 1 + int(h32(pv.Name+"node")%19)
			code := ""
			if inv.Cluster == "ocp-prod-01" && len(picks) < len(cases) && i%7 == 3 {
				code = cases[len(picks)]
				w = caseNode[code]
				picks = append(picks, pick{i, code, w})
			}
			n := node(w)
			pv.Nodes = []string{n.Name}
			lun[n.Name]++
			keep, mp := 4, true
			switch code {
			case "ocp-path-lost":
				keep = 2
			case "ocp-no-multipath":
				mp = false
			}
			inv.NodeLUNs = append(inv.NodeLUNs, ocp.NodeLUN{Node: n.Name, NAA: pv.NAA, Paths: ocpPaths(pv.NAA, lun[n.Name], keep), MPath: mp})
			n.Attached = append(n.Attached, ocp.AttachKey(pv.Driver, pv.Handle))
			ms := 0.5 + frac(pv.Name+"nl")
			if code == "ocp-node-over-device" {
				ms = 18
			}
			if mp {
				e.ocpNodeLats = append(e.ocpNodeLats, ocpNodeLat{inv.Cluster, n.Name, pv.NAA, ms, 120 + 900*frac(pv.Name+"ni")})
			}
			switch code {
			case "ocp-node-fenced":
				n.Taints = append(n.Taints, "node.kubernetes.io/out-of-service=nodeshutdown:NoExecute")
				n.NotReady = true
			case "ocp-attach-stale":
				// The pod moved to worker-03; worker-20 still holds the PV.
				old := node(20)
				old.Attached = append(old.Attached, ocp.AttachKey(pv.Driver, pv.Handle))
				if inv.StaleAttach == nil {
					inv.StaleAttach = map[string]time.Time{}
				}
				inv.StaleAttach[old.Name+"|"+pv.Name] = now.Add(-2 * time.Hour)
			}
			if code != "" {
				e.PVScenarios = append(e.PVScenarios, PVScenario{Cluster: inv.Cluster, PV: pv.Name, Cause: code, Story: map[string]string{
					"ocp-node-over-device": "PV slow on its node, array fine (multipath, HBA or fabric)",
					"ocp-path-lost":        "Node reaches the PV's LUN on 2 of 4 paths",
					"ocp-no-multipath":     "Node uses the PV's LUN with no multipath device",
					"ocp-node-fenced":      "Node holding the PV is fenced (out-of-service)",
					"ocp-attach-stale":     "PV still attached to the node its pod left",
				}[code]})
			}
		}
		slices.SortFunc(inv.NodeLUNs, func(a, b ocp.NodeLUN) int { return strings.Compare(a.Node+a.NAA, b.Node+b.NAA) })
	}
}

// ocpNodeSeries answers sanset_ocp_node_dev_await_ms and _iops.
func (m *Metrics) ocpNodeSeries(name string) ([]gen, bool) {
	if name != "sanset_ocp_node_dev_await_ms" && name != "sanset_ocp_node_dev_iops" {
		return nil, false
	}
	out := make([]gen, 0, len(m.E.ocpNodeLats))
	for _, x := range m.E.ocpNodeLats {
		v := x.ms
		if name == "sanset_ocp_node_dev_iops" {
			v = x.iops
		}
		out = append(out, gen{labels: map[string]string{"instance": x.cluster, "node": x.node, "naa": x.naa}, f: func(float64) float64 { return v }})
	}
	return out, true
}
