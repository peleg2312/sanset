package topology

// The interop page's pack-free part as a health check (docs/interop.md):
// HBAs of one model inside one UCS domain on different drivers or firmware.
// The per-cluster twin is hba_mixed_cluster (mpchecks.go).
var interopChecks = []Check{
	{ID: "hba_mixed_ucs", Area: "ucs", Severity: "info", needs: "mp:hba",
		Title: "Mixed HBA driver or firmware in one UCS domain",
		Why: "Servers of one UCS domain usually share one host firmware package, so their VICs run the same firmware and ESXi " +
			"the same driver. A server left on another version is often one a firmware or driver rollout missed.",
		Fix: "Check the odd servers' host firmware package and the ESXi driver bundle; bring them to the domain's version " +
			"(the pair listed for your UCS release and ESXi build), one host at a time in maintenance mode.",
		sql: `WITH hb AS (SELECT DISTINCT h.id host_id, u.domain, i.model, i.driver, i.firmware FROM hba_info i JOIN hosts h ON h.id = i.host_id
    JOIN ucs_vhbas u ON u.wwpn = i.wwpn),
  v AS (SELECT host_id, domain, model, 'driver' what, driver val FROM hb WHERE driver <> ''
    UNION SELECT host_id, domain, model, 'firmware', firmware FROM hb WHERE firmware <> ''),
  n AS (SELECT domain, model, what, val, count(DISTINCT host_id) k FROM v GROUP BY 1, 2, 3, 4),
  mix AS (SELECT domain, model, what, max(k) top FROM n GROUP BY 1, 2, 3 HAVING count(*) > 1),
  x AS (SELECT n.* FROM n JOIN mix USING (domain, model, what) ORDER BY n.domain, n.model, n.what, n.k DESC, n.val),
  y AS (SELECT domain, model, what, group_concat(val || ' on ' || k || ' host' || CASE k WHEN 1 THEN '' ELSE 's' END, ', ') vals
    FROM x GROUP BY 1, 2, 3 ORDER BY 1, 2, 3),
  z AS (SELECT domain, group_concat(CASE WHEN model <> '' THEN model || ' ' ELSE '' END || what || ' ' || vals, '; ') detail
    FROM y GROUP BY 1)
SELECT z.domain, z.detail,
  'ucs:' || z.domain || COALESCE((SELECT ' ' || group_concat(r, ' ') FROM (SELECT DISTINCT 'host:' || c.name || '/' || h.name r FROM v
    JOIN n ON n.domain = v.domain AND n.model = v.model AND n.what = v.what AND n.val = v.val
    JOIN mix m ON m.domain = v.domain AND m.model = v.model AND m.what = v.what
    JOIN hosts h ON h.id = v.host_id JOIN vcenters c ON c.id = h.vc_id WHERE v.domain = z.domain AND n.k < m.top ORDER BY r LIMIT 20)), '')
FROM z`},
}

func init() { Checks = append(Checks, interopChecks...) }
