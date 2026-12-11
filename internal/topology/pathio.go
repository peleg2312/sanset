package topology

import (
	"context"
	"strings"
)

// HostDevicePaths returns host vc/host's FC path rows (one per HBA and
// device, Targets = the array ports that serve the device, each with its
// ALUA state, fabric login and array port or LIF) for the devices naas,
// or for its first maxDevices devices when naas is empty. Per-path I/O
// (vCenter storagePath counters) is laid over these rows to name each
// path's switch port and array port.
func (s *Snapshot) HostDevicePaths(ctx context.Context, vc, host string, naas []string, maxDevices int) ([]PathRow, error) {
	q := `
SELECT l.naa, l.kind, COALESCE(h.cluster,''), COALESCE(h.fi,''), COALESCE(b.wwpn,'')
FROM hosts h JOIN vcenters c ON c.id = h.vc_id JOIN host_luns hl ON hl.host_id = h.id JOIN luns l ON l.id = hl.lun_id
LEFT JOIN hbas b ON b.host_id = h.id
WHERE c.name = ? AND h.name = ?`
	args := []any{vc, host}
	if len(naas) > 0 {
		q += " AND l.naa IN (?" + strings.Repeat(",?", len(naas)-1) + ")"
		for _, n := range naas {
			args = append(args, strings.ToLower(n))
		}
	}
	q += " ORDER BY l.naa, b.wwpn"
	rs, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var rows []PathRow
	devs := map[string]bool{}
	for rs.Next() {
		var naa, kind, cl, fi, w string
		if err := rs.Scan(&naa, &kind, &cl, &fi, &w); err != nil {
			return nil, err
		}
		if !devs[naa] && maxDevices > 0 && len(devs) >= maxDevices {
			continue
		}
		devs[naa] = true
		if w == "" {
			continue
		}
		rows = append(rows, PathRow{VC: vc, Host: host, Cluster: cl, FI: fi, WWPN: w, NAA: naa, Via: "masked", LUNKind: kind, HostSeesLUN: true})
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	rs.Close()
	if len(rows) == 0 {
		return nil, nil
	}
	return s.enrichPaths(ctx, rows)
}
