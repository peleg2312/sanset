package ocp

// Node-side view of the PVs' SAN devices, from the node-exporter metrics the
// cluster's own monitoring already keeps (docs/openshift.md, "Node paths and
// latency"). Read through the same Thanos querier as the PVC fullness, with
// the same client (its budget of 1 call at a time):
//
//   - hourly, with the inventory: one instant query for every sd device's
//     udev path and serial (node_disk_info) and every dm-multipath device
//     (node_disk_device_mapper_info), each seen in the last 15 minutes.
//     Saved in the inventory (NodeLUNs): which nodes reach which LUN, on how
//     many paths, through which target ports, and whether multipathd holds it.
//   - every 5 minutes: one instant query for the await and IOPS of the
//     multipath devices doing 20 IOPS or more, stored as
//     sanset_ocp_node_dev_await_ms / sanset_ocp_node_dev_iops{instance, node, naa}.
//
// Site assumptions (check with sanset probe): node-exporter sees /run/udev
// (serial and path labels set), and its instance label is the node name
// (OpenShift's node-exporter ServiceMonitor relabels it so; a "node" label
// wins when present).

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sources"
)

// NodeLatEvery is how often the node-side latency of the PVs' devices is read.
const NodeLatEvery = 5 * time.Minute

// NodeLatMinIOPS: devices doing less are left out of the latency answer
// (an idle device's await says nothing, and the answer stays small).
const NodeLatMinIOPS = 20

// NodeLUN is one SAN device (by NAA) as one node sees it.
type NodeLUN struct {
	Node string `json:"node"`
	NAA  string `json:"naa"`
	// Paths: the udev ID_PATH of each sd device of the LUN on the node
	// ("pci-0000:3b:00.0-fc-0x5000097300a1b005-lun-3",
	// "ip-10.1.2.3:3260-iscsi-iqn...-lun-0"), sorted.
	Paths []string `json:"paths,omitempty"`
	// MPath: a dm-multipath device (DM_UUID mpath-<wwid>) holds the LUN.
	MPath bool `json:"mpath,omitempty"`
}

// nodeDiskMatch adds the source's thanos_selector to a metric selector's matchers.
func nodeDiskMatch(m, selector string) string {
	if selector = strings.Trim(strings.TrimSpace(selector), "{}"); selector != "" {
		return m + "," + selector
	}
	return m
}

// NodePathsQuery: every sd device and every multipath device seen in the
// last 15 minutes (a path that came back within 15 minutes counts as there).
func NodePathsQuery(selector string) string {
	return `max by (instance, node, device, path, serial, wwn) (last_over_time(node_disk_info{` + nodeDiskMatch(`device=~"sd.+"`, selector) + `}[15m]))` +
		` or max by (instance, node, device, uuid) (last_over_time(node_disk_device_mapper_info{` + nodeDiskMatch(`uuid=~"mpath-.+"`, selector) + `}[15m]))`
}

// NodeLatQuery: await (ms) and IOPS of each multipath device doing at least
// NodeLatMinIOPS, over 5 minutes, with the device's DM_UUID; one answer, the
// two told apart by the label m.
func NodeLatQuery(selector string) string {
	dm := nodeDiskMatch(`device=~"dm-.+"`, selector)
	ops := `sum by (instance, node, device) (rate(node_disk_reads_completed_total{` + dm + `}[5m]) + rate(node_disk_writes_completed_total{` + dm + `}[5m]))`
	tm := `sum by (instance, node, device) (rate(node_disk_read_time_seconds_total{` + dm + `}[5m]) + rate(node_disk_write_time_seconds_total{` + dm + `}[5m]))`
	uuid := ` * on (instance, device) group_left (uuid) max by (instance, device, uuid) (node_disk_device_mapper_info{` + nodeDiskMatch(`uuid=~"mpath-.+"`, selector) + `})`
	busy := `(` + ops + ` >= ` + strconv.Itoa(NodeLatMinIOPS) + `)`
	return `label_replace((1000 * ` + tm + ` / ` + busy + `)` + uuid + `, "m", "await", "", "")` +
		` or label_replace(` + busy + uuid + `, "m", "iops", "", "")`
}

