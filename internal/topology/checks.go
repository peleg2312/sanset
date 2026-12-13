package topology

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// SAN health checks: best-practice rules run against every topology build,
// like DII's global policies, NDFC's host path redundancy check and SANnav's
// zone inventory. Each finding is stored with the time it was first seen,
// carried forward from build to build, so the page can say how long a
// problem has been there. Ignoring a finding (a host that is single-HBA on
// purpose) is a setting, applied when the API reads the findings.

// Check is one rule.
type Check struct {
	ID       string
	Area     string // hosts, zoning, vmware, ucs, storage
	Title    string // what a finding means, short
	Severity string // crit, warn, info
	Why      string // why it matters
	Fix      string // what to do
	// sql returns (object, detail, refs) rows; refs is space-separated change refs.
	// needs: "fabric" (switches polled), "zones" (some zoneset read), "two" (both fabrics polled), "ucs", "pmax",
	// "ocp" (an OpenShift cluster read), "pflex" (a PowerFlex system read).
	sql   string
	needs string
	// run, when set, finds the rows in Go instead of sql (same row shape).
	run func(w *writer, at string) [][3]string
}

// Checks lists every rule in display order.
var Checks = []Check{
	{ID: "host_one_fabric", Area: "hosts", Severity: "crit", needs: "two",
		Title: "Host reaches one fabric only",
		Why:   "Every HBA that is logged in is on the same fabric: losing that fabric, or rebooting one of its switches, cuts the host off its storage.",
		Fix:   "Bring the other fabric's HBA back: check its cable, the switch port and the UCS vHBA.",
		sql: `SELECT c.name || '/' || h.name, 'logged in on fabric ' || min(w.fabric) || ' only (' || count(*) || ' HBA' || CASE count(*) WHEN 1 THEN '' ELSE 's' END || ')',
  'host:' || c.name || '/' || h.name
FROM hbas b JOIN wwpn_hop w ON w.wwpn = b.wwpn JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE NOT EXISTS (SELECT 1 FROM hba_login_unknown u JOIN hbas x ON x.wwpn = u.wwpn WHERE x.host_id = h.id)
  AND h.id NOT IN (SELECT host_id FROM host_down)
  AND b.wwpn NOT IN (SELECT wwpn FROM hba_targets_down)
GROUP BY h.id HAVING count(DISTINCT w.fabric) = 1`},
	{ID: "host_fabrics_one_switch", Area: "hosts", Severity: "warn", needs: "two",
		Title: "Host's two fabrics run through one switch",
		Why: "The host's HBAs are on fabric A and fabric B, but both fabrics are VSANs of the same MDS switch: " +
			"rebooting, upgrading or losing that one switch cuts the host off its storage, although it looks redundant.",
		Fix: "Cable the second HBA (or the FI's SAN uplink) to a switch of the other fabric, or accept the risk and plan that switch's windows with the host's VMs moved off.",
		sql: `SELECT c.name || '/' || h.name, 'fabrics ' || group_concat(DISTINCT w.fabric) || ' both on switch ' || min(w.switch),
  'host:' || c.name || '/' || h.name || ' switch:' || min(w.switch)
FROM hbas b JOIN wwpn_hop w ON w.wwpn = b.wwpn JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE w.fabric != '' AND b.wwpn NOT IN (SELECT wwpn FROM hba_targets_down)
GROUP BY h.id HAVING count(DISTINCT w.fabric) >= 2 AND count(DISTINCT w.switch) = 1`},
	{ID: "switch_two_fabrics", Area: "zoning", Severity: "info", needs: "fabric",
		Title: "Switch carries both fabrics as VSANs",
		Why: "One MDS switch has fabric A in one VSAN and fabric B in another. SANset keeps the fabrics apart per VSAN, " +
			"but the switch itself is shared: a reboot, upgrade or power loss takes both fabrics on it.",
		Fix: "Nothing to change if this is by design. Check each VSAN's fabric is right; set mds.vsan_fabrics on the switch if one was guessed wrong.",
		sql: `SELECT i.object, i.detail, 'switch:' || i.object FROM issues i WHERE i.kind = 'switch_two_fabrics'`},
	{ID: "host_single_hba", Area: "hosts", Severity: "crit",
		Title: "Host has fewer than two HBAs",
		Why:   "With one HBA there is a single path: any fault on it, its cable or its switch port takes the storage away.",
		Fix:   "Add a second HBA (a vHBA on the other fabric interconnect for UCS blades).",
		sql: `SELECT c.name || '/' || h.name, CASE count(b.wwpn) WHEN 0 THEN 'no HBA in the vCenter export' ELSE 'one HBA: ' || min(b.wwpn) END,
  'host:' || c.name || '/' || h.name
FROM hosts h JOIN vcenters c ON c.id = h.vc_id LEFT JOIN hbas b ON b.host_id = h.id
WHERE h.lun_count > 0
  -- a host that takes only PowerFlex volumes (SDC over IP) has no FC path to count
  AND EXISTS (SELECT 1 FROM host_luns x WHERE x.host_id = h.id AND NOT (
    EXISTS (SELECT 1 FROM pflex_volumes f WHERE f.lun_id = x.lun_id) AND NOT EXISTS (SELECT 1 FROM pmax_volumes m WHERE m.lun_id = x.lun_id)))
GROUP BY h.id HAVING count(b.wwpn) < 2`},
	{ID: "hba_two_hosts", Area: "hosts", Severity: "warn",
		Title: "One HBA listed by two hosts",
		Why: "Two ESXi hosts report the same WWPN: a host moved to another vCenter and still left in the old one, or a cloned or reused WWPN. " +
			"SANset links the HBA's switch port and zones to one of them only.",
		Fix: "Remove the stale host from the old vCenter, or give one of the hosts a new WWPN.",
		sql: `SELECT b.wwpn, 'listed by ' || group_concat(c.name || '/' || h.name, ', '),
  'wwpn:' || b.wwpn || ' ' || group_concat('host:' || c.name || '/' || h.name, ' ')
FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
GROUP BY b.wwpn HAVING count(*) > 1`},
	{ID: "hba_not_logged_in", Area: "hosts", Severity: "crit", needs: "fabric",
		Title: "HBA logged in to no switch",
		Why:   "The host lists this HBA but no polled switch sees it log in: the path is down, or the HBA is cabled to a switch SANset does not poll.",
		Fix:   "Check the HBA link, the switch port and the cable; add the switch to SANset if it is not polled.",
		sql: `SELECT i.vc || '/' || i.object || ' ' || substr(i.detail, 5, 23), i.detail, 'host:' || i.vc || '/' || i.object
FROM issues i WHERE i.kind = 'hba_not_logged_in'`},
	{ID: "hba_login_unknown", Area: "hosts", Severity: "info", needs: "fabric",
		Title: "HBA login not known (switch unread)",
		Why:   "The HBA logs in to no switch SANset read, but a configured switch has not been read yet (or only one fabric is polled): it may be logged in there. Not counted as down.",
		Fix:   "See why the switch is not read in Settings > Sources (or add the other fabric's switches).",
		sql: `SELECT i.vc || '/' || i.object || ' ' || substr(i.detail, 5, 23), i.detail, 'host:' || i.vc || '/' || i.object
FROM issues i WHERE i.kind = 'hba_login_unknown'`},
	{ID: "hba_not_zoned", Area: "zoning", Severity: "warn", needs: "zones",
		Title: "HBA in no active zone",
		Why:   "The HBA is logged in but zoned to nothing, so it carries no I/O: the host has one path fewer than it looks.",
		Fix:   "Zone it to the array ports its partner HBA on the other fabric uses, or remove it from the host.",
		sql: `SELECT i.vc || '/' || i.object || ' ' || substr(i.detail, 5, 23), i.detail, 'host:' || i.vc || '/' || i.object
FROM issues i WHERE i.kind = 'hba_not_zoned'`},
	{ID: "hba_one_target", Area: "zoning", Severity: "warn", needs: "zones",
		Title: "HBA zoned to a single array port",
		Why:   "Each HBA should reach at least two array ports, on different directors, so an array port or director fault leaves a path on the same fabric.",
		Fix:   "Add a second front-end port (another director) to the HBA's zone.",
		sql: `SELECT c.name || '/' || h.name || ' ' || b.wwpn, 'HBA ' || b.wwpn || ' reaches only ' || min(m2.wwpn),
  'host:' || c.name || '/' || h.name || ' wwpn:' || b.wwpn
FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
JOIN zone_members m ON m.wwpn = b.wwpn JOIN zone_members m2 ON m2.zone_id = m.zone_id AND m2.wwpn NOT IN (SELECT wwpn FROM initiators)
GROUP BY b.wwpn, h.id HAVING count(DISTINCT m2.wwpn) = 1`},
	{ID: "hba_one_director", Area: "zoning", Severity: "warn", needs: "zones",
		Title: "HBA zoned to several array ports on one director or node",
		Why: "Two or four ports are zoned, but all on one PowerMax director or one NetApp node: a director fault, or a node reboot, still takes every path " +
			"of this HBA to that array.",
		Fix: "Zone the HBA to ports on two directors (PowerMax) or on both nodes of the HA pair (NetApp LIFs).",
		sql: `SELECT c.name || '/' || h.name || ' ' || b.wwpn, 'HBA ' || b.wwpn || ' reaches ' || count(DISTINCT t.wwpn) || ' ports of ' || t.sys || ', all on ' || min(t.grp),
  'host:' || c.name || '/' || h.name || ' wwpn:' || b.wwpn
FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
JOIN zone_members m ON m.wwpn = b.wwpn JOIN zone_members m2 ON m2.zone_id = m.zone_id AND m2.wwpn != b.wwpn
JOIN (SELECT wwpn, array AS sys, array || ' ' || CASE WHEN instr(port, ':') > 0 THEN substr(port, 1, instr(port, ':') - 1) ELSE port END AS grp FROM pmax_ports
  UNION ALL SELECT wwpn, cluster, cluster || ' node ' || home_node FROM ontap_lifs WHERE COALESCE(home_node, '') != '') t ON t.wwpn = m2.wwpn
GROUP BY b.wwpn, h.id, t.sys HAVING count(DISTINCT t.wwpn) > 1 AND count(DISTINCT t.grp) = 1`},
	{ID: "zoned_no_devices", Area: "zoning", Severity: "info", needs: "pmax",
		Title: "Host zoned to an array it uses no LUN from",
		Why:   "A zone to an array the host takes nothing from is left over from a migration or a decommission: it costs logins on the array port and confuses the next change.",
		Fix:   "Check with the owner, then remove the host's zones to that array.",
		sql: `WITH zoned AS (SELECT DISTINCT b.host_id, pp.array FROM hbas b JOIN zone_members m ON m.wwpn = b.wwpn
    JOIN zone_members m2 ON m2.zone_id = m.zone_id JOIN pmax_ports pp ON pp.wwpn = m2.wwpn),
  seen AS (SELECT DISTINCT x.host_id, v.array FROM host_luns x JOIN pmax_volumes v ON v.lun_id = x.lun_id)
SELECT c.name || '/' || h.name || ' ' || z.array, 'zoned to array ' || z.array || ' but sees none of its LUNs',
  'host:' || c.name || '/' || h.name || ' array:' || z.array
FROM zoned z JOIN hosts h ON h.id = z.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE NOT EXISTS (SELECT 1 FROM seen s WHERE s.host_id = z.host_id AND s.array = z.array)`},
	{ID: "zone_multi_initiator", Area: "zoning", Severity: "info", needs: "zones",
		Title: "Zone with more than one host HBA",
		Why:   "Single-initiator zoning keeps one host's resets and fabric events away from the others in the zone (unless it is a peer zone).",
		Fix:   "Split it into one zone per host HBA, or turn it into a peer zone.",
		sql: `SELECT CASE z.site WHEN '' THEN '' ELSE z.site || '/' END || z.fabric || '/' || z.name, count(*) || ' host HBAs in one zone (VSAN ' || COALESCE(z.vsan, 0) || ')', 'fabric:' || CASE z.site WHEN '' THEN '' ELSE z.site || '/' END || z.fabric
FROM zones z JOIN zone_members m ON m.zone_id = z.id JOIN hbas b ON b.wwpn = m.wwpn
WHERE NOT EXISTS (SELECT 1 FROM zone_smart s WHERE s.site = z.site AND s.fabric = z.fabric AND s.vsan = z.vsan AND s.enabled = 1)
GROUP BY z.id HAVING count(DISTINCT m.wwpn) > 1`},
	{ID: "zone_no_target", Area: "zoning", Severity: "warn", needs: "zones",
		Title: "Zone with no array port",
		Why:   "A zone with only host HBAs (or one member) carries no storage I/O: it is left over, or its target was removed.",
		Fix:   "Remove the zone, or add the array port it was meant for.",
		sql: `SELECT CASE z.site WHEN '' THEN '' ELSE z.site || '/' END || z.fabric || '/' || z.name, count(*) || ' member' || CASE count(*) WHEN 1 THEN '' ELSE 's' END || ', none of them an array port', 'fabric:' || CASE z.site WHEN '' THEN '' ELSE z.site || '/' END || z.fabric
FROM zones z JOIN zone_members m ON m.zone_id = z.id
GROUP BY z.id HAVING count(*) = 1 OR sum(m.wwpn IN (SELECT wwpn FROM initiators)) = count(*)`},
	{ID: "zone_member_offline", Area: "zoning", Severity: "warn", needs: "fabric",
		Title: "Zone member logged in nowhere",
		Why:   "An active zone names a WWPN no polled switch sees: a dead entry from a replaced HBA or array port, or a device that is down.",
		Fix:   "Remove the member if its device is gone; otherwise bring the device back.",
		sql: `SELECT CASE z.site WHEN '' THEN '' ELSE z.site || '/' END || z.fabric || '/' || z.name, count(*) || ' of the zone''s members logged in nowhere: ' || group_concat(m.wwpn, ', '), 'fabric:' || CASE z.site WHEN '' THEN '' ELSE z.site || '/' END || z.fabric
FROM zones z JOIN zone_members m ON m.zone_id = z.id
WHERE NOT EXISTS (SELECT 1 FROM fabric_logins l WHERE l.wwpn = m.wwpn)
GROUP BY z.id`},
	{ID: "zone_vsan_mismatch", Area: "zoning", Severity: "warn", needs: "zones",
		Title: "Zone member logged in on another VSAN",
		Why:   "A zone only joins members of its own VSAN (IVR zones: the VSAN given per member). A member logged in on another VSAN is not zoned by it: SANset does not count that zone as a path.",
		Fix:   "Zone the member in the VSAN its port is in (or move the port to the zone's VSAN), or add an IVR zone; remove the entry if it is left over.",
		sql:   `SELECT i.object, i.detail, '' FROM issues i WHERE i.kind = 'zone_vsan_mismatch'`},
	{ID: "array_port_fan_in", Area: "zoning", Severity: "info", needs: "zones",
		Title: "Array port zoned with more than 64 host HBAs",
		Why:   "A front-end port shared by many initiators queues their I/O behind each other; one busy host slows the rest (fan-in).",
		Fix:   "Spread new hosts over less used ports; move some zones to another port pair.",
		sql: `SELECT m2.wwpn, count(DISTINCT m.wwpn) || ' host HBAs zoned to it' || COALESCE(' (' || (SELECT pp.array || ' ' || pp.port FROM pmax_ports pp WHERE pp.wwpn = m2.wwpn LIMIT 1) || ')', ''),
  'wwpn:' || m2.wwpn || COALESCE(' array:' || (SELECT pp.array FROM pmax_ports pp WHERE pp.wwpn = m2.wwpn LIMIT 1), '')
FROM zone_members m2 JOIN zone_members m ON m.zone_id = m2.zone_id AND m.wwpn IN (SELECT wwpn FROM hbas)
WHERE m2.wwpn NOT IN (SELECT wwpn FROM initiators)
GROUP BY m2.wwpn HAVING count(DISTINCT m.wwpn) > 64`},
	{ID: "wwpn_two_fabrics", Area: "zoning", Severity: "warn", needs: "two",
		Title: "One WWPN logged in on both fabrics",
		Why: "A WWPN must be unique. Seen on both fabrics, it is a WWPN pool shared by both UCS fabric interconnects, a cloned virtual WWPN, " +
			"or one array port cabled into both fabrics. SANset follows only one of the logins, so fabric and impact answers for it may name the wrong fabric.",
		Fix: "Give each fabric its own WWPN pool (or vHBA template), or move the array port's cable to its own fabric.",
		sql: `SELECT l.wwpn, 'logged in on ' || group_concat(l.fabric || ' ' || l.switch || ' ' || l.port, ', ') ||
  COALESCE(' (' || (SELECT c.name || '/' || h.name FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id WHERE b.wwpn = l.wwpn LIMIT 1) || ')',
    ' (' || (SELECT pp.array || ' ' || pp.port FROM pmax_ports pp WHERE pp.wwpn = l.wwpn LIMIT 1) || ')', ''),
  'wwpn:' || l.wwpn
FROM fabric_logins l GROUP BY l.wwpn HAVING count(DISTINCT l.fabric) > 1`},
	checkDupFLOGI, // same WWPN logged in on two ports of one fabric (checks_dupflogi.go)
	{ID: "hba_speed_mismatch", Area: "hosts", Severity: "warn", needs: "fabric",
		Title: "Host HBAs at different speeds",
		Why:   "When one path runs slower than the other, round robin sends half the I/O down the slow one: the host gets the slow path's speed.",
		Fix:   "Check the slow port's SFP and the switch port speed setting.",
		sql: `SELECT c.name || '/' || h.name, group_concat(l.switch || ' ' || l.port || ' ' || sp.speed, ', '), 'host:' || c.name || '/' || h.name
FROM hbas b JOIN fabric_logins l ON l.wwpn = b.wwpn JOIN switch_ports sp ON sp.switch = l.switch AND sp.port = l.port
JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE COALESCE(sp.speed, '') NOT IN ('', 'auto', '--')
GROUP BY h.id HAVING count(DISTINCT sp.speed) > 1`},
	{ID: "vm_one_fabric", Area: "vmware", Severity: "crit", needs: "two",
		Title: "VM with storage on one fabric only",
		Why:   "Every working path of the VM's disks goes through one fabric: losing it takes the VM's disks away.",
		Fix:   "Fix the host's other fabric (see Host reaches one fabric only), or move the VM to a host with both.",
		sql:   `SELECT i.vc || '/' || i.object, i.detail, 'vm:' || i.vc || '/' || i.object FROM issues i WHERE i.kind = 'single_fabric'`},
	{ID: "vm_path_blind", Area: "vmware", Severity: "crit",
		Title: "VM uses a LUN its host does not see",
		Why:   "The VM's datastore or RDM is not visible to the host it runs on: the disk is unreachable from there.",
		Fix:   "Present the LUN to the host (masking), or move the VM back to a host that sees it.",
		sql:   `SELECT i.vc || '/' || i.object, i.detail, 'vm:' || i.vc || '/' || i.object FROM issues i WHERE i.kind = 'path_host_blind'`},
	{ID: "cluster_datastore_partial", Area: "vmware", Severity: "warn",
		Title: "Datastore not seen by every host of the cluster",
		Why:   "VMs on it cannot vMotion or restart (HA) on the hosts that do not see it, so DRS and HA work with fewer hosts than the cluster has.",
		Fix:   "Present the LUN to the missing hosts, or keep the datastore out of the cluster.",
		sql: `WITH cl AS (SELECT vc_id, cluster, count(*) n FROM hosts WHERE COALESCE(cluster, '') <> '' GROUP BY 1, 2),
  used AS (SELECT DISTINCT h.vc_id, h.cluster, vd.ds_id datastore_id FROM vm_datastores vd JOIN vms v ON v.id = vd.vm_id JOIN hosts h ON h.id = v.host_id WHERE COALESCE(h.cluster, '') <> ''),
  seen AS (SELECT u.vc_id, u.cluster, u.datastore_id, l.id lun, l.naa naa, count(x.host_id) k FROM used u JOIN ds_devices dd ON dd.ds_id = u.datastore_id
    JOIN luns l ON l.naa = dd.naa LEFT JOIN host_luns x ON x.lun_id = l.id AND x.host_id IN (SELECT id FROM hosts h WHERE h.vc_id = u.vc_id AND h.cluster = u.cluster)
    GROUP BY 1, 2, 3, 4)
SELECT c.name || '/' || s.cluster || '/' || d.name, 'seen by ' || s.k || ' of ' || cl.n || ' hosts in ' || s.cluster || '; missing on ' ||
  (SELECT group_concat(name, ', ') FROM (SELECT h.name FROM hosts h WHERE h.vc_id = s.vc_id AND h.cluster = s.cluster
     AND NOT EXISTS (SELECT 1 FROM host_luns x WHERE x.host_id = h.id AND x.lun_id = s.lun) ORDER BY h.name LIMIT 6)),
  'ds:' || c.name || '/' || d.name || ' lun:' || s.naa
FROM seen s JOIN cl ON cl.vc_id = s.vc_id AND cl.cluster = s.cluster JOIN datastores d ON d.id = s.datastore_id JOIN vcenters c ON c.id = s.vc_id
WHERE s.k < cl.n`},
	{ID: "cluster_rdm_partial", Area: "vmware", Severity: "warn",
		Title: "RDM not seen by every host of the VM's cluster",
		Why:   "The VM cannot vMotion or restart (HA) on a host that does not see one of its RDMs.",
		Fix:   "Present the RDM's LUN to the missing hosts.",
		sql: `WITH cl AS (SELECT vc_id, cluster, count(*) n FROM hosts WHERE COALESCE(cluster, '') <> '' GROUP BY 1, 2),
  r AS (SELECT v.id vm, v.vc_id, v.cluster, r.lun_id FROM vm_rdms r JOIN vms v ON v.id = r.vm_id WHERE v.cluster <> ''),
  seen AS (SELECT r.vm, r.vc_id, r.cluster, r.lun_id, (SELECT count(*) FROM host_luns x JOIN hosts h ON h.id = x.host_id
    WHERE x.lun_id = r.lun_id AND h.vc_id = r.vc_id AND h.cluster = r.cluster) k FROM r)
SELECT c.name || '/' || v.name || ' ' || l.naa, 'RDM ' || l.naa || ' seen by ' || s.k || ' of ' || cl.n || ' hosts in ' || s.cluster,
  'vm:' || c.name || '/' || v.name || ' lun:' || l.naa
FROM seen s JOIN cl ON cl.vc_id = s.vc_id AND cl.cluster = s.cluster JOIN vms v ON v.id = s.vm JOIN vcenters c ON c.id = v.vc_id JOIN luns l ON l.id = s.lun_id
WHERE s.k > 0 AND s.k < cl.n`},
	{ID: "ucs_fi_fabric_mismatch", Area: "ucs", Severity: "warn", needs: "ucs",
		Title: "vHBA on one FI logs in to the other fabric",
		Why:   "UCS fabric interconnect A should uplink to fabric A and B to B. A crossed vHBA puts both of a host's paths on one fabric when the other FI's uplinks are crossed too.",
		Fix:   "Check the FI's FC uplink cabling and the vHBA's fabric setting in the service profile.",
		sql: `SELECT u.wwpn, 'vHBA ' || COALESCE(u.vhba, '') || ' of ' || COALESCE(u.profile, '') || ' is on FI ' || u.fi || ' but logs in to fabric ' || w.fabric || ' (' || w.switch || ' ' || w.port || ')',
  'wwpn:' || u.wwpn || ' fi:' || u.domain || '/' || u.fi
FROM ucs_vhbas u JOIN wwpn_hop w ON w.wwpn = u.wwpn WHERE upper(u.fi) IN ('A', 'B') AND upper(w.fabric) IN ('A', 'B') AND upper(u.fi) <> upper(w.fabric)`},
	{ID: "vhba_vsan_not_trunked", Area: "ucs", Severity: "crit", needs: "ucs",
		Title: "vHBA's VSAN not carried by its FI uplink",
		Why: "The vHBA is in a VSAN that no MDS port its fabric interconnect lands on carries (not in the port-channel's trunk VSANs that are up, or not the F port's VSAN), " +
			"so it cannot log in: the host has one path fewer. Shown only when both the vHBA's VSAN (UCS) and the trunk VSANs (MDS show interface) are known.",
		Fix: "Add the VSAN to the MDS port-channel's allowed trunk VSANs (switchport trunk allowed vsan add) and to the FI's SAN uplink, or put the vHBA in a VSAN the uplink carries.",
		sql: `SELECT t.wwpn, 'vHBA ' || COALESCE(u.vhba, '') || ' of ' || COALESCE(u.profile, '') || ' (FI ' || t.fi || ') is in VSAN ' || t.vsan || '; ' || t.ports || ' carries ' || t.carried,
  'wwpn:' || t.wwpn || ' fi:' || t.domain || '/' || t.fi
FROM vhba_vsan_trunk t LEFT JOIN ucs_vhbas u ON u.wwpn = t.wwpn WHERE t.status = 'not_carried'`},
	{ID: "volume_two_owners", Area: "storage", Severity: "crit", needs: "ocp",
		Title: "Two owners write to one volume",
		Why: "One PowerFlex volume, PowerMax device or NetApp LUN is bound by PVs in two OpenShift clusters, or by a PV and an ESXi datastore or RDM. " +
			"Neither side knows the other: both write, and the data is corrupted. A Released PV with a Delete policy can also delete the volume under the other owner.",
		Fix: "Find the real owner and take the volume away from the other (delete its PV object with Retain, or unmount the datastore). " +
			"If the RDM VM is the OpenShift node itself (CSI PowerMax in vSphere mode), it is one owner: ignore the finding.",
		sql: `WITH o AS (SELECT CASE WHEN pflex_volume IS NOT NULL THEN 'p' || pflex_volume ELSE 'l' || lun_id END k, cluster, name, phase, lun_id, pflex_volume
  FROM ocp_pvs WHERE lun_id IS NOT NULL OR pflex_volume IS NOT NULL),
g AS (SELECT k, max(lun_id) lun, max(pflex_volume) pfv, count(DISTINCT cluster) nc,
  group_concat(cluster || ' ' || name || CASE WHEN COALESCE(phase, 'Bound') NOT IN ('', 'Bound') THEN ' (' || phase || ')' ELSE '' END, ', ') pvs,
  replace(group_concat(DISTINCT 'ocp:' || cluster), ',', ' ') ocp FROM o GROUP BY k),
u AS (SELECT g.*, l.naa,
  (SELECT group_concat(c.name || '/' || d.name, ', ') FROM datastores d JOIN vcenters c ON c.id = d.vc_id WHERE d.naa = l.naa) ds,
  (SELECT group_concat(n, ', ') FROM (SELECT c.name || '/' || v.name n FROM vm_rdms r JOIN vms v ON v.id = r.vm_id JOIN vcenters c ON c.id = v.vc_id
     WHERE r.lun_id = l.id ORDER BY 1 LIMIT 4)) rdm,
  (SELECT m.array || ' ' || m.dev_id FROM pmax_volumes m WHERE m.lun_id = l.id ORDER BY m.id LIMIT 1) pm,
  (SELECT n.cluster || ' ' || n.svm || '/' || n.volume || '/' || n.name FROM ontap_luns n WHERE n.lun_id = l.id ORDER BY n.id LIMIT 1) na
  FROM g LEFT JOIN luns l ON l.id = g.lun)
SELECT COALESCE(p.system || '/' || p.name, u.pm, u.na, u.naa),
  CASE WHEN u.nc > 1 THEN u.nc || ' OpenShift clusters' ELSE 'OpenShift and ESXi' END || ': PVs ' || u.pvs ||
  COALESCE('; datastore ' || u.ds, '') || COALESCE('; RDM of ' || u.rdm, ''),
  trim(COALESCE('lun:' || u.naa, '') || ' ' || u.ocp || COALESCE(' pflex:' || p.system, '') ||
  COALESCE(' array:' || substr(u.pm, 1, instr(u.pm, ' ') - 1), '') || COALESCE(' ontap:' || substr(u.na, 1, instr(u.na, ' ') - 1), '') ||
  COALESCE(' pfvol:' || p.system || '/' || p.name, ''))
FROM u LEFT JOIN pflex_volumes p ON p.id = u.pfv
WHERE u.nc > 1 OR u.ds IS NOT NULL OR u.rdm IS NOT NULL`},
	{ID: "pflex_unmapped_in_use", Area: "storage", Severity: "warn", needs: "pflex",
		Title: "PowerFlex volume ESXi uses is mapped to no SDC",
		Why: "ESXi lists the volume as a datastore, an RDM or a device it sees, but PowerFlex reports no SDC mapping. " +
			"Either the hosts lost it (their VMs cannot write) or the mapping was removed by mistake. It is not free space: do not delete it.",
		Fix: "Check the volume's SDC mappings on the PowerFlex gateway and the hosts' paths; map it back, or unmount it on ESXi first.",
		sql: `SELECT i.object, i.detail, 'lun:' || i.object FROM issues i WHERE i.kind = 'powerflex_unmapped_in_use'`},
}

