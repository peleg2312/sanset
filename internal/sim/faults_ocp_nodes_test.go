package sim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/topology"
)

// The real collector reads the node view: paths, multipath, attachments,
// taints, pod nodes and node-side await; each fault shows, the clean cluster
// shows none.
func TestOCPNodeFaults(t *testing.T) {
	e := New(ocpScale(), 1)
	if err := e.SetFaults(strings.Join([]string{FaultOCPNodeOverDevice, FaultOCPPathLost, FaultOCPNoMultipath, FaultOCPNodeFenced, FaultOCPAttachStale}, ",")); err != nil {
		t.Fatal(err)
	}
	for idx := range 2 {
		col, _ := ocpCollector(t, e, idx)
		r, err := col.Cycle(context.Background(), time.Now())
		if err != nil || r.Inventory == nil {
			t.Fatalf("ocp-%d: %v", idx+1, err)
		}
		inv := r.Inventory
		if !inv.NodeLUNsRead || len(inv.NodeLUNs) == 0 || len(inv.Nodes) != ocpSimWorkers {
			t.Fatalf("ocp-%d: %d node LUNs, %d nodes", idx+1, len(inv.NodeLUNs), len(inv.Nodes))
		}
		gaps := topology.PathGaps(inv.NodeLUNs)
		nomp, fenced, slow, withNodes := 0, 0, 0, 0
		for _, l := range inv.NodeLUNs {
			if !l.MPath {
				nomp++
			}
		}
		for _, n := range inv.Nodes {
			if ocp.FenceTaint(n.Taints) != "" {
				fenced++
			}
		}
		for _, s := range r.NodeLat {
			if s.Name == "sanset_ocp_node_dev_await_ms" && s.Value >= 10 {
				slow++
			}
		}
		for _, pv := range inv.PVs {
			if len(pv.Nodes) > 0 {
				withNodes++
			}
		}
		want := map[bool]int{true: 1, false: 0}[idx == 0]
		if len(gaps) != want || nomp != want || fenced != want || slow != want || len(inv.StaleAttach) != want {
			t.Errorf("ocp-%d: gaps %d, no multipath %d, fenced %d, slow %d, stale %d; want %d each", idx+1, len(gaps), nomp, fenced, slow, len(inv.StaleAttach), want)
		}
		if withNodes == 0 || len(r.NodeLat) == 0 {
			t.Errorf("ocp-%d: %d PVs with a node, %d latency samples", idx+1, withNodes, len(r.NodeLat))
		}
	}
}
