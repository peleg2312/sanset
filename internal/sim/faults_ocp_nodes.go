package sim

// OpenShift nodes and the node-side view of the PVs' devices (docs/openshift.md
// "Node paths and latency"): /api/v1/nodes with volumesAttached and taints,
// pods with spec.nodeName, and the cluster Thanos answering the node-exporter
// queries (node_disk_info, node_disk_device_mapper_info, dm-* await and IOPS).
// Every Bound PowerMax PV sits on worker-01..06 with 4 paths (2 HBAs x 2
// target ports of its array) under multipath, await 0.8 ms. Faults, on ocp-1:
//
//	ocp-node-over-device  one PV's device waits 25 ms on its node (array fine)
//	ocp-path-lost         one PV on worker-07 reaches its LUN on 2 of 4 paths
//	ocp-no-multipath      one PV on worker-08 has 4 sd devices, no multipath device
//	ocp-node-fenced       worker-06 carries node.kubernetes.io/out-of-service
//	ocp-attach-stale      one PV is still attached to worker-07, its pod on its own node

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	FaultOCPNodeOverDevice = "ocp-node-over-device"
	FaultOCPPathLost       = "ocp-path-lost"
	FaultOCPNoMultipath    = "ocp-no-multipath"
	FaultOCPNodeFenced     = "ocp-node-fenced"
	FaultOCPAttachStale    = "ocp-attach-stale"
)

func init() {
	FaultModes = append(FaultModes, FaultOCPNodeOverDevice, FaultOCPPathLost, FaultOCPNoMultipath, FaultOCPNodeFenced, FaultOCPAttachStale)
}

// ocpSimWorkers is the number of worker nodes per simulated cluster.
const ocpSimWorkers = 8

// ocpNodePV is a Bound PowerMax PV of cluster idx with its node.
type ocpNodePV struct {
	p          int
	naa        string
	node       string
	paths      int
	mpath      bool
	await      float64
	staleOn    string // also attached here (ocp-attach-stale)
	driver, hd string
}

// ocpNodePVs lists the Bound PowerMax PVs of cluster idx with where they sit.
func (e *Estate) ocpNodePVs(idx int) []ocpNodePV {
	var out []ocpNodePV
	nth := 0
	for p := 0; p < e.Scale.PVsPerOCP; p++ {
		if ocpBackend(p) != "pmax" || p%50 == 0 || idx >= len(e.ocpDev) || p >= len(e.ocpDev[idx]) || e.ocpDev[idx][p] == nil {
			continue
		}
		d := e.ocpDev[idx][p]
		x := ocpNodePV{p: p, naa: d.NAA, node: fmt.Sprintf("ocp%d-worker-%02d", idx+1, 1+p%6), paths: 4, mpath: true, await: 0.8,
			driver: "csi-powermax.dellemc.com", hd: fmt.Sprintf("csi-ocp%d-pmax-%08x-%s-%s", idx, p, e.ArrayIDs[d.Array], d.ID)}
		if idx == 0 {
			nth++
			switch {
			case nth == 1 && e.Fault(FaultOCPNodeOverDevice):
				x.await = 25
			case nth == 2 && e.Fault(FaultOCPPathLost):
				x.node, x.paths = "ocp1-worker-07", 2
			case nth == 3 && e.Fault(FaultOCPNoMultipath):
				x.node, x.mpath = "ocp1-worker-08", false
			case nth == 4 && e.Fault(FaultOCPAttachStale):
				x.staleOn = "ocp1-worker-07"
			}
		}
		out = append(out, x)
	}
	return out
}

// ocpTargetsOf are the 2 HBAs x 2 target ports of the PowerMax array behind naa.
func ocpTargetsOf(naa string, keep int) []string {
	arr := 0
	for _, c := range naa[:min(len(naa), len("naa.60000970")+12)] { // the array serial: one set of ports per array
		arr = arr*31 + int(c)
	}
	var out []string
	for i := range keep {
		out = append(out, fmt.Sprintf("pci-0000:%s:00.0-fc-0x50000973%06x%02x", []string{"3b", "3b", "d8", "d8"}[i], arr&0xffffff, i+1))
	}
	return out
}