const checksSchema = `
CREATE TABLE check_findings (
  check_id TEXT NOT NULL, object TEXT NOT NULL, detail TEXT NOT NULL, refs TEXT NOT NULL,
  first_seen TEXT NOT NULL, PRIMARY KEY (check_id, object)) WITHOUT ROWID;
CREATE TABLE check_runs (check_id TEXT PRIMARY KEY, ran INTEGER NOT NULL, note TEXT NOT NULL) WITHOUT ROWID;
`

// runChecks stores every finding of this build, first seen now. recordChanges
// later carries first_seen over from the previous build.
func runChecks(w *writer, at string) {
	var nSw, nFab, nZones, nUCS, nPorts, nOCP, nPF int
	q := func(sql string, dst *int) {
		if w.err == nil {
			w.err = w.tx.QueryRowContext(w.ctx, sql).Scan(dst)
		}
	}
	q("SELECT count(*) FROM switches", &nSw)
	q("SELECT count(DISTINCT fabric) FROM switch_fabrics", &nFab)
	q("SELECT count(*) FROM switches WHERE zones_read = 1", &nZones)
	q("SELECT count(*) FROM ucs_vhbas", &nUCS)
	q("SELECT count(*) FROM pmax_ports", &nPorts)
	q("SELECT count(*) FROM ocp_clusters", &nOCP)
	q("SELECT count(*) FROM pflex_volumes", &nPF)
	mp := w.mpNeeds()
	vs := w.vsNeeds()
	var nPmon int
	q("SELECT count(*) FROM pmon_switches", &nPmon)
	var nSmart, nFCA int
	q("SELECT count(*) FROM zone_smart", &nSmart)
	q("SELECT count(*) FROM fcalias_db_read", &nFCA)
	var nPmaxMask, nPFSDS int // Dell checks (checks_dell.go)
	q("SELECT count(*) FROM pmax_masking_read", &nPmaxMask)
	q("SELECT count(*) FROM pflex_sds", &nPFSDS)
	var nMask int
	q("SELECT (SELECT count(*) FROM pmax_masking_read) + (SELECT count(*) FROM (SELECT 1 FROM ontap_lun_maps LIMIT 1))", &nMask)
	for _, c := range Checks {
		ran, note := true, ""
		switch c.needs {
		case "fabric":
			ran, note = nSw > 0, "needs MDS switches"
		case "two":
			ran, note = nFab >= 2, "needs switches of both fabrics"
		case "zones":
			ran, note = nZones > 0, "needs the active zoneset from a switch"
		case "ucs":
			ran, note = nUCS > 0 && nSw > 0, "needs UCS Central and MDS switches"
		case "pmax":
			ran, note = nPorts > 0 && nZones > 0, "needs Unisphere front-end ports and zones"
		case "ocp":
			ran, note = nOCP > 0, "needs an OpenShift cluster"
		case "pflex":
			ran, note = nPF > 0, "needs a PowerFlex system"
		case "mask":
			ran, note = nMask > 0 && nZones > 0, "needs zones and the masking (Unisphere masking views, or NetApp igroups and LUN maps)"
		case "smart":
			ran, note = nSmart > 0 && nZones > 0, "needs smart zoning per VSAN (show zone status, or the running-config copy) and zones"
		case "fcalias":
			ran, note = nFCA > 0, "needs the fcalias database (show fcalias, or the running-config copy)"
		case "pmaxmask":
			ran, note = nPmaxMask > 0, "needs Unisphere masking views"
		case "pflexsds":
			ran, note = nPFSDS > 0, "needs the PowerFlex SDS list"
		case "pmon":
			ran, note = nPmon > 0, "needs a running-config backup of an MDS switch"
		case "ontap_lifs": // checks_netapp.go
			ran, note = w.has("SELECT 1 FROM ontap_lifs WHERE COALESCE(node, '') <> '' LIMIT 1"), "needs NetApp FC LIFs with their current node (fc_lif_labels)"
		case "ontap_maps":
			ran, note = w.has("SELECT 1 FROM ontap_lun_maps WHERE node <> '' LIMIT 1"), "needs NetApp LUN maps with reporting nodes (lun_map_labels)"
		default:
			if strings.HasPrefix(c.needs, "mp:") {
				ran, note = mp[c.needs] > 0, mpNeedNote[c.needs]
			}
			if strings.HasPrefix(c.needs, "vs:") {
				ran, note = vs[c.needs] > 0, vsNeedNote[c.needs]
			}
		}
		if ran {
			note = ""
			w.findings(c, at)
		}
		w.exec("INSERT INTO check_runs(check_id, ran, note) VALUES(?,?,?)", c.ID, boolInt(ran), note)
	}
}

