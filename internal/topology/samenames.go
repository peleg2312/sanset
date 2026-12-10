package topology

import "context"

// GroupArrays are the PowerMax arrays that have a storage group of this
// name (names repeat across arrays), sorted.
func (s *Snapshot) GroupArrays(ctx context.Context, sg string) ([]string, error) {
	return s.strings(ctx, `SELECT DISTINCT m.array FROM pmax_vol_sgs g JOIN pmax_volumes m ON m.id = g.volume WHERE g.sg = ? ORDER BY 1`, sg)
}
