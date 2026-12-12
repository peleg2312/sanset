package topology

// Dell risk checks (docs/checks.md): PowerFlex rebuild or rebalance turned
// off or left unthrottled, a pool past its capacity alert line, an SDS in
// instant maintenance, and SRDF/Metro pairs running on bias with no witness.
// From the extra fields of reads SANset already makes (dell_risk.go,
// dell_extras.go); no source call.

func init() { Checks = append(Checks, dellRiskChecks...) }

// pfPoolName joins a pool row to its system and name.
const pfPoolJoin = `FROM pflex_pool_more m JOIN pflex_pools p ON p.source = m.source AND p.pool_id = m.pool_id`

// pfMaintSDS: SDSs in a maintenance mode, with their type ("" = not sent).
const pfMaintSDS = `WITH s AS (SELECT d.system, d.name, COALESCE(x.name, d.pd_id, '') AS pd, m.maintenance, COALESCE(t.mtype, '') AS mtype
  FROM pflex_sds_more m JOIN pflex_sds d ON d.source = m.source AND d.sds_id = m.sds_id
  LEFT JOIN pflex_sds_mtype t ON t.source = m.source AND t.sds_id = m.sds_id
  LEFT JOIN pflex_pds x ON x.source = d.source AND x.pd_id = d.pd_id
  WHERE m.maintenance LIKE '%maintenance%' AND lower(m.maintenance) != 'nomaintenance')`