// nodeOf is the node name of a node-exporter series: its node label, else
// its instance without the port.
func nodeOf(m map[string]string) string {
	if n := m["node"]; n != "" {
		return n
	}
	in := m["instance"]
	if h, _, ok := strings.Cut(in, ":"); ok && !strings.Contains(in, "]") && strings.Count(in, ":") == 1 {
		return h
	}
	return in
}

// DiskNAA is the NAA of an sd device from node_disk_info's serial
// (ID_SERIAL_SHORT, the page 0x83 id) or wwn (ID_WWN, only when it is the
// full 128-bit id). "" for a local disk or an id SANset cannot read.
func DiskNAA(serial, wwn string) string {
	for _, s := range []string{serial, wwn} {
		s = strings.ToLower(strings.TrimSpace(s))
		if len(s) < 32 || (s[0] != '6' && s[0] != '3' && !strings.HasPrefix(s, "0x6")) {
			continue
		}
		if n := WWIDToNAA(s); n != "" && len(n) == len("naa.")+32 {
			return n
		}
	}
	return ""
}

// mpathNAA is the NAA of a multipath device's DM_UUID ("mpath-3600...").
func mpathNAA(uuid string) string {
	w, ok := strings.CutPrefix(uuid, "mpath-")
	if !ok {
		return ""
	}
	if n := WWIDToNAA(w); len(n) == len("naa.")+32 {
		return n
	}
	return ""
}

// ParseNodePaths turns the paths answer into one NodeLUN per node and NAA, sorted.
func ParseNodePaths(v *promVector) ([]NodeLUN, error) {
	if v.Status != "success" {
		return nil, fmt.Errorf("thanos: %s: %s", cmp.Or(v.ErrorType, v.Status), v.Error)
	}
	type key struct{ node, naa string }
	got := map[key]*NodeLUN{}
	at := func(k key) *NodeLUN {
		if got[k] == nil {
			got[k] = &NodeLUN{Node: k.node, NAA: k.naa}
		}
		return got[k]
	}
	seen := map[[3]string]bool{}
	for _, r := range v.Data.Result {
		m := r.Metric
		node := nodeOf(m)
		if node == "" {
			continue
		}
		if u := m["uuid"]; u != "" {
			if n := mpathNAA(u); n != "" {
				at(key{node, n}).MPath = true
			}
			continue
		}
		n := DiskNAA(m["serial"], m["wwn"])
		if n == "" || !strings.HasPrefix(m["device"], "sd") {
			continue
		}
		p := cmp.Or(m["path"], m["device"])
		if seen[[3]string{node, n, m["device"]}] {
			continue
		}
		seen[[3]string{node, n, m["device"]}] = true
		l := at(key{node, n})
		l.Paths = append(l.Paths, p)
	}
	out := make([]NodeLUN, 0, len(got))
	for _, l := range got {
		if len(l.Paths) == 0 {
			continue // a multipath device with no sd under it (NVMe, a local dm): nothing to count
		}
		sort.Strings(l.Paths)
		out = append(out, *l)
	}
	slices.SortFunc(out, func(a, b NodeLUN) int { return cmp.Or(cmp.Compare(a.Node, b.Node), cmp.Compare(a.NAA, b.NAA)) })
	return out, nil
}

// ReadNodePaths runs the hourly paths query.
func ReadNodePaths(ctx context.Context, h *httpx.Client, selector string) ([]NodeLUN, string, error) {
	var v promVector
	if err := h.GetJSON(ctx, "/api/v1/query?"+url.Values{"query": {NodePathsQuery(selector)}}.Encode(), &v); err != nil {
		return nil, "", fmt.Errorf("thanos node paths: %w", err)
	}
	out, err := ParseNodePaths(&v)
	warn := ""
	if len(v.Warnings) > 0 {
		warn = "Thanos answered partly: " + v.Warnings[0]
	}
	return out, warn, err
}

