package topology

// OpenShift nodes and the SAN devices of their PVs (docs/openshift.md, "Node
// paths and latency"): how many paths each node has to each device, whether
// multipath holds it, which PVs are attached where, and which nodes are
// fenced. Read by the PV page's diagnosis (internal/api/diagnose_ocp.go) and
// the checks ocp_path_lost, ocp_no_multipath, ocp_attach_stale, ocp_node_fenced.
// The tables are made here (not in the main schema) so an older snapshot
// simply has none: the API reads them as empty.

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ocp"
)

const ocpNodeSchema = `
CREATE TABLE IF NOT EXISTS ocp_node_src (cluster TEXT PRIMARY KEY, paths_read INTEGER NOT NULL, nodes INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS ocp_node_luns (cluster TEXT NOT NULL, node TEXT NOT NULL, naa TEXT NOT NULL, paths INTEGER NOT NULL,
  expected INTEGER NOT NULL, missing TEXT, mpath INTEGER NOT NULL, PRIMARY KEY (cluster, node, naa)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS ocp_node_luns_naa ON ocp_node_luns(naa);
CREATE TABLE IF NOT EXISTS ocp_node_fenced (cluster TEXT NOT NULL, node TEXT NOT NULL, taint TEXT NOT NULL, PRIMARY KEY (cluster, node)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS ocp_node_attached (cluster TEXT NOT NULL, node TEXT NOT NULL, pv TEXT NOT NULL, stale_since TEXT,
  PRIMARY KEY (cluster, node, pv)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS ocp_node_attached_pv ON ocp_node_attached(cluster, pv);
CREATE VIEW IF NOT EXISTS ocp_node_pv AS
SELECT n.cluster, n.node, n.naa, n.paths, n.expected, n.missing, n.mpath, p.name pv, COALESCE(p.claim, '') claim
FROM ocp_node_luns n JOIN ocp_pvs p ON p.cluster = n.cluster AND (
  p.lun_id = (SELECT l.id FROM luns l WHERE l.naa = n.naa)
  OR (p.protocol = 'block' AND p.ontap_volume IN (SELECT o.volume FROM ontap_luns o WHERE 'naa.600a0980' || lower(hex(o.serial)) = n.naa)));
`

// pathTarget is the target end of a udev ID_PATH: the FC target WWPN
// ("pci-...-fc-0x5000...-lun-3" -> "fc 0x5000..."), the iSCSI portal
// ("ip-10.1.2.3:3260-iscsi-iqn...-lun-0" -> "iscsi 10.1.2.3:3260"), else the
// path without its LUN number.
func pathTarget(p string) string {
	if i := strings.Index(p, "-fc-"); i >= 0 {
		t, _, _ := strings.Cut(p[i+4:], "-lun-")
		return "fc " + t
	}
	if rest, ok := strings.CutPrefix(p, "ip-"); ok {
		t, _, _ := strings.Cut(rest, "-iscsi-")
		return "iscsi " + t
	}
	t, _, _ := strings.Cut(p, "-lun-")
	return t
}

// targetSet counts a LUN's paths per target.
func targetSet(paths []string) map[string]int {
	m := map[string]int{}
	for _, p := range paths {
		m[pathTarget(p)]++
	}
	return m
}

func sigOf(m map[string]int) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(m)) {
		b.WriteString(k + "*" + strconv.Itoa(m[k]) + ";")
	}
	return b.String()
}

// covers: a holds every path of b and more.
func covers(a, b map[string]int) bool {
	more := false
	for k, n := range b {
		if a[k] < n {
			return false
		}
	}
	for k, n := range a {
		if n > b[k] {
			more = true
		}
	}
	return more
}

// PathGap is a node's LUN with fewer paths than its peers reach the same targets on.
type PathGap struct {
	Expected int
	Missing  []string // targets ("fc 0x5000...", "iscsi 10.1.2.3:3260") short of their paths
}