// ocpNodes serves /api/v1/nodes: workers with their attached PVs and taints.
func (e *Estate) ocpNodes(idx int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if e.ocpListFault(w, r, idx) {
			return
		}
		att := map[string][]any{}
		for _, x := range e.ocpNodePVs(idx) {
			att[x.node] = append(att[x.node], map[string]any{"name": "kubernetes.io/csi/" + x.driver + "^" + x.hd, "devicePath": ""})
			if x.staleOn != "" {
				att[x.staleOn] = append(att[x.staleOn], map[string]any{"name": "kubernetes.io/csi/" + x.driver + "^" + x.hd, "devicePath": ""})
			}
		}
		var items []any
		for i := 1; i <= ocpSimWorkers; i++ {
			name := fmt.Sprintf("ocp%d-worker-%02d", idx+1, i)
			var taints []any
			ready := "True"
			if idx == 0 && i == 6 && e.Fault(FaultOCPNodeFenced) {
				taints, ready = append(taints, map[string]any{"key": "node.kubernetes.io/out-of-service", "value": "nodeshutdown", "effect": "NoExecute"}), "False"
			}
			items = append(items, map[string]any{"metadata": map[string]any{"name": name},
				"spec": map[string]any{"taints": taints},
				"status": map[string]any{"addresses": []any{map[string]any{"type": "InternalIP", "address": fmt.Sprintf("10.70.%d.%d", idx, i)}},
					"conditions": []any{map[string]any{"type": "Ready", "status": ready}}, "volumesAttached": att[name]}})
		}
		writeJSON(w, map[string]any{"kind": "NodeList", "metadata": map[string]any{"continue": ""}, "items": items})
	}
}

// ocpPodNodes sets spec.nodeName on the pods of a page (pod "<claim>-pod", claim "data-<p>").
func (e *Estate) ocpPodNodes(idx int, items []any) {
	on := map[int]string{}
	for _, x := range e.ocpNodePVs(idx) {
		on[x.p] = x.node
	}
	for _, it := range items {
		m, _ := it.(map[string]any)
		md, _ := m["metadata"].(map[string]any)
		name, _ := md["name"].(string)
		p, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "data-"), "-pod"))
		spec, _ := m["spec"].(map[string]any)
		if err != nil || spec == nil {
			continue
		}
		if n, ok := on[p]; ok {
			spec["nodeName"] = n
		} else {
			spec["nodeName"] = fmt.Sprintf("ocp%d-worker-%02d", idx+1, 1+p%6)
		}
	}
}

// ocpNodeQuery answers the node-exporter queries of the Thanos querier; false for any other query.
func (e *Estate) ocpNodeQuery(w http.ResponseWriter, r *http.Request, idx int) bool {
	q := r.URL.Query().Get("query")
	paths, lat := strings.Contains(q, "node_disk_info"), strings.Contains(q, "node_disk_read_time_seconds_total")
	if !paths && !lat {
		return false
	}
	now := float64(time.Now().Unix())
	one := func(m map[string]string, v float64) any {
		return map[string]any{"metric": m, "value": []any{now, strconv.FormatFloat(v, 'f', -1, 64)}}
	}
	res := []any{}
	for _, x := range e.ocpNodePVs(idx) {
		wwid := "3" + strings.TrimPrefix(x.naa, "naa.")
		dm := fmt.Sprintf("dm-%d", x.p)
		if lat {
			if x.mpath {
				res = append(res, one(map[string]string{"instance": x.node, "device": dm, "uuid": "mpath-" + wwid, "m": "await"}, x.await),
					one(map[string]string{"instance": x.node, "device": dm, "uuid": "mpath-" + wwid, "m": "iops"}, 150))
			}
			continue
		}
		for i, t := range ocpTargetsOf(x.naa, x.paths) {
			res = append(res, one(map[string]string{"instance": x.node, "device": fmt.Sprintf("sd%d-%d", x.p, i), "path": t + "-lun-" + strconv.Itoa(x.p%250),
				"serial": strings.TrimPrefix(x.naa, "naa."), "wwn": "0x" + strings.TrimPrefix(x.naa, "naa.")[:16]}, 1))
		}
		if x.mpath {
			res = append(res, one(map[string]string{"instance": x.node, "device": dm, "uuid": "mpath-" + wwid}, 1))
		}
	}
	writeJSON(w, map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": res}})
	return true
}
