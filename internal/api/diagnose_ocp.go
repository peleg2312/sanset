package api

// "Why is it slow / at risk" for one OpenShift PV (the ocp-pvc object page).
// OpenShift PVs have no VM diagnosis: a bare-metal node has no ESXi view of
// its PVs. The PV's own causes, each from data SANset already stores:
//
//	ocp-node-over-device  the node's multipath device of the PV waits >= 10 ms and >= 3x
//	                      the array object's latency, at >= 20 IOPS
//	                      (sanset_ocp_node_dev_await_ms / _iops, node-exporter via Thanos, 5 min)
//	ocp-path-lost         a node reaches the PV's LUN on fewer paths than its peers reach the
//	                      same targets (topology ocp_node_luns, hourly)
//	ocp-no-multipath      the LUN has 2+ sd devices on the node and no dm-multipath device (same read)
//	ocp-node-fenced       a node holding the PV carries an out-of-service or podmon taint (nodes list)
//	ocp-attach-stale      the PV is attached to a node none of its pods runs on, > 30 min (nodes + pods)
//
// Order: a slow PV whose node lost paths or runs without multipath is named
// for that (it explains the node-side wait, caseDeps); then the node-side
// wait; then the risks, worst first. docs/diagnosis.md "OpenShift PVs".

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Limits of the node-side wait (research/ocp.md #1).
const (
	ocpNodeAwaitMs  = 10.0 // node await, ms
	ocpNodeOverX    = 3.0  // times the array object's latency
	ocpNodeMinIOPS  = 20.0 // IOPS on the device (the collector leaves quieter ones out)
	ocpNodeLatQuery = `last_over_time(%s{instance=%q,naa=%q}[15m])`
)

// ocpNodeLUN is one node's view of one of the PV's devices.
type ocpNodeLUN struct {
	node, naa, missing string
	paths, expected    int
	mpath              bool
}

// ocpPVData is what the PV diagnosis reads.
type ocpPVData struct {
	luns     []ocpNodeLUN
	fenced   map[string]string  // node -> taint
	stale    map[string]string  // node -> since (RFC 3339)
	attached []string           // nodes the PV is attached to
	await    map[string]string  // node -> the device of its worst await
	lat      map[string]float64 // node -> await ms (worst device)
	iops     map[string]float64 // node -> IOPS of that device
	arrayMs  *float64           // the array object's latency now (worst of read and write)
	array    string             // what that is ("PowerMax storage group", "NetApp LUN")
	pathsOn  bool               // the cluster's node paths were read
	mpathOn  bool               // some node of the cluster has multipath devices
	nodesOn  bool               // the cluster's nodes were read
}

// ocpPVVerdict is the PV's cause.
type ocpPVVerdict struct {
	Case, Tone, Title, Detail, Fix, Where string
	Evidence                              []string
}

// loadOCPPV reads the PV's node rows (topology) and node-side latency (VictoriaMetrics).
func (s *Server) loadOCPPV(ctx context.Context, t *topology.Snapshot, r topology.PVRow, metrics []ObjMetric) ocpPVData {
	d := ocpPVData{fenced: map[string]string{}, stale: map[string]string{}, await: map[string]string{}, lat: map[string]float64{}, iops: map[string]float64{}}
	// An older snapshot has none of these tables: errors read as nothing.
	if rows, err := t.Rows(ctx, `SELECT paths_read, nodes FROM ocp_node_src WHERE cluster = ?`, r.Cluster); err == nil && len(rows) == 1 {
		d.pathsOn, d.nodesOn = rowInt(rows[0], "paths_read") == 1, rowInt(rows[0], "nodes") > 0
	}
	if rows, err := t.Rows(ctx, `SELECT 1 x FROM ocp_node_luns WHERE cluster = ? AND mpath = 1 LIMIT 1`, r.Cluster); err == nil {
		d.mpathOn = len(rows) > 0
	}
	if rows, err := t.Rows(ctx, `SELECT node, naa, paths, expected, COALESCE(missing, '') missing, mpath FROM ocp_node_pv WHERE cluster = ? AND pv = ? ORDER BY node, naa`, r.Cluster, r.PV); err == nil {
		for _, x := range rows {
			d.luns = append(d.luns, ocpNodeLUN{node: rowStr(x, "node"), naa: rowStr(x, "naa"), missing: rowStr(x, "missing"),
				paths: int(rowInt(x, "paths")), expected: int(rowInt(x, "expected")), mpath: rowInt(x, "mpath") == 1})
		}
	}
	nodes := map[string]bool{}
	for _, l := range d.luns {
		nodes[l.node] = true
	}
	if rows, err := t.Rows(ctx, `SELECT node, COALESCE(stale_since, '') since FROM ocp_node_attached WHERE cluster = ? AND pv = ? ORDER BY node`, r.Cluster, r.PV); err == nil {
		for _, x := range rows {
			n := rowStr(x, "node")
			d.attached, nodes[n] = append(d.attached, n), true
			if v := rowStr(x, "since"); v != "" {
				d.stale[n] = v
			}
		}
	}
	if rows, err := t.Rows(ctx, `SELECT node, taint FROM ocp_node_fenced WHERE cluster = ?`, r.Cluster); err == nil {
		for _, x := range rows {
			if n := rowStr(x, "node"); nodes[n] {
				d.fenced[n] = rowStr(x, "taint")
			}
		}
	}
	// The array object's latency: the page's own numbers (deviceSpecs, the NetApp LUN or namespace).
	for _, m := range metrics {
		if in(m.Key, "dev_w", "dev_r", "ns_w", "ns_r") && m.Now != nil && (d.arrayMs == nil || *m.Now > *d.arrayMs) {
			v := *m.Now
			d.arrayMs, d.array = &v, strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(m.Label, "Array write latency ("), "Array read latency ("), "Array latency ("), ")")
		}
	}
	if s.Metrics == nil || len(d.luns) == 0 {
		return d
	}
	now := evalAt(ctx)
	naas := map[string]bool{}
	for _, l := range d.luns {
		if l.mpath {
			naas[l.naa] = true
		}
	}
	for _, naa := range slices.Sorted(maps.Keys(naas)) {
		aw, err := s.Metrics.QueryRange(ctx, fmt.Sprintf(ocpNodeLatQuery, "sanset_ocp_node_dev_await_ms", r.Cluster, naa), now, now, time.Minute)
		if err != nil {
			continue
		}
		io, _ := s.Metrics.QueryRange(ctx, fmt.Sprintf(ocpNodeLatQuery, "sanset_ocp_node_dev_iops", r.Cluster, naa), now, now, time.Minute)
		ops := map[string]float64{}
		for _, x := range io {
			if v, ok := lastPoint(x); ok {
				ops[x.Labels["node"]] = v
			}
		}
		for _, x := range aw {
			n := x.Labels["node"]
			v, ok := lastPoint(x)
			if n == "" || !ok {
				continue
			}
			if old, ok := d.lat[n]; !ok || v > old {
				d.lat[n], d.iops[n], d.await[n] = v, ops[n], naa
			}
		}
	}
	return d
}

