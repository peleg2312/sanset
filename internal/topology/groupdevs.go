package topology

import (
	"context"
	"strings"
)

// GroupDevices lists the PowerMax devices of each storage group (id and NAA),
// at most limit per group: a group with more is returned with limit+1 devices
// so the caller can tell it is larger. For the slow-VM diagnosis' hot-device
// check (api/diagnose_pmax_deep.go). Read-only.
func (s *Snapshot) GroupDevices(ctx context.Context, groups []GroupKey, limit int) (map[GroupKey][]DevSG, error) {
	out := map[GroupKey][]DevSG{}
	for _, g := range groups {
		rows, err := s.db.QueryContext(ctx, `SELECT v.array, v.dev_id, COALESCE(v.naa,'') FROM pmax_vol_sgs s
JOIN pmax_volumes v ON v.id = s.volume WHERE s.sg = ? AND v.array = ? ORDER BY v.dev_id LIMIT ?`, g.Group, g.Array, limit+1)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var d DevSG
			if err := rows.Scan(&d.Array, &d.DevID, &d.NAA); err != nil {
				rows.Close()
				return nil, err
			}
			d.NAA, d.SGs = strings.ToLower(d.NAA), []string{g.Group}
			out[g] = append(out[g], d)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
