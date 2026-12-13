package api

// What changed, the rows the verdicts name but the load rows miss
// (docs/ui-objects.md "What changed"). Stored series only, one range query
// per kind, on the VM's own LUNs, groups and host:
//   - NetApp: the owning node's busiest CPU domain rising (wafl_exempt,
//     nwk_exempt), an FC target port of the cluster starting to log link
//     errors, the node's HA partner taken over, an EMS event on the LUN's
//     volume or node raised in the window;
//   - PowerMax: the group's XCOPY MB/s (Storage vMotion and clones the array
//     copies), and for a group in SRDF the busiest SRDF director rising;
//   - PowerFlex: the host's client (SDC) cut off from the MDM (inventory
//     only: no history, so no time is invented);
//   - a state whose series begins inside the window (a datastore already
//     full, a snapshot already there) reads "already there when its history
//     starts" (NoHistory), never a change at that minute.

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

// riseOrAppear is riseOf, and also a series that begins inside the window
// already at least floor: a counter with no series until it counts (XCOPY,
// a delay center) rose from nothing when it appeared.
func riseOrAppear(pts [][2]float64, start time.Time, step time.Duration, floor float64) (since int64, normal, now float64, ok bool) {
	if since, normal, now, ok = riseOf(pts, floor); ok {
		return
	}
	if len(pts) == 0 || int64(pts[0][0]) <= start.Add(2*step).Unix() {
		return 0, 0, 0, false
	}
	now = pts[len(pts)-1][1]
	if now < floor {
		return 0, 0, 0, false
	}
	for _, p := range pts {
		if p[1] >= floor {
			return int64(p[0]), 0, now, true
		}
	}
	return 0, 0, 0, false
}

// startsLate: the series' first point is inside the window (it has no history before).
func startsLate(pts [][2]float64, start time.Time, step time.Duration) bool {
	return len(pts) > 0 && int64(pts[0][0]) > start.Add(2*step).Unix()
}