// ParseNodeLat turns the latency answer into samples, stamped with the
// query's evaluation time.
func ParseNodeLat(v *promVector, cluster string) ([]metrics.Sample, error) {
	if v.Status != "success" {
		return nil, fmt.Errorf("thanos: %s: %s", cmp.Or(v.ErrorType, v.Status), v.Error)
	}
	var out []metrics.Sample
	seen := map[string]bool{}
	for _, r := range v.Data.Result {
		m := r.Metric
		name := map[string]string{"await": "sanset_ocp_node_dev_await_ms", "iops": "sanset_ocp_node_dev_iops"}[m["m"]]
		node, naa := nodeOf(m), mpathNAA(m["uuid"])
		if name == "" || node == "" || naa == "" || seen[name+node+naa] {
			continue
		}
		ts, _ := r.Value[0].(float64)
		s, _ := r.Value[1].(string)
		x, err := strconv.ParseFloat(s, 64)
		if err != nil || ts == 0 || math.IsNaN(x) || math.IsInf(x, 0) {
			continue
		}
		seen[name+node+naa] = true
		out = append(out, metrics.NewSample(name, x, time.Unix(0, int64(ts*1e9)).UTC(), metrics.L("instance", cluster), metrics.L("node", node), metrics.L("naa", naa)))
	}
	return out, nil
}

// ReadNodeLat runs the 5-minute latency query.
func ReadNodeLat(ctx context.Context, h *httpx.Client, cluster, selector string) ([]metrics.Sample, error) {
	var v promVector
	if err := h.GetJSON(ctx, "/api/v1/query?"+url.Values{"query": {NodeLatQuery(selector)}}.Encode(), &v); err != nil {
		return nil, fmt.Errorf("thanos node latency: %w", err)
	}
	return ParseNodeLat(&v, cluster)
}

// AttachKey is a node's volumesAttached name for a CSI PV:
// "kubernetes.io/csi/<driver>^<handle>".
func AttachKey(driver, handle string) string { return "kubernetes.io/csi/" + driver + "^" + handle }

// FenceTaint is the taint of a node that is fenced for storage, "" when none:
// node.kubernetes.io/out-of-service (non-graceful node shutdown) or a Dell
// CSM resiliency (podmon) taint, matched by part of its key.
func FenceTaint(taints []string) string {
	for _, t := range taints {
		k, _, _ := strings.Cut(t, "=")
		k, _, _ = strings.Cut(k, ":")
		lk := strings.ToLower(k)
		if lk == "node.kubernetes.io/out-of-service" || strings.Contains(lk, "podmon") || strings.Contains(lk, "storage.dell.com") {
			return k
		}
	}
	return ""
}

// StaleAttachAfter: a PV attached to a node where none of its pods runs is
// reported once it has been so this long (a pod moving detaches in minutes).
const StaleAttachAfter = 30 * time.Minute

// staleAttach updates inv.StaleAttach: every PV attached to a node where no
// pod of its claim runs, with the time it was first seen so (kept from prev).
// Only when nodes and pods were both read now (fresh); otherwise prev's list
// is carried as it is.
func staleAttach(inv, prev *Inventory, fresh bool) {
	if !fresh || inv.PodsUnread || inv.PodsErr != "" {
		if prev != nil {
			inv.StaleAttach = prev.StaleAttach
		}
		return
	}
	byKey := map[string]*PV{}
	for i := range inv.PVs {
		if p := &inv.PVs[i]; p.Driver != "" && p.Handle != "" && p.Phase == "Bound" {
			byKey[AttachKey(p.Driver, p.Handle)] = p
		}
	}
	out := map[string]time.Time{}
	for _, n := range inv.Nodes {
		for _, a := range n.Attached {
			pv := byKey[a]
			if pv == nil || slices.Contains(pv.Nodes, n.Name) {
				continue
			}
			k := n.Name + "|" + pv.Name
			since := inv.Collected
			if prev != nil {
				if t, ok := prev.StaleAttach[k]; ok && t.Before(since) {
					since = t
				}
			}
			out[k] = since
		}
	}
	if len(out) > 0 {
		inv.StaleAttach = out
	}
}