var dellRiskChecks = []Check{
	{ID: "pflex_rebuild_disabled", Area: "storage", Severity: "crit", needs: "pflex",
		Title: "PowerFlex pool with rebuild turned off",
		Why: "Rebuild is off on the pool (rebuildEnabled false), often left so after maintenance: when a disk or SDS fails, its data " +
			"stays with one copy until someone turns rebuild back on, and the next failure loses it.",
		Fix: "Turn rebuild back on for the pool (PowerFlex Manager, or scli --set_rebuild_mode --enable_rebuild).",
		sql: `SELECT p.system || '/' || p.name, 'rebuild is turned off on pool ' || p.name || ': a failed disk or SDS is never re-protected', 'pflex:' || p.system
` + pfPoolJoin + ` WHERE m.rebuild_on = 0`},
	{ID: "pflex_rebalance_disabled", Area: "storage", Severity: "warn", needs: "pflex",
		Title: "PowerFlex pool with rebalance turned off",
		Why:   "Rebalance is off on the pool: after a disk or SDS is added or comes back, data is not spread again, so a few disks carry the load and the space.",
		Fix:   "Turn rebalance back on for the pool once the maintenance it was turned off for is over.",
		sql: `SELECT p.system || '/' || p.name, 'rebalance is turned off on pool ' || p.name, 'pflex:' || p.system
` + pfPoolJoin + ` WHERE m.rebalance_on = 0`},
	{ID: "pflex_rebuild_unlimited", Area: "storage", Severity: "warn", needs: "pflex",
		Title: "PowerFlex rebuild or rebalance I/O left unlimited",
		Why: "The pool's rebuild or rebalance I/O priority policy is 'unlimited', a setting Dell uses during upgrades only (KB 000186547): " +
			"the next rebuild or rebalance takes the disks and the SDS network from the VMs.",
		Fix: "Set rebuild to limit concurrent I/O (1 per device) and rebalance to favour application I/O (Dell's defaults).",
		sql: `SELECT p.system || '/' || p.name, trim(CASE WHEN lower(m.rebuild_policy) = 'unlimited' THEN 'rebuild ' ELSE '' END ||
  CASE WHEN lower(m.rebalance_policy) = 'unlimited' THEN CASE WHEN lower(m.rebuild_policy) = 'unlimited' THEN 'and rebalance ' ELSE 'rebalance ' END ELSE '' END) ||
  ' I/O priority policy unlimited on pool ' || p.name, 'pflex:' || p.system
` + pfPoolJoin + ` WHERE lower(m.rebuild_policy) = 'unlimited' OR lower(m.rebalance_policy) = 'unlimited'`},
	{ID: "pflex_pool_critical", Area: "storage", Severity: "crit", needs: "pflex",
		Title: "PowerFlex pool past its critical capacity line",
		Why: "Past the pool's critical capacity threshold (default 90%) PowerFlex stops rebalancing, and thin volumes allocate at write time: " +
			"one device can fill and I/O to the pool stops (Dell KB 000025301).",
		Fix: "Free space (old snapshots, unused volumes), move volumes to another pool, or add devices. Do not just raise the threshold.",
		sql: `SELECT p.system || '/' || p.name, 'pool ' || p.name || COALESCE(' ' || printf('%.0f', m.used_pct) || '% used', '') ||
  ', critical line ' || COALESCE(m.cap_crit, 90) || '%' || CASE WHEN m.cap_state != '' THEN ' (PowerFlex: ' || m.cap_state || ')' ELSE '' END, 'pflex:' || p.system
` + pfPoolJoin + ` WHERE m.used_pct >= COALESCE(m.cap_crit, 90) OR lower(m.cap_state) LIKE '%critical%' OR lower(m.cap_state) = 'full'`},
	{ID: "pflex_pool_high", Area: "storage", Severity: "warn", needs: "pflex",
		Title: "PowerFlex pool past its high capacity line",
		Why:   "The pool is past its high capacity threshold (default 80%): the critical line, where rebalancing stops, is next.",
		Fix:   "Plan space now: free snapshots and unused volumes, move volumes, or add devices.",
		sql: `SELECT p.system || '/' || p.name, 'pool ' || p.name || COALESCE(' ' || printf('%.0f', m.used_pct) || '% used', '') ||
  ', high line ' || COALESCE(m.cap_high, 80) || '%', 'pflex:' || p.system
` + pfPoolJoin + ` WHERE NOT (m.used_pct >= COALESCE(m.cap_crit, 90) OR lower(m.cap_state) LIKE '%critical%' OR lower(m.cap_state) = 'full')
  AND (m.used_pct >= COALESCE(m.cap_high, 80) OR lower(m.cap_state) = 'high')`},
	{ID: "pflex_sds_instant_maint", Area: "storage", Severity: "crit", needs: "pflexsds",
		Title: "PowerFlex SDS in instant maintenance",
		Why: "An SDS in Instant Maintenance Mode leaves the data it holds with one copy until it is back: another SDS of its protection domain " +
			"going down makes data unavailable. Dell keeps instant maintenance to short windows (about 30 minutes).",
		Fix: "Finish the work and take the SDS out of maintenance; use Protected Maintenance Mode for longer work. Take no other SDS of the domain down meanwhile.",
		sql: pfMaintSDS + `
SELECT system || '/' || name, 'SDS ' || name || ' (' || pd || ') ' || maintenance || CASE WHEN mtype != '' THEN ', ' || mtype ELSE ', maintenance type not reported' END ||
  ': its data has one copy', 'pflex:' || system
FROM s WHERE lower(maintenance) NOT LIKE '%abort%' AND lower(mtype) NOT LIKE '%protected%'`},
	{ID: "pflex_sds_maint", Area: "storage", Severity: "info", needs: "pflexsds",
		Title: "PowerFlex SDS in protected maintenance, or maintenance aborted",
		Why: "Protected maintenance keeps two copies, but the SDS still serves no I/O and its entry moved data; an aborted maintenance " +
			"(the system stopped it) needs a look before the next one.",
		Fix: "Take the SDS out of maintenance when the work is done; after an abort, check the system's events before trying again.",
		sql: pfMaintSDS + `
SELECT system || '/' || name, 'SDS ' || name || ' (' || pd || ') ' || maintenance || CASE WHEN mtype != '' THEN ', ' || mtype ELSE '' END, 'pflex:' || system
FROM s WHERE lower(maintenance) LIKE '%abort%' OR lower(mtype) LIKE '%protected%'`},
	{ID: "pmax_metro_witness_lost", Area: "storage", Severity: "crit",
		Title: "SRDF/Metro group lost its witness",
		Why: "The Metro pairs run on bias although a witness was set up: if the bias (R1) array fails now, the other array makes its devices " +
			"Not Ready too and every host loses them, though ESXi sees paths to both arrays.",
		Fix: "Restore the array or virtual witness (vWitness) connectivity and check the witness RDF groups until the pairs are ActiveActive again.",
		sql: `SELECT array || ' ' || sg || ' RDF ' || rdf_group, 'storage group ' || sg || ' on RDF group ' || rdf_group || ' (with ' || remote_array || ') is ' ||
  state || ': the witness is not protecting it', 'array:' || array
FROM pmax_metro WHERE risk = 'witness-lost'`},
	{ID: "pmax_metro_bias", Area: "storage", Severity: "warn",
		Title: "SRDF/Metro on bias, no witness",
		Why: "The Metro pairs run on bias with no witness: if the bias (R1) array fails, the other array makes its devices Not Ready too and " +
			"every host using them loses its disks.",
		Fix: "Configure an array witness or a virtual witness (vWitness) for the Metro groups; keep bias-only for non-production.",
		sql: `SELECT array || ' ' || sg || ' RDF ' || rdf_group, 'storage group ' || sg || ' on RDF group ' || rdf_group || ' (with ' || remote_array || ') is ' ||
  state || ', no witness', 'array:' || array
FROM pmax_metro WHERE risk = 'bias'`},
}
