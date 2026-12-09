package topology

import (
	"context"
	"strconv"
	"strings"
)

// ESXi multipath best-practice checks (docs/multipath.md). They read the
// per-host, per-LUN records the kuparashit esx export may carry (host_luns.mp
// -> mp_profiles). One finding per host, listing how many LUNs and an example.
// A check whose field no host reports does not run: the page says "no data",
// never "OK".

// DefaultMinQueueDepth is the device queue depth below which mp_queue_depth
// flags a LUN when collector.min_queue_depth is not set.
const DefaultMinQueueDepth = 32

// mpPlatform names a LUN's array from its device id (SQL, on luns l).
const mpPlatform = `CASE WHEN l.naa LIKE 'naa.6000097%' THEN 'PowerMax' WHEN l.naa LIKE 'naa.600a0980%' THEN 'NetApp'
  WHEN l.naa LIKE 'eui.%' OR EXISTS (SELECT 1 FROM pflex_volumes f WHERE f.lun_id = l.id) THEN 'PowerFlex' ELSE '' END`

// mpRows joins every host LUN that has a record: host, LUN, platform, profile.
const mpRows = `SELECT hl.host_id, hl.lun_id, l.naa, ` + mpPlatform + ` AS plat, p.psp, p.satp, p.rr_iops, p.qdepth,
  COALESCE(p.paths, COALESCE(p.active, 0) + COALESCE(p.standby, 0) + COALESCE(p.dead, 0)) AS npaths,
  p.paths IS NOT NULL OR p.active IS NOT NULL OR p.dead IS NOT NULL OR p.standby IS NOT NULL AS has_paths,
  p.active, p.standby, p.dead
FROM host_luns hl JOIN mp_profiles p ON p.id = hl.mp JOIN luns l ON l.id = hl.lun_id`

// mpHost closes a per-host query: object, detail, refs.
func mpHost(detail string) string {
	return `SELECT c.name || '/' || h.name, ` + detail + `, 'host:' || c.name || '/' || h.name
FROM x JOIN hosts h ON h.id = x.host_id JOIN vcenters c ON c.id = h.vc_id GROUP BY x.host_id`
}