// ocpPVDiagnose gives the PV's verdict, and one line per finding (the verdict's first).
func ocpPVDiagnose(pv string, d ocpPVData) (*ocpPVVerdict, []ObjLine) {
	var lines []ObjLine
	type cand struct {
		v    ocpPVVerdict
		node string
		ms   float64
	}
	var slow, lost, nomp, fenced, stale []cand
	// Node-side wait against the array.
	for _, n := range slices.Sorted(maps.Keys(d.lat)) {
		ms, ops := d.lat[n], d.iops[n]
		if ms < ocpNodeAwaitMs || ops < ocpNodeMinIOPS || d.arrayMs == nil || ms < ocpNodeOverX*max(*d.arrayMs, 0.1) {
			continue
		}
		arr := cmp.Or(d.array, "array object")
		slow = append(slow, cand{node: n, ms: ms, v: ocpPVVerdict{Case: "ocp-node-over-device", Tone: "crit",
			Title:  fmt.Sprintf("PV %s on node %s waits %.1f ms; its %s answers in %.1f ms", pv, n, ms, arr, *d.arrayMs),
			Detail: fmt.Sprintf("The time is lost between node %s and the array (multipath, HBA or iSCSI NIC, or the fabric), not in the array.", n),
			Fix:    fmt.Sprintf("On %s: multipath -ll for the device's paths, HBA or NIC errors (journal), then the fabric ports of that node (fabric page).", n),
			Where:  whereHost,
			Evidence: []string{fmt.Sprintf("Node await on %s: %.1f ms at %.0f IOPS (node-exporter, device %s)", n, ms, ops, d.await[n]),
				fmt.Sprintf("Array latency (%s): %.1f ms", arr, *d.arrayMs)}}})
	}
	for _, l := range d.luns {
		if d.pathsOn && l.expected > l.paths {
			miss := ""
			if l.missing != "" {
				miss = "; missing target " + l.missing
			}
			lost = append(lost, cand{node: l.node, v: ocpPVVerdict{Case: "ocp-path-lost", Tone: "crit",
				Title:    fmt.Sprintf("Node %s reaches device %s (PV %s) on %d of %d paths", l.node, l.naa, pv, l.paths, l.expected),
				Detail:   "Another path failure takes the PV offline" + miss + ".",
				Fix:      "Find the missing target port or portal (MDS zoning, cable, LIF down); on iSCSI iscsiadm -m session and rescan; for Trident check iscsiSelfHealingInterval is not 0.",
				Where:    whereFabric,
				Evidence: []string{fmt.Sprintf("Paths on %s: %d, peers reach the same targets on %d%s", l.node, l.paths, l.expected, miss)}}})
		}
		if d.pathsOn && d.mpathOn && l.paths >= 2 && !l.mpath {
			nomp = append(nomp, cand{node: l.node, v: ocpPVVerdict{Case: "ocp-no-multipath", Tone: "crit",
				Title:    fmt.Sprintf("Node %s uses device %s (PV %s) without multipath (one sd device of %d)", l.node, l.naa, pv, l.paths),
				Detail:   "A path failure or array port maintenance stops this PV: no dm-multipath device holds it on that node.",
				Fix:      "Apply the vendor multipath MachineConfig (99-workers-multipath-conf, multipathd on, find_multipaths no) to that node's pool; drain and reboot node by node.",
				Where:    whereHost,
				Evidence: []string{fmt.Sprintf("Multipath devices on %s for %s: none, %d sd devices", l.node, l.naa, l.paths)}}})
		}
	}
	for _, n := range slices.Sorted(maps.Keys(d.fenced)) {
		fenced = append(fenced, cand{node: n, v: ocpPVVerdict{Case: "ocp-node-fenced", Tone: "crit",
			Title:    fmt.Sprintf("Node %s holding PV %s is fenced (%s)", n, pv, d.fenced[n]),
			Detail:   "The node lost I/O to the array or was fenced: its pods with SAN PVs are being force-detached and moved, and may hang.",
			Fix:      "Repair the node or its array connectivity; remove the taint only after the workloads moved.",
			Where:    whereHost,
			Evidence: []string{fmt.Sprintf("Taint on %s: %s", n, d.fenced[n])}}})
	}
	for _, n := range slices.Sorted(maps.Keys(d.stale)) {
		stale = append(stale, cand{node: n, v: ocpPVVerdict{Case: "ocp-attach-stale", Tone: "warn",
			Title:    fmt.Sprintf("PV %s is still attached to node %s though none of its pods runs there", pv, n),
			Detail:   "Moving the pod can fail with Multi-Attach until it is detached.",
			Fix:      "Find the VolumeAttachment, check the CSI controller logs; for a dead node use the node.kubernetes.io/out-of-service taint (Trident enableForceDetach); on vSphere remove node VM snapshots.",
			Where:    whereHost,
			Evidence: []string{fmt.Sprintf("Attached to %s since %s, no pod of its claim there", n, d.stale[n])}}})
	}
	var pick *ocpPVVerdict
	// A slow node with a path or multipath fault: that fault is the cause (caseDeps).
	for _, s := range slow {
		for _, set := range [][]cand{lost, nomp, fenced} {
			for _, c := range set {
				if pick == nil && c.node == s.node {
					v := c.v
					v.Title += fmt.Sprintf(", and the PV waits %.1f ms there", s.ms)
					v.Evidence = append(v.Evidence, s.v.Evidence...)
					pick = &v
				}
			}
		}
	}
	all := slices.Concat(slow, fenced, lost, nomp, stale)
	if pick == nil && len(all) > 0 {
		v := all[0].v
		pick = &v
	}
	for _, c := range all {
		lines = append(lines, ObjLine{Tone: c.v.Tone, Text: c.v.Title + ". " + c.v.Detail})
	}
	return pick, lines
}