// findings runs one check and stores its rows.
func (w *writer) findings(c Check, at string) {
	if w.err != nil {
		return
	}
	if c.run != nil {
		got := c.run(w, at)
		if w.err != nil {
			w.err = fmt.Errorf("check %s: %w", c.ID, w.err)
			return
		}
		for _, f := range got {
			w.exec("INSERT OR IGNORE INTO check_findings(check_id, object, detail, refs, first_seen) VALUES(?,?,?,?,?)", c.ID, f[0], f[1], f[2], at)
		}
		return
	}
	rows, err := w.tx.QueryContext(w.ctx, w.checkSQL(c))
	if err != nil {
		w.err = fmt.Errorf("check %s: %w", c.ID, err)
		return
	}
	var found [][3]string
	for rows.Next() {
		var o, d, r sql.NullString
		if err := rows.Scan(&o, &d, &r); err != nil {
			rows.Close()
			w.err = err
			return
		}
		found = append(found, [3]string{o.String, d.String, r.String})
	}
	rows.Close()
	if w.err = rows.Err(); w.err != nil {
		return
	}
	for _, f := range found {
		w.exec("INSERT OR IGNORE INTO check_findings(check_id, object, detail, refs, first_seen) VALUES(?,?,?,?,?)", c.ID, f[0], f[1], f[2], at)
	}
}