var mpChecks = []Check{
	{ID: "mp_not_rr", Area: "multipath", Severity: "warn", needs: "mp:psp",
		Title: "LUN not on Round Robin",
		Why: "PowerMax, NetApp and multipathed PowerFlex LUNs should use VMW_PSP_RR. With MRU or FIXED the host sends all I/O down one path: " +
			"that path, its HBA and array port carry the whole load while the others idle, and the VM is slower than the array.",
		Fix: "Set the SATP claim rule (esxcli storage nmp satp rule add ... -P VMW_PSP_RR) and change the existing devices (esxcli storage nmp device set --psp VMW_PSP_RR); Dell KB 000207080, NetApp host settings.",
		sql: `WITH x AS (SELECT * FROM (` + mpRows + `) WHERE psp IS NOT NULL AND psp <> 'VMW_PSP_RR'
  AND (plat IN ('PowerMax', 'NetApp') OR (plat = 'PowerFlex' AND npaths > 1)))
` + mpHost(`count(*) || ' LUN' || CASE count(*) WHEN 1 THEN '' ELSE 's' END || ' not Round Robin: ' || group_concat(DISTINCT plat || ' ' || replace(psp, 'VMW_PSP_', '')) || ' (e.g. ' || min(naa) || ')'`)},
	{ID: "mp_rr_iops", Area: "multipath", Severity: "warn", needs: "mp:iops",
		Title: "PowerMax LUN with Round Robin IOPS limit not 1",
		Why: "Dell recommends switching path after every I/O (IOPS=1) for PowerMax. The default 1000 keeps 1000 I/Os on one path before moving on, " +
			"so paths are used unevenly and latency rises under load.",
		Fix: "esxcli storage nmp psp roundrobin deviceconfig set -d <naa> -t iops -I 1, and set the claim rule with -O iops=1 for new devices (Dell KB 000207080).",
		sql: `WITH x AS (SELECT * FROM (` + mpRows + `) WHERE plat = 'PowerMax' AND psp = 'VMW_PSP_RR' AND rr_iops IS NOT NULL AND rr_iops <> 1)
` + mpHost(`count(*) || ' PowerMax LUN' || CASE count(*) WHEN 1 THEN '' ELSE 's' END || ' with IOPS limit ' || group_concat(DISTINCT rr_iops) || ' (e.g. ' || min(naa) || ')'`)},
	{ID: "mp_satp", Area: "multipath", Severity: "warn", needs: "mp:satp",
		Title: "LUN claimed by the wrong SATP",
		Why: "The SATP decides how ESXi handles the array's paths and failover. PowerMax expects VMW_SATP_SYMM and NetApp ONTAP VMW_SATP_ALUA; " +
			"a generic SATP can mishandle path states (standby, non-optimised) and failover.",
		Fix: "Add the vendor SATP claim rule and reclaim the device in a maintenance window (or reboot the host).",
		sql: `WITH x AS (SELECT * FROM (` + mpRows + `) WHERE satp IS NOT NULL
  AND ((plat = 'PowerMax' AND satp <> 'VMW_SATP_SYMM') OR (plat = 'NetApp' AND satp <> 'VMW_SATP_ALUA')))
` + mpHost(`count(*) || ' LUN' || CASE count(*) WHEN 1 THEN '' ELSE 's' END || ' on the wrong SATP: ' || group_concat(DISTINCT plat || ' ' || satp) || ' (e.g. ' || min(naa) || ')'`)},
	{ID: "mp_paths_down", Area: "multipath", Severity: "crit", needs: "mp:state",
		Title: "LUN with dead or standby paths",
		Why:   "A dead path is one fewer route to the LUN: one more failure can cut it off. PowerMax is active/active, so a standby path there is a path ESXi does not use.",
		Fix:   "Find the dead path's HBA, switch port and array port (the host page lists them); fix the link, zoning or masking, then rescan.",
		sql: `WITH x AS (SELECT * FROM (` + mpRows + `) WHERE dead > 0 OR (plat = 'PowerMax' AND standby > 0))
` + mpHost(`count(*) || ' LUN' || CASE count(*) WHEN 1 THEN '' ELSE 's' END || ' with ' || COALESCE(sum(dead), 0) || ' dead and ' || COALESCE(sum(CASE WHEN plat = 'PowerMax' THEN standby ELSE 0 END), 0) || ' PowerMax standby paths (e.g. ' || min(naa) || ')'`)},
	{ID: "mp_paths_uneven", Area: "multipath", Severity: "warn", needs: "mp:paths",
		Title: "Host has fewer paths to a LUN than its cluster peers",
		Why: "Hosts of one cluster should reach a shared LUN over the same number of paths. Fewer paths on one host means a missing zone, " +
			"masking entry or HBA: it has less redundancy and bandwidth, and its VMs are slower after a vMotion to it.",
		Fix: "Compare the host's zoning and masking with a peer's for that LUN; add the missing paths and rescan.",
		sql: `WITH t AS (SELECT r.host_id, r.lun_id, r.naa, r.npaths, h.vc_id, h.cluster FROM (` + mpRows + `) r JOIN hosts h ON h.id = r.host_id
    WHERE r.has_paths AND COALESCE(h.cluster, '') <> ''),
  m AS (SELECT lun_id, vc_id, cluster, max(npaths) mx FROM t GROUP BY lun_id, vc_id, cluster HAVING count(*) > 1),
  x AS (SELECT t.*, m.mx FROM t JOIN m ON m.lun_id = t.lun_id AND m.vc_id = t.vc_id AND m.cluster = t.cluster WHERE t.npaths < m.mx)
` + mpHost(`count(*) || ' LUN' || CASE count(*) WHEN 1 THEN '' ELSE 's' END || ' with fewer paths than other hosts of ' || min(h.cluster) || ': ' || min(npaths) || ' instead of ' || max(mx) || ' (e.g. ' || min(naa) || ')'`)},
	{ID: "mp_queue_depth", Area: "multipath", Severity: "info", needs: "mp:qd",
		Title: "LUN queue depth below the minimum",
		Why:   "A low device queue depth (DQLEN) holds I/O back in ESXi before it reaches the HBA: the VM sees latency the array never does.",
		Fix:   "Raise the HBA driver's queue depth (module parameter) and the device's outstanding I/O (esxcli storage core device set -O) to the array vendor's value.",
		sql: `WITH x AS (SELECT * FROM (` + mpRows + `) WHERE qdepth IS NOT NULL AND qdepth < $MINQD AND plat <> '')
` + mpHost(`count(*) || ' LUN' || CASE count(*) WHEN 1 THEN '' ELSE 's' END || ' with queue depth ' || min(qdepth) || CASE WHEN max(qdepth) <> min(qdepth) THEN '-' || max(qdepth) ELSE '' END || ', under $MINQD (e.g. ' || min(naa) || ')'`)},
	{ID: "hba_mixed_cluster", Area: "hosts", Severity: "warn", needs: "mp:hba",
		Title: "Mixed HBA driver or firmware in one cluster",
		Why: "Hosts of one cluster should run the same HBA driver and firmware for the same HBA model. A host left on another version " +
			"behaves differently under load and on path failover (queue depth, timeouts, known bugs), and VMs change behaviour when they vMotion to it.",
		Fix: "Bring the odd hosts to the cluster's version (the vendor's supported pair for the array and ESXi build), one host at a time in maintenance mode.",
		sql: `WITH hb AS (SELECT DISTINCT h.id host_id, h.vc_id, h.cluster, i.model, i.driver, i.firmware FROM hba_info i JOIN hosts h ON h.id = i.host_id
    WHERE COALESCE(h.cluster, '') <> ''),
  v AS (SELECT host_id, vc_id, cluster, model, 'driver' what, driver val FROM hb WHERE driver <> ''
    UNION SELECT host_id, vc_id, cluster, model, 'firmware', firmware FROM hb WHERE firmware <> ''),
  n AS (SELECT vc_id, cluster, model, what, val, count(DISTINCT host_id) k FROM v GROUP BY 1, 2, 3, 4, 5),
  mix AS (SELECT vc_id, cluster, model, what, max(k) top FROM n GROUP BY 1, 2, 3, 4 HAVING count(*) > 1),
  x AS (SELECT n.* FROM n JOIN mix USING (vc_id, cluster, model, what) ORDER BY n.vc_id, n.cluster, n.model, n.what, n.k DESC, n.val),
  y AS (SELECT vc_id, cluster, model, what, group_concat(val || ' on ' || k || ' host' || CASE k WHEN 1 THEN '' ELSE 's' END, ', ') vals
    FROM x GROUP BY 1, 2, 3, 4 ORDER BY 1, 2, 3, 4),
  z AS (SELECT vc_id, cluster, group_concat(CASE WHEN model <> '' THEN model || ' ' ELSE '' END || what || ' ' || vals, '; ') detail
    FROM y GROUP BY 1, 2)
SELECT c.name || '/' || z.cluster, z.detail,
  COALESCE((SELECT group_concat(r, ' ') FROM (SELECT DISTINCT 'host:' || c.name || '/' || h.name r FROM v
    JOIN n ON n.vc_id = v.vc_id AND n.cluster = v.cluster AND n.model = v.model AND n.what = v.what AND n.val = v.val
    JOIN mix m ON m.vc_id = v.vc_id AND m.cluster = v.cluster AND m.model = v.model AND m.what = v.what
    JOIN hosts h ON h.id = v.host_id WHERE v.vc_id = z.vc_id AND v.cluster = z.cluster AND n.k < m.top ORDER BY r LIMIT 20)), '')
FROM z JOIN vcenters c ON c.id = z.vc_id`},
}

