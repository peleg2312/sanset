package topology

// NetApp setup checks from data the topology already has (docs/checks.md):
// FC LIFs not on their home node, and LUN maps whose reporting nodes leave
// out the node the volume is on now (a volume moved to another HA pair
// without adding its nodes: Selective LUN Map then hides every path).
var netappChecks = []Check{
	{ID: "ontap_lif_not_home", Area: "storage", Severity: "warn", needs: "ontap_lifs",
		Title: "NetApp FC LIF not on its home node",
		Why: "An FC LIF serves from its home node and port. Away from home (after a takeover that did not give back, " +
			"or a port moved by hand) the hosts' optimized paths cross the cluster network, and the next failure of that node takes the LIF down with its partner's.",
		Fix: "Give back the node (storage failover giveback) or send the LIF home (network interface revert), then check the hosts' paths.",
		sql: `SELECT cluster || '/' || svm || '/' || name, 'FC LIF ' || name || ' is on ' || node || COALESCE(' ' || port, '') || ', its home is ' || home_node || COALESCE(' ' || home_port, ''),
  'ontap:' || cluster FROM ontap_lifs WHERE COALESCE(node, '') <> '' AND COALESCE(home_node, '') <> '' AND node <> home_node`},
	{ID: "ontap_lunmap_not_owner", Area: "storage", Severity: "crit", needs: "ontap_maps",
		Title: "NetApp LUN map leaves out the node its volume is on",
		Why: "With Selective LUN Map ONTAP answers for a LUN only on its reporting nodes. After a volume move to another HA pair, " +
			"LUN maps that still list the old pair give the hosts only indirect paths, or none once the old pair is gone.",
		Fix: "Add the new nodes to the maps (lun mapping add-reporting-nodes -destination-aggregate, or -local-nodes), rescan the hosts, then remove the old nodes.",
		sql: `SELECT m.cluster || '/' || m.svm || '/' || m.volume,
  count(DISTINCT m.lun) || CASE count(DISTINCT m.lun) WHEN 1 THEN ' LUN' ELSE ' LUNs' END || ' mapped with reporting nodes ' || group_concat(DISTINCT m.node) ||
  ' that leave out ' || v.node || ', where the volume is now', 'ontap:' || m.cluster
FROM ontap_lun_maps m JOIN ontap_volumes v ON v.cluster = m.cluster AND v.svm = m.svm AND v.name = m.volume
WHERE COALESCE(v.node, '') <> '' AND m.node <> '' AND NOT EXISTS (SELECT 1 FROM ontap_lun_maps x
  WHERE x.cluster = m.cluster AND x.svm = m.svm AND x.volume = m.volume AND x.lun = m.lun AND x.igroup = m.igroup AND x.node = v.node)
GROUP BY m.cluster, m.svm, m.volume`},
}

func init() { Checks = append(Checks, netappChecks...) }

// has says a query returns a row (false on an error: the check does not run).
func (w *writer) has(q string) bool {
	if w.err != nil {
		return false
	}
	var one int
	return w.tx.QueryRowContext(w.ctx, q).Scan(&one) == nil
}
