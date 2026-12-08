package topology

import (
	"context"
	"database/sql"
)

// WIStarters is what the What if page offers as ready examples when none
// are configured: the PowerMax storage group with the most devices (array
// and name), and the compute cluster with the most hosts. Empty strings
// when the topology has none.
type WIStarters struct {
	SGArray, SG string
	Cluster     string
}

func (s *Snapshot) WIStarters(ctx context.Context) (WIStarters, error) {
	var out WIStarters
	err := s.db.QueryRowContext(ctx, `SELECT v.array, g.sg FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume
GROUP BY v.array, g.sg ORDER BY count(*) DESC, g.sg LIMIT 1`).Scan(&out.SGArray, &out.SG)
	if err != nil && err != sql.ErrNoRows {
		return out, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT cluster FROM hosts WHERE COALESCE(cluster,'') != ''
GROUP BY cluster ORDER BY count(*) DESC, cluster LIMIT 1`).Scan(&out.Cluster)
	if err != nil && err != sql.ErrNoRows {
		return out, err
	}
	return out, nil
}