// moreScopeRises: see the top of this file.
func (s *Server) moreScopeRises(ctx context.Context, t *topology.Snapshot, vm *topology.VMDetail, start, end time.Time, step time.Duration, began int64) []scopeRise {
	var out []scopeRise
	win := fmt.Sprintf("[%ds]", int(step.Seconds()))
	rng := func(q string) []Series {
		ser, err := s.Metrics.QueryRange(ctx, q, start, end, step)
		if err != nil {
			return nil
		}
		return finiteSeries(ser)
	}
	row := func(c LoadChange) { out = append(out, scopeRise{c: c, scale: 1}) }
	type top struct {
		labels             map[string]string
		since              int64
		normal, now, ratio float64
	}
	best := func(ser []Series, floor float64, keep func(map[string]string) bool) *top {
		var b *top
		for _, x := range ser {
			if keep != nil && !keep(x.Labels) {
				continue
			}
			since, normal, now, ok := riseOrAppear(x.Points, start, step, floor)
			if !ok || began > 0 && since > began+5*60 { // rose after the VM slowed: not what changed
				continue
			}
			r := now / math.Max(normal, 1)
			if b == nil || r > b.ratio {
				b = &top{x.Labels, since, normal, now, r}
			}
		}
		return b
	}
	// busiest: of the risers, the one highest now (a busy %: the director the verdict names).
	busiest := func(ser []Series, floor float64, keep func(map[string]string) bool) *top {
		var b *top
		for _, x := range ser {
			if keep != nil && !keep(x.Labels) {
				continue
			}
			if since, normal, now, ok := riseOrAppear(x.Points, start, step, floor); ok && (began == 0 || since <= began+5*60) && (b == nil || now > b.now) {
				b = &top{x.Labels, since, normal, now, now / math.Max(normal, 1)}
			}
		}
		return b
	}
	seenNode, seenCluster, seenSG, seenArr := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	pflex := false
	var emsDone *[]ontap.Event
	seenHA := map[string]bool{} // a node's HA row once, whichever of the VM's LUNs it serves
	for _, dv := range vmDevices(vm, 4) {
		ld, err := t.LUN(ctx, dv[0])
		if err != nil || ld == nil {
			continue
		}
		switch {
		case ld.NetApp != nil && ld.NetApp.Node != "":
			n := ld.NetApp
			cl := pql(n.Cluster)
			if !seenNode[n.Cluster+"/"+n.Node] {
				seenNode[n.Cluster+"/"+n.Node] = true
				nsel := "{cluster=" + cl + ",node=" + pql(n.Node) + "}"
				if b := best(rng("max by (metric) (avg_over_time(node_cpu_domain_busy"+nsel+win+"))"), 30, func(l map[string]string) bool { return l["metric"] != "idle" }); b != nil {
					row(LoadChange{Kind: "array", Host: n.Cluster, What: "node " + n.Node + " CPU domain " + b.labels["metric"] + " %", Object: "node " + n.Node,
						Now: math.Round(b.now), Normal: math.Round(b.normal), Since: b.since})
				}
				// Its HA partner taken over (or itself): the node left serves both
				// nodes' LUNs. Harvest's node_labels state when it carries one, and
				// node_new_status (1 up, 0 not) stepping down.
				pair := map[string]bool{n.Node: true}
				haRow := func(node, st string, at int64) {
					if seenHA[node] {
						return
					}
					seenHA[node] = true
					obj := "node " + node
					if node != n.Node {
						obj += " (HA partner of " + n.Node + ")"
					}
					c := LoadChange{Kind: "config", What: "HA state", Object: obj + " (NetApp " + n.Cluster + ")", Before: "up", After: st, Now: 1, Since: at}
					if at == 0 {
						c.Before, c.NoHistory, c.Since = "", true, start.Unix()
						c.After = st + " (already when its history starts)"
					}
					row(c)
				}
				var nodes []string
				for _, x := range rng("max by (node) (last_over_time(node_labels{cluster=" + cl + "}[15m]))") {
					nodes = append(nodes, x.Labels["node"])
				}
				nodes = append(nodes, n.Node)
				slices.Sort(nodes)
				nodes = slices.Compact(nodes)
				for _, x := range rng("max by (node, ha_partner, state) (last_over_time(node_labels{cluster=" + cl + ",node=~" + metricRE(nodes) + `,state=~"taken_over|waiting_for_giveback|down"}[15m]))`) {
					if x.Labels["node"] == n.Node && x.Labels["ha_partner"] != "" {
						pair[x.Labels["ha_partner"]] = true
					}
					if x.Labels["ha_partner"] == n.Node {
						pair[x.Labels["node"]] = true
					}
					if (x.Labels["node"] == n.Node || x.Labels["ha_partner"] == n.Node) && slices.Contains(naDownStates, strings.ToLower(x.Labels["state"])) {
						var at int64
						if startsLate(x.Points, start, step) {
							at = int64(x.Points[0][0])
						}
						haRow(x.Labels["node"], strings.ReplaceAll(x.Labels["state"], "_", " "), at)
					}
				}
				for _, x := range rng("max by (node) (last_over_time(node_new_status{cluster=" + cl + "}[15m]))") {
					node := x.Labels["node"]
					if !pair[node] || len(x.Points) == 0 || x.Points[len(x.Points)-1][1] >= 0.5 {
						continue
					}
					at, before, _, _, _, ok := settingStep(x.Points, start, end, step, 0.01)
					switch {
					case ok && before >= 0.5:
						haRow(node, "down (taken over)", at)
					case !ok:
						haRow(node, "down (taken over)", 0)
					}
				}
			}
			// EMS events raised in the window on the LUN's volume or node (the
			// same read as the events page, once per VM).
			if emsDone == nil {
				evs, _ := ontap.ReadEvents(ctx, s.Metrics, start, end)
				emsDone = &evs
			}
			for _, e := range *emsDone {
				if e.Cluster != n.Cluster || !e.At.After(start.Add(2*step)) || (e.Volume != n.Volume && (e.Volume != "" || e.Node != n.Node)) {
					continue
				}
				obj := "volume " + n.Volume
				if e.Volume == "" {
					obj = "node " + e.Node
				}
				after := e.Name
				if e.Severity != "" {
					after += " (" + e.Severity + ")"
				}
				row(LoadChange{Kind: "config", What: "ONTAP event", Host: n.Cluster, Object: obj + " (NetApp " + n.Cluster + ")", After: after, Now: 1, Since: e.At.Unix()})
			}
			if !seenCluster[n.Cluster] {
				seenCluster[n.Cluster] = true
				// FC target ports: link errors per poll (the worst of each step).
				psel := `{__name__=~"fcp_invalid_crc|fcp_invalid_transmission_word|fcp_link_failure|fcp_loss_of_sync|fcp_loss_of_signal",cluster=` + cl + "}"
				if b := best(rng("max by (node, port) (max_over_time("+psel+win+"))"), 3, nil); b != nil {
					p := b.labels["node"] + " " + b.labels["port"]
					row(LoadChange{Kind: "array", Host: n.Cluster, What: "FC port " + p + " link errors (worst poll)", Object: "port " + p,
						Now: math.Round(b.now), Normal: math.Round(b.normal), Since: b.since})
				}
			}
		case ld.PowerMax != nil:
			pm := ld.PowerMax
			for _, sg := range pm.StorageGroups {
				if seenSG[pm.Array+"/"+sg] {
					continue
				}
				seenSG[pm.Array+"/"+sg] = true
				gsel := fmt.Sprintf("{array=%s,id=%s}", pql(pm.Array), pql(sg))
				if b := best(rng("max(avg_over_time(sanset_powermax_storage_group_xcopy_mb"+gsel+win+"))"), 50, nil); b != nil {
					row(LoadChange{Kind: "array", Host: arrayName(pm.Array), What: "storage group " + sg + " XCOPY MB/s (copies the array makes for ESXi)", Object: "storage group " + sg,
						Now: math.Round(b.now), Normal: math.Round(b.normal), Since: b.since})
				}
				// In SRDF: the SRDF directors every remote write goes through.
				if seenArr[pm.Array] {
					continue
				}
				ssel := fmt.Sprintf("{array=%s,sg=%s}", pql(pm.Array), pql(sg))
				if len(rng("max(last_over_time(sanset_powermax_srdf_state"+ssel+"[2h]))")) == 0 {
					continue
				}
				seenArr[pm.Array] = true
				asel := fmt.Sprintf("{array=%s}", pql(pm.Array))
				if b := busiest(rng("max by (id) (avg_over_time(sanset_powermax_rdf_director_percent_busy"+asel+win+"))"), 20, nil); b != nil {
					row(LoadChange{Kind: "array", Host: arrayName(pm.Array), What: "SRDF director " + b.labels["id"] + " busy %", Object: "SRDF director " + b.labels["id"],
						Now: math.Round(b.now), Normal: math.Round(b.normal), Since: b.since})
				}
			}
		case ld.PowerFlex != nil:
			pflex = true
		}
	}
	// The host's PowerFlex client: SANset reads its state from the inventory
	// only, so a disconnected SDC has no time: say so.
	if pflex && vm.Host != "" {
		rows, err := t.Rows(ctx, `SELECT x.system AS system, x.name AS name, COALESCE(x.state,'') AS state FROM pflex_sdcs x
 JOIN hosts h ON h.id = x.host_id JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ? ORDER BY x.system, x.name`, vm.VC, vm.Host)
		if err == nil {
			for _, r := range rows {
				if st := rowStr(r, "state"); pfSDCDisconnected(st) {
					row(LoadChange{Kind: "config", What: "PowerFlex client (SDC) state", Object: "SDC " + rowStr(r, "name") + " on " + vm.Host + " (PowerFlex " + rowStr(r, "system") + ")",
						After: st + " (SANset reads SDC states from the inventory and keeps no history of them: when it began is not known)", NoHistory: true, Since: start.Unix()})
				}
			}
		}
	}
	return out
}