// carryFirstSeen keeps the first-seen time of findings that were already in
// the previous build (attached as p).
func carryFirstSeen(ctx context.Context, db *sql.DB) error {
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM p.sqlite_master WHERE type='table' AND name='check_findings'").Scan(&n); err != nil || n == 0 {
		return err
	}
	_, err := db.ExecContext(ctx, `UPDATE check_findings SET first_seen = (SELECT o.first_seen FROM p.check_findings o
WHERE o.check_id = check_findings.check_id AND o.object = check_findings.object)
WHERE EXISTS (SELECT 1 FROM p.check_findings o WHERE o.check_id = check_findings.check_id AND o.object = check_findings.object AND o.first_seen < check_findings.first_seen)`)
	return err
}

// Finding is one object that fails a check.
type Finding struct {
	Check, Object, Detail, FirstSeen string
	Refs                             []string
}

// CheckResult is one check's state in this snapshot.
type CheckResult struct {
	Check
	Ran      bool
	Note     string // why it did not run
	Findings int
	Newest   string // most recent first_seen
}

// CheckResults returns every check with its finding count.
func (s *Snapshot) CheckResults(ctx context.Context) ([]CheckResult, error) {
	ran := map[string][2]string{}
	rows, err := s.db.QueryContext(ctx, "SELECT check_id, ran, note FROM check_runs")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, note string
		var r int
		if err := rows.Scan(&id, &r, &note); err != nil {
			rows.Close()
			return nil, err
		}
		ran[id] = [2]string{fmt.Sprint(r), note}
	}
	rows.Close()
	counts := map[string][2]string{}
	rows, err = s.db.QueryContext(ctx, "SELECT check_id, count(*), max(first_seen) FROM check_findings GROUP BY check_id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, n, newest string
		if err := rows.Scan(&id, &n, &newest); err != nil {
			rows.Close()
			return nil, err
		}
		counts[id] = [2]string{n, newest}
	}
	rows.Close()
	out := make([]CheckResult, 0, len(Checks))
	for _, c := range Checks {
		r := CheckResult{Check: c, Ran: ran[c.ID][0] == "1", Note: ran[c.ID][1], Newest: counts[c.ID][1]}
		fmt.Sscan(counts[c.ID][0], &r.Findings)
		out = append(out, r)
	}
	return out, nil
}

// Findings returns every finding of one check (or of all checks when id is ""), newest first.
func (s *Snapshot) Findings(ctx context.Context, id string) ([]Finding, error) {
	q := "SELECT check_id, object, detail, refs, first_seen FROM check_findings"
	var args []any
	if id != "" {
		q += " WHERE check_id = ?"
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, q+" ORDER BY first_seen DESC, object", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Finding
	for rows.Next() {
		var f Finding
		var refs string
		if err := rows.Scan(&f.Check, &f.Object, &f.Detail, &refs, &f.FirstSeen); err != nil {
			return nil, err
		}
		f.Refs = strings.Fields(refs)
		out = append(out, f)
	}
	return out, rows.Err()
}