// ocpWhereText says where the PV's time goes (or the risk lies), per cause.
var ocpWhereText = map[string]string{
	"ocp-node-over-device": "On the OpenShift node or its paths, before the I/O reaches the array",
	"ocp-path-lost":        "In the node's paths to the array: some are gone",
	"ocp-no-multipath":     "On the OpenShift node: its multipath is off for this device",
	"ocp-node-fenced":      "On the OpenShift node: it is fenced",
	"ocp-attach-stale":     "In the attachment of the PV: still on another node",
}

// ocpPVDiagnosis fills the PV page's verdict and problems.
func (s *Server) ocpPVDiagnosis(ctx context.Context, t *topology.Snapshot, r topology.PVRow, p *ObjPage) {
	d := s.loadOCPPV(ctx, t, r, p.Metrics)
	v, lines := ocpPVDiagnose(r.PV, d)
	p.Problems = append(p.Problems, lines...)
	if v != nil {
		vl := []ObjLine{{Text: v.Detail}, {Text: "Where: " + ocpWhereText[v.Case]}}
		for _, e := range v.Evidence {
			vl = append(vl, ObjLine{Tone: "info", Text: e})
		}
		vl = append(vl, ObjLine{Text: "What to check next: " + v.Fix})
		p.Verdict = ObjVerdict{Tone: v.Tone, Title: v.Title, Case: v.Case, Lines: vl}
	}
	switch {
	case !d.nodesOn:
		p.Notes = append(p.Notes, "The cluster's nodes are not read (RBAC get/list nodes): attachments and fenced nodes are not checked.")
	case !d.pathsOn:
		p.Notes = append(p.Notes, "Node paths and node-side latency need the cluster's Thanos (openshift.thanos_url) and node-exporter with udev labels.")
	}
}