// lateRow: a row of another object (a neighbour VM, another LUN, volume,
// group or pool) whose rise began more than one 5-minute sample after the
// VM's latency: a second change or a side effect, never what started it
// (seen: a storage group that rose 15 min after the latency listed as the
// only change).
func lateRow(c LoadChange, began int64) bool {
	if began == 0 || c.Since <= began+5*60 {
		return false
	}
	if c.Kind == "neighbour" {
		return true
	}
	if c.Kind == "array" && strings.HasPrefix(c.What, "FC port ") { // any port of the cluster: only one that rose first
		return true
	}
	return c.Kind == "array" && slices.ContainsFunc([]string{"(same volume)", "(same aggregate)", "(same pool)", "(same array)",
		"in the same volume", "on the same aggregate", "in the same pool", "on the same array"}, func(s string) bool { return strings.Contains(c.What, s) }) // named, or blind

}

// changeWords: a change feed row's kind and action in plain words ("ems
// changed" read like a log line).
func changeWords(kind, action string) string {
	k := map[string]string{
		"ems": "ONTAP event", "vcevent": "vCenter event", "powerflex": "PowerFlex change", "zone": "zone change", "port": "switch port change",
		"ucs": "UCS change", "login": "fabric login change", "masking": "masking change", "sg": "storage group change", "device": "device change",
		"rdm": "RDM change", "datastore": "datastore change", "vm": "VM change", "host": "host change", "config": "setting change",
		"version": "version change", "problem": "problem", "source": "source change",
	}[kind]
	if k == "" {
		return strings.TrimSpace(kind + " " + action)
	}
	switch action {
	case "", "changed":
		return k
	case "reconfigured":
		return k + ": reconfigured"
	case "vmotion":
		return k + ": vMotion"
	}
	return k + ": " + action
}
