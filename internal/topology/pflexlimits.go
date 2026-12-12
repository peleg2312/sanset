package topology

import (
	"context"
	"database/sql"
	"errors"
	"sort"
)

// PFLimit is the I/O limit a PowerFlex volume mapping puts on one SDC (the
// ESXi host): the most IOPS and MB/s that host may push to the volume.
// IOPS and MBps: 0 = unlimited, nil = not known (the gateway did not send
// the field: some versions, 5.x).
type PFLimit struct {
	NAA, System, Volume, SDC string
	IOPS, MBps               *int64
	// SDCs: how many SDCs the volume is mapped to. With one, the volume's own
	// numbers are this host's; with more they add every host's I/O.
	SDCs int
}

// PFLimitsOnHost lists the PowerFlex limits on host (vCenter vc) for each of
// naas that is a PowerFlex volume mapped to the host's SDC. A device that is
// no PowerFlex volume, or whose host has no matched SDC, is left out.
func (s *Snapshot) PFLimitsOnHost(ctx context.Context, vc, host string, naas []string) ([]PFLimit, error) {
	var hid int64
	err := s.db.QueryRowContext(ctx, `SELECT h.id FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ?`, vc, host).Scan(&hid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []PFLimit
	// The host id is a number from this snapshot: safe to put in the text.
	q := `SELECT l.naa, v.system, v.name, m.sdc, m.limit_iops, m.limit_mbps, v.sdc_count
FROM luns l JOIN pflex_volumes v ON v.lun_id = l.id
JOIN pflex_sdcs x ON x.system = v.system AND x.host_id = ` + itoa(int(hid)) + `
JOIN pflex_maps m ON m.volume = v.id AND (m.sdc = x.name OR m.sdc = x.sdc_id OR m.sdc = x.name || ' (' || x.sdc_id || ')')
WHERE l.naa IN (%s)`
	seen := map[string]bool{}
	err = s.eachIn(ctx, q, naas, func(rs *sql.Rows) error {
		var r PFLimit
		var iops, mbps sql.NullInt64
		if err := rs.Scan(&r.NAA, &r.System, &r.Volume, &r.SDC, &iops, &mbps, &r.SDCs); err != nil {
			return err
		}
		if iops.Valid {
			r.IOPS = &iops.Int64
		}
		if mbps.Valid {
			r.MBps = &mbps.Int64
		}
		if k := r.NAA + "\x00" + r.SDC; !seen[k] {
			seen[k] = true
			out = append(out, r)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		return out[i].NAA < out[j].NAA || out[i].NAA == out[j].NAA && out[i].SDC < out[j].SDC
	})
	return out, err
}