// PathGaps compares each node's paths to each LUN with the other nodes of the
// cluster: when at least 2 other nodes reach LUNs through the same targets
// and more (a set that holds this LUN's paths and more), and almost no other
// node has this LUN's smaller set (a port group that small is then not a
// design), the LUN has lost paths. Key: index in luns.
func PathGaps(luns []ocp.NodeLUN) map[int]PathGap {
	type sig struct {
		set   map[string]int
		rows  int
		nodes map[string]bool
	}
	sigs := map[string]*sig{}
	keys := make([]string, len(luns))
	for i, l := range luns {
		m := targetSet(l.Paths)
		k := sigOf(m)
		keys[i] = k
		s := sigs[k]
		if s == nil {
			s = &sig{set: m, nodes: map[string]bool{}}
			sigs[k] = s
		}
		s.rows++
		s.nodes[l.Node] = true
	}
	others := func(s *sig, node string) int {
		n := len(s.nodes)
		if s.nodes[node] {
			n--
		}
		return n
	}
	out := map[int]PathGap{}
	order := slices.Sorted(maps.Keys(sigs))
	for i, l := range luns {
		own := sigs[keys[i]]
		var best *sig
		for _, k := range order {
			t := sigs[k]
			if t == own || t.rows < 3 || others(t, l.Node) < 2 || !covers(t.set, own.set) {
				continue
			}
			if best == nil || t.rows > best.rows {
				best = t
			}
		}
		// Peers with the same small set: the LUN is mapped through fewer ports on purpose.
		if best == nil || others(own, l.Node)*10 >= others(best, l.Node) {
			continue
		}
		g := PathGap{}
		for _, k := range slices.Sorted(maps.Keys(best.set)) {
			g.Expected += best.set[k]
			if best.set[k] > own.set[k] {
				g.Missing = append(g.Missing, k)
			}
		}
		out[i] = g
	}
	return out
}

// buildOCPNodes stores the node rows of every cluster.
func buildOCPNodes(w *writer, clusters []*ocp.Inventory) {
	for _, q := range strings.Split(ocpNodeSchema, ";\n") {
		if q = strings.TrimSpace(q); q != "" {
			w.exec(q)
		}
	}
	for _, inv := range clusters {
		w.exec("INSERT OR REPLACE INTO ocp_node_src(cluster,paths_read,nodes) VALUES(?,?,?)", inv.Cluster, boolInt(inv.NodeLUNsRead), len(inv.Nodes))
		gaps := PathGaps(inv.NodeLUNs)
		for i, l := range inv.NodeLUNs {
			g, exp := gaps[i], len(l.Paths)
			if g.Expected > exp {
				exp = g.Expected
			}
			w.exec("INSERT OR IGNORE INTO ocp_node_luns(cluster,node,naa,paths,expected,missing,mpath) VALUES(?,?,?,?,?,?,?)",
				inv.Cluster, l.Node, l.NAA, len(l.Paths), exp, nullable(strings.Join(g.Missing, ", ")), boolInt(l.MPath))
		}
		byKey := map[string]string{}
		for _, pv := range inv.PVs {
			if pv.Driver != "" && pv.Handle != "" {
				byKey[ocp.AttachKey(pv.Driver, pv.Handle)] = pv.Name
			}
		}
		for _, n := range inv.Nodes {
			if t := ocp.FenceTaint(n.Taints); t != "" {
				w.exec("INSERT OR IGNORE INTO ocp_node_fenced(cluster,node,taint) VALUES(?,?,?)", inv.Cluster, n.Name, t)
			}
			for _, a := range n.Attached {
				pv := byKey[a]
				if pv == "" {
					continue
				}
				var stale any
				if t, ok := inv.StaleAttach[n.Name+"|"+pv]; ok && !t.After(inv.Collected.Add(-ocp.StaleAttachAfter)) {
					stale = t.UTC().Format(time.RFC3339)
				}
				w.exec("INSERT OR IGNORE INTO ocp_node_attached(cluster,node,pv,stale_since) VALUES(?,?,?,?)", inv.Cluster, n.Name, pv, stale)
			}
		}
	}
}

func init() {
	Checks = append(Checks, ocpNodeChecks...) // at the end of the list
}

