package topology

import "strings"

// Array-side setup checks for PowerMax masking and PowerFlex layout, from
// what the hourly inventories already hold (no new call). Registered by
// init, like the multipath and port-monitor checks.

func init() { Checks = append(Checks, dellChecks...) }

// pfMajor is a PowerFlex version cut to its release ("R3_6.700.0" -> "R3_6").
const pfMajor = `substr(%s, 1, CASE WHEN instr(%s, '.') > 0 THEN instr(%s, '.') - 1 ELSE length(%s) END)`

var dellChecks = []Check{
	{ID: "pmax_pg_one_director", Area: "storage", Severity: "warn", needs: "pmaxmask",
		Title: "Port group on one PowerMax director",
		Why: "Every port of the port group is on the same director: a director fault, or its replacement, takes away every path of the hosts masked " +
			"through it, whatever the zoning.",
		Fix: "Add ports of a second director (on the other engine where there is one) to the port group, and zone them.",
		sql: `SELECT g.array || ' ' || g.pg, 'port group ' || g.pg || ': ' || count(*) || ' port' || CASE count(*) WHEN 1 THEN '' ELSE 's' END ||
  ', all on director ' || min(substr(g.port, 1, instr(g.port || ':', ':') - 1)), 'array:' || g.array
FROM pmax_pg_ports g WHERE EXISTS (SELECT 1 FROM pmax_mviews v WHERE v.array = g.array AND v.pg = g.pg)
GROUP BY g.array, g.pg HAVING count(DISTINCT substr(g.port, 1, instr(g.port || ':', ':') - 1)) = 1`},
	{ID: "pmax_pg_one_fabric", Area: "storage", Severity: "warn", needs: "pmaxmask",
		Title: "Port group on one fabric",
		Why:   "All ports of the port group log in to the same fabric: losing that fabric, or a switch upgrade on it, cuts every host masked through it off its devices.",
		Fix:   "Put ports cabled to the other fabric in the port group (half on each fabric).",
		sql: `SELECT g.array || ' ' || g.pg, 'port group ' || g.pg || ': ' || count(*) || ' ports, all logged in on fabric ' || min(h.fabric), 'array:' || g.array
FROM pmax_pg_ports g JOIN wwpn_hop h ON h.wwpn = g.wwpn
WHERE EXISTS (SELECT 1 FROM pmax_mviews v WHERE v.array = g.array AND v.pg = g.pg)
GROUP BY g.array, g.pg HAVING count(DISTINCT h.fabric) = 1 AND count(*) >= 2
  AND count(*) = (SELECT count(*) FROM pmax_pg_ports x WHERE x.array = g.array AND x.pg = g.pg)`},
	{ID: "pmax_ig_clusters", Area: "storage", Severity: "warn", needs: "pmaxmask",
		Title: "Initiator group mixes ESXi clusters",
		Why: "One initiator group (or host group) holds HBAs of hosts in different ESXi clusters: every device masked to it is seen by both clusters, " +
			"so a datastore can be formatted or resignatured from the wrong side.",
		Fix: "One initiator group per ESXi host, one host group per cluster; move the stray hosts to their own cluster's group.",
		sql: `SELECT i.array || ' ' || i.ig, 'initiator group ' || i.ig || ' holds HBAs of hosts in ' || count(DISTINCT c.name || '/' || h.cluster) || ' ESXi clusters: ' ||
  group_concat(DISTINCT h.cluster), 'array:' || i.array
FROM pmax_ig_wwpns i JOIN hbas b ON b.wwpn = i.wwpn JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE COALESCE(h.cluster, '') != ''
GROUP BY i.array, i.ig HAVING count(DISTINCT c.name || '/' || h.cluster) > 1`},
	{ID: "pmax_host_split_igs", Area: "storage", Severity: "warn", needs: "pmaxmask",
		Title: "Host's HBAs split over initiator groups",
		Why: "The host's HBAs are in different initiator groups and no one group holds them all: devices masked to one of them reach the host " +
			"over some HBAs only (one fabric, fewer paths), which is not visible on the host until a path fails.",
		Fix: "Put all of the host's HBAs in its one initiator group.",
		sql: `WITH hw AS (SELECT DISTINCT i.array, b.host_id, b.wwpn FROM pmax_ig_wwpns i JOIN hbas b ON b.wwpn = i.wwpn),
n AS (SELECT array, host_id, count(*) k FROM hw GROUP BY array, host_id HAVING count(*) > 1),
g AS (SELECT i.array, i.ig, b.host_id, count(DISTINCT b.wwpn) cnt FROM pmax_ig_wwpns i JOIN hbas b ON b.wwpn = i.wwpn GROUP BY i.array, i.ig, b.host_id),
best AS (SELECT n.array, n.host_id, n.k, max(g.cnt) m, group_concat(g.ig, ', ') igs FROM n JOIN g ON g.array = n.array AND g.host_id = n.host_id GROUP BY n.array, n.host_id)
SELECT c.name || '/' || h.name || ' ' || best.array, 'its ' || best.k || ' HBAs are split over initiator groups ' || best.igs || ': no one group holds them all',
  'host:' || c.name || '/' || h.name || ' array:' || best.array
FROM best JOIN hosts h ON h.id = best.host_id JOIN vcenters c ON c.id = h.vc_id WHERE best.m < best.k`},
	{ID: "pmax_sg_several_pgs", Area: "storage", Severity: "info", needs: "pmaxmask",
		Title: "Storage group in masking views with different port groups",
		Why: "The same devices are masked through different port groups: hosts of one view use other array ports than the others, so load and " +
			"redundancy differ per host and a port change must be made in several places.",
		Fix: "Use one port group per storage group where the hosts are alike; keep it only where it is on purpose (a separate replication or backup host).",
		sql: `SELECT array || ' ' || sg, 'in ' || count(*) || ' masking views with ' || count(DISTINCT pg) || ' port groups: ' || group_concat(DISTINCT pg), 'array:' || array
FROM pmax_mviews GROUP BY array, sg HAVING count(DISTINCT pg) > 1`},
	{ID: "pmax_sg_mixed_srdf", Area: "storage", Severity: "warn",
		Title: "Storage group with mixed SRDF modes",
		Why: "The group's devices replicate on RDF groups in different modes (synchronous and asynchronous, or Metro): a failover or a consistency " +
			"operation on the group does not treat them alike, and the far copy is not consistent as a whole.",
		Fix: "Replicate the whole storage group in one mode (one RDF group, or groups of the same mode).",
		sql: `SELECT array || ' ' || sg, 'SRDF modes ' || group_concat(DISTINCT mode) || ' (RDF groups ' || group_concat(rdf_group) || ')', 'array:' || array
FROM pmax_sg_rdf GROUP BY array, sg HAVING count(DISTINCT lower(mode)) > 1`},
	{ID: "pflex_pd_no_fault_sets", Area: "storage", Severity: "info", needs: "pflexsds",
		Title: "PowerFlex protection domain without fault sets",
		Why: "No SDS of the domain is in a fault set, so PowerFlex may keep both copies of a block on SDSs in the same rack or chassis: " +
			"losing that rack's power or switch loses data.",
		Fix: "Where SDSs share a rack, chassis or power feed, define fault sets (at least three) when the domain is next rebuilt or extended.",
		sql: `SELECT d.system || '/' || COALESCE(p.name, d.pd_id, ''), count(*) || ' SDSs, none in a fault set', 'pflex:' || d.system
FROM pflex_sds d LEFT JOIN pflex_pds p ON p.source = d.source AND p.pd_id = d.pd_id
GROUP BY d.source, d.pd_id HAVING max(COALESCE(d.fault_set, '')) = '' AND count(*) >= 3`},
	{ID: "pflex_spare_below_sds", Area: "storage", Severity: "crit", needs: "pflexsds",
		Title: "PowerFlex spare capacity below the largest SDS",
		Why:   "The pool's spare is smaller than what its largest SDS holds in it: if that SDS fails, the rebuild runs out of room and part of the data stays with one copy.",
		Fix:   "Raise the pool's spare percentage to at least the largest SDS's share (plus a margin), or add capacity so the SDSs are even.",
		sql: `WITH big AS (SELECT source, pool_id, max(bytes) b FROM pflex_sds_pools WHERE bytes > 0 GROUP BY source, pool_id)
SELECT p.system || '/' || p.name, 'spare ' || p.spare_pct || '% of raw = ' || printf('%.1f', p.raw_bytes * p.spare_pct / 100.0 / 1099511627776.0) ||
  ' TiB, below the largest SDS in it (' || printf('%.1f', big.b / 1099511627776.0) || ' TiB)', 'pflex:' || p.system
FROM pflex_pools p JOIN big ON big.source = p.source AND big.pool_id = p.pool_id
WHERE p.health_read = 1 AND p.raw_bytes > 0 AND p.spare_pct > 0 AND p.raw_bytes * p.spare_pct / 100 < big.b`},
	{ID: "pflex_mixed_versions", Area: "storage", Severity: "info", needs: "pflexsds",
		Title: "PowerFlex SDCs or MDMs on mixed releases",
		Why: "SDCs (or MDMs) of one system run different releases, or the SDCs run another release than the MDM cluster: left over from an " +
			"unfinished upgrade. Dell supports mixed releases only during an upgrade.",
		Fix: "Finish the upgrade: bring every SDC and MDM to the system's release.",
		sql: `WITH s AS (SELECT system, ` + pfMajorSDC + ` AS maj, count(*) n FROM pflex_sdcs WHERE COALESCE(version, '') != '' GROUP BY system, maj),
g AS (SELECT system, count(*) k, group_concat(maj || ' (' || n || ')', ', ') txt, max(maj) one FROM s GROUP BY system),
m AS (SELECT system, versions, ` + pfMajorMDM + ` AS maj FROM pflex_mdm WHERE versions != '')
SELECT g.system, 'SDC releases ' || g.txt || COALESCE('; MDM ' || m.versions, ''), 'pflex:' || g.system
FROM g LEFT JOIN m ON m.system = g.system
WHERE g.k > 1 OR instr(COALESCE(m.versions, ''), ',') > 0 OR (m.maj IS NOT NULL AND g.k = 1 AND m.maj != g.one)
UNION ALL
SELECT m.system, 'MDM versions ' || m.versions, 'pflex:' || m.system FROM m WHERE instr(m.versions, ',') > 0 AND m.system NOT IN (SELECT system FROM g)`},
}

// The release of an SDC's version and of the MDM cluster's (first) version.
var (
	pfMajorSDC = strings.ReplaceAll(pfMajor, "%s", "version")
	pfMajorMDM = strings.ReplaceAll(pfMajor, "%s", "versions")
)