func init() { Checks = append(Checks, mpChecks...) }

// mpNeeds counts the records that carry each field, for the "needs" test.
func (w *writer) mpNeeds() map[string]int {
	out := map[string]int{}
	for k, q := range map[string]string{
		"mp:psp":   "SELECT count(*) FROM mp_profiles WHERE psp IS NOT NULL",
		"mp:iops":  "SELECT count(*) FROM mp_profiles WHERE rr_iops IS NOT NULL",
		"mp:satp":  "SELECT count(*) FROM mp_profiles WHERE satp IS NOT NULL",
		"mp:state": "SELECT count(*) FROM mp_profiles WHERE dead IS NOT NULL OR standby IS NOT NULL",
		"mp:paths": "SELECT count(*) FROM mp_profiles WHERE paths IS NOT NULL OR active IS NOT NULL OR dead IS NOT NULL",
		"mp:qd":    "SELECT count(*) FROM mp_profiles WHERE qdepth IS NOT NULL",
		"mp:hba":   "SELECT count(*) FROM hba_info WHERE driver <> '' OR firmware <> ''",
	} {
		var n int
		if w.err == nil {
			w.err = w.tx.QueryRowContext(w.ctx, q).Scan(&n)
		}
		out[k] = n
	}
	return out
}

// mpNeedNote says what a multipath check misses.
var mpNeedNote = map[string]string{
	"mp:psp": "no data: the kuparashit esx export has no path policy (PSP) per LUN", "mp:iops": "no data: the kuparashit esx export has no round robin IOPS limit per LUN",
	"mp:satp": "no data: the kuparashit esx export has no SATP per LUN", "mp:state": "no data: the kuparashit esx export has no path states (dead, standby) per LUN",
	"mp:paths": "no data: the kuparashit esx export has no path count per LUN", "mp:qd": "no data: the kuparashit esx export has no queue depth per LUN",
	"mp:hba": "no data: the kuparashit esx export has no HBA driver or firmware",
}