var ocpNodeChecks = []Check{
	{ID: "ocp_path_lost", Area: "storage", Severity: "crit", needs: "ocp",
		Title: "OpenShift node lost paths to a PV's LUN",
		Why: "The node reaches the PV's LUN on fewer paths than the other nodes reach the same array ports (an FC path down, an iSCSI session " +
			"dropped). It runs on the paths left: the next failure takes the PV offline, and the paths left carry all of its I/O. " +
			"Read hourly from node-exporter (node_disk_info) through the cluster's Thanos; a path gone for less than 15 minutes is not counted.",
		Fix: "Find the missing target port or portal: MDS zoning, the cable, a LIF down. On iSCSI iscsiadm -m session and rescan; " +
			"for Trident check iscsiSelfHealingInterval is not 0. Then multipath -ll on the node.",
		sql: `SELECT cluster || '/' || node || ' ' || pv, 'reaches PV ' || pv || COALESCE(' (claim ' || NULLIF(claim, '') || ')', '') || ', device ' || naa ||
  ', on ' || paths || ' of ' || expected || ' paths' || COALESCE('; missing ' || missing, ''), 'ocp:' || cluster || ' lun:' || naa
FROM ocp_node_pv WHERE expected > paths`},
	{ID: "ocp_no_multipath", Area: "storage", Severity: "crit", needs: "ocp",
		Title: "OpenShift node uses a PV's LUN without multipath",
		Why: "The LUN has several paths on the node but no dm-multipath device holds it (multipathd off, or find_multipaths not 'no' on that " +
			"node's MachineConfigPool): the PV runs on one sd device, with no failover and no load sharing. A path failure or array port " +
			"maintenance stops it. Only counted on clusters where other nodes do have multipath devices.",
		Fix: "Apply the vendor multipath MachineConfig (99-workers-multipath-conf, multipathd enabled, find_multipaths no) to the node's pool; " +
			"drain and reboot node by node.",
		sql: `SELECT cluster || '/' || node || ' ' || pv, 'uses PV ' || pv || COALESCE(' (claim ' || NULLIF(claim, '') || ')', '') || ', device ' || naa ||
  ', through one of its ' || paths || ' sd devices, no multipath device', 'ocp:' || cluster || ' lun:' || naa
FROM ocp_node_pv WHERE paths >= 2 AND mpath = 0 AND cluster IN (SELECT cluster FROM ocp_node_luns WHERE mpath = 1)`},
	{ID: "ocp_attach_stale", Area: "storage", Severity: "warn", needs: "ocp",
		Title: "OpenShift PV still attached to a node none of its pods runs on",
		Why: "The node still lists the PV in volumesAttached (masked and mapped to it) though no pod of its claim runs there, for more " +
			"than 30 minutes: a failed detach or a node that died. Moving the pod can fail with Multi-Attach; on vSphere a VM snapshot of " +
			"the node blocks the detach.",
		Fix: "Find the VolumeAttachment and check the CSI controller logs; for a dead node use the node.kubernetes.io/out-of-service taint " +
			"(Trident enableForceDetach); on vSphere remove the node VM's snapshots.",
		sql: `SELECT cluster || '/' || node || ' ' || pv, 'PV ' || pv || ' attached to ' || node || ' since ' || stale_since || ', no pod of its claim there',
  'ocp:' || cluster FROM ocp_node_attached WHERE stale_since IS NOT NULL`},
	{ID: "ocp_node_fenced", Area: "storage", Severity: "crit", needs: "ocp",
		Title: "OpenShift node fenced with PVs attached",
		Why: "The node carries node.kubernetes.io/out-of-service or a Dell CSM resiliency (podmon) taint: it lost I/O to the array or was " +
			"fenced, and its pods with SAN PVs are being force-detached and moved; they may hang.",
		Fix: "Repair the node or its array connectivity; remove the taint only after the workloads moved.",
		sql: `SELECT f.cluster || '/' || f.node, 'taint ' || f.taint || '; ' || count(a.pv) || ' PVs attached',
  'ocp:' || f.cluster FROM ocp_node_fenced f JOIN ocp_node_attached a ON a.cluster = f.cluster AND a.node = f.node GROUP BY f.cluster, f.node`},
}