// ocpNodeHop is the "OpenShift node" step of the PV's diagnosis: one item
// per node and device, with its paths, multipath and node-side await.
func ocpNodeHop(d ocpPVData, v *ocpPVVerdict) DiagHop {
	h := DiagHop{Key: "ocp-node", Layer: "OpenShift node", Status: "ok"}
	f := func(x float64) *float64 { return &x }
	for _, l := range d.luns {
		it := DiagItem{Name: l.node, Sub: "device " + l.naa, Status: "ok"}
		paths := Check{Label: "Paths", Unit: "count", Now: f(float64(l.paths)), State: "ok"}
		if l.expected > l.paths {
			paths.State, paths.Note = "bad", fmt.Sprintf("peers reach the same targets on %d", l.expected)
			if l.missing != "" {
				paths.Note += "; missing " + l.missing
			}
		}
		mp := Check{Label: "Multipath device", Unit: "count", Now: f(map[bool]float64{true: 1, false: 0}[l.mpath]), State: "ok"}
		if !l.mpath && l.paths >= 2 && d.mpathOn {
			mp.State, mp.Note = "bad", "the LUN runs on one sd device"
		}
		it.Checks = append(it.Checks, paths, mp)
		if ms, ok := d.lat[l.node]; ok && d.await[l.node] == l.naa {
			aw := Check{Label: "Node await", Unit: "ms", Now: f(ms), Warn: ocpNodeAwaitMs / 2, Bad: ocpNodeAwaitMs, State: "ok"}
			switch {
			case ms >= ocpNodeAwaitMs:
				aw.State = "bad"
			case ms >= ocpNodeAwaitMs/2:
				aw.State = "warn"
			}
			if d.arrayMs != nil {
				aw.Note = fmt.Sprintf("the array answers in %.1f ms", *d.arrayMs)
			}
			it.Checks = append(it.Checks, aw, Check{Label: "IOPS", Unit: "iops", Now: f(d.iops[l.node]), State: "ok"})
		}
		if t, ok := d.fenced[l.node]; ok {
			it.Checks = append(it.Checks, Check{Label: "Taint", Unit: "count", Now: f(1), State: "bad", Note: t})
		}
		it.Status = worst(it.Checks)
		h.Items = append(h.Items, it)
	}
	for _, n := range slices.Sorted(maps.Keys(d.stale)) {
		h.Items = append(h.Items, DiagItem{Name: n, Sub: "still attached, no pod of the claim there", Status: "warn",
			Checks: []Check{{Label: "Attached since", Unit: "count", State: "warn", Note: d.stale[n]}}})
	}
	for _, it := range h.Items {
		if it.Status == "bad" || it.Status == "warn" {
			h.Status = "suspect"
		}
	}
	if v != nil {
		h.Status, h.Why = "cause", v.Title
	}
	return h
}

// pvWhyNodes adds the OpenShift node step and its verdict to a PV's "why is
// it slow" (ocp_vast.go pvWhy). It reports whether the node data said anything.
func (s *Server) pvWhyNodes(ctx context.Context, t *topology.Snapshot, pv topology.PVRow, out *PVDiagnosis) bool {
	var ms []ObjMetric
	if pg, err := objPVC(ctx, s, t, url.Values{"cluster": {pv.Cluster}, "pv": {pv.PV}}, 15*time.Minute); err == nil {
		ms = pg.Metrics
	}
	d := s.loadOCPPV(ctx, t, pv, ms)
	if len(d.luns) == 0 && len(d.stale) == 0 && len(d.fenced) == 0 {
		return false
	}
	v, _ := ocpPVDiagnose(pv.PV, d)
	out.Hops = append(out.Hops, ocpNodeHop(d, v))
	switch {
	case v != nil:
		out.Verdict = Verdict{State: "cause", Layer: "ocp-node", Case: v.Case, Title: v.Title, Detail: v.Detail, Next: []string{v.Fix},
			Where: v.Where, WhereText: ocpWhereText[v.Case], Evidence: v.Evidence}
	case d.pathsOn:
		out.Verdict = Verdict{State: "clean", Title: "Not slow or at risk on its nodes",
			Detail: "Its nodes reach the device on every path, under multipath, and wait no longer than the array answers."}
	default:
		return false
	}
	return true
}