// nodeDisks fills inv's stale attachments and, with a Thanos URL, its node
// paths (one query). A failed paths read keeps the last read's paths.
func (col *Collector) nodeDisks(ctx context.Context, inv, prev *Inventory) {
	staleAttach(inv, prev, inv.NodesFresh)
	th := col.c.thanos
	if th == nil {
		return
	}
	luns, warn, err := ReadNodePaths(ctx, th, col.c.src.OCP.ThanosSelector)
	if err != nil {
		col.noteNode(err)
		if prev != nil {
			inv.NodeLUNs, inv.NodeLUNsRead = prev.NodeLUNs, prev.NodeLUNsRead
		}
		return
	}
	col.noteNode(nil)
	if warn != "" {
		inv.Problems = append(inv.Problems, "node paths: "+warn)
	}
	inv.NodeLUNs, inv.NodeLUNsRead = luns, true
}

// noteNode logs a node paths or latency failure once when it starts and once when it ends.
func (col *Collector) noteNode(err error) {
	msg := ""
	if err != nil {
		msg = httpx.Why(err)
	}
	switch {
	case msg != "" && msg != col.nodeErr:
		slog.Warn("node paths or latency not read; retried", "cluster", col.c.src.Name, "why", msg, "err", err)
		sources.Problem(config.TypeOCP, col.c.src.Name, "node_paths", msg)
	case msg == "" && col.nodeErr != "":
		slog.Info("node paths and latency read again", "cluster", col.c.src.Name)
	}
	col.nodeErr = msg
}

// probeNodeDisks reads the node paths and latency once (two instant
// queries) and checks the fields the causes need: serial or wwn and path
// on the sd devices (udev seen by node-exporter), multipath devices, and the
// nodes' volumesAttached.
func (c *Client) probeNodeDisks(ctx context.Context, rec *probe.Recorder, inv *Inventory) {
	if inv != nil && len(inv.Nodes) > 0 {
		att := 0
		for _, n := range inv.Nodes {
			att += len(n.Attached)
		}
		rec.R.Note("nodes", fmt.Sprintf("%d nodes, %d volumes attached (status.volumesAttached), %d fenced", len(inv.Nodes), att, countFenced(inv.Nodes)))
	}
	if c.thanos == nil {
		return
	}
	var luns []NodeLUN
	err := rec.Step("node paths (thanos)", func() (n int, err error) {
		luns, _, err = ReadNodePaths(ctx, c.thanos, c.src.OCP.ThanosSelector)
		return len(luns), err
	})
	if err != nil {
		rec.R.Check(probe.Warn, "node paths", "not read: "+httpx.Why(err))
		return
	}
	mp, nodes := 0, map[string]bool{}
	for _, l := range luns {
		nodes[l.Node] = true
		if l.MPath {
			mp++
		}
	}
	if len(luns) == 0 {
		rec.R.Check(probe.Warn, "node paths", "no SAN device in node_disk_info: node-exporter does not see /run/udev (serial and path labels empty), or the nodes have no SAN PVs")
	} else {
		rec.R.Note("node paths", fmt.Sprintf("%d devices on %d nodes, %d under multipath", len(luns), len(nodes), mp))
	}
	var lat []metrics.Sample
	rec.Step("node latency (thanos)", func() (n int, err error) {
		lat, err = ReadNodeLat(ctx, c.thanos, c.src.Name, c.src.OCP.ThanosSelector)
		return len(lat) / 2, err
	})
}

func countFenced(ns []Node) int {
	n := 0
	for _, x := range ns {
		if FenceTaint(x.Taints) != "" {
			n++
		}
	}
	return n
}