// checkSQL fills the check's placeholders.
func (w *writer) checkSQL(c Check) string {
	if !strings.Contains(c.sql, "$MINQD") {
		return c.sql
	}
	qd := w.minQD
	if qd <= 0 {
		qd = DefaultMinQueueDepth
	}
	return strings.ReplaceAll(c.sql, "$MINQD", strconv.Itoa(qd))
}

// MPRow is one device's multipathing on one host, as the export gave it.
// Numbers not given are -1, names "".
type MPRow struct {
	NAA, Platform, PSP, SATP                         string
	RRIOPS, QueueDepth, Paths, Active, Standby, Dead int
}

// HostPaths returns the multipath records of host vc/name for the given
// devices (every device of the host when naas is empty), by NAA.
func (s *Snapshot) HostPaths(ctx context.Context, vc, host string, naas []string) (map[string]MPRow, error) {
	q := `SELECT l.naa, ` + mpPlatform + `, COALESCE(p.psp, ''), COALESCE(p.satp, ''), COALESCE(p.rr_iops, -1), COALESCE(p.qdepth, -1),
  COALESCE(p.paths, -1), COALESCE(p.active, -1), COALESCE(p.standby, -1), COALESCE(p.dead, -1)
FROM hosts h JOIN vcenters c ON c.id = h.vc_id JOIN host_luns hl ON hl.host_id = h.id JOIN mp_profiles p ON p.id = hl.mp JOIN luns l ON l.id = hl.lun_id
WHERE c.name = ? AND h.name = ?`
	args := []any{vc, host}
	if len(naas) > 0 {
		q += " AND l.naa IN (?" + strings.Repeat(",?", len(naas)-1) + ")"
		for _, n := range naas {
			args = append(args, strings.ToLower(n))
		}
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]MPRow{}
	for rows.Next() {
		var r MPRow
		if err := rows.Scan(&r.NAA, &r.Platform, &r.PSP, &r.SATP, &r.RRIOPS, &r.QueueDepth, &r.Paths, &r.Active, &r.Standby, &r.Dead); err != nil {
			return nil, err
		}
		out[r.NAA] = r
	}
	return out, rows.Err()
}
