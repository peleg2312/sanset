package topology

import "context"

// GroupDeviceCount is the number of devices in a PowerMax storage group
// (0 when the group is not in the map). The VM page says "1 of its 29
// devices" so one VM's disk is not read as the group's only device.
func (s *Snapshot) GroupDeviceCount(ctx context.Context, array, sg string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pmax_vol_sgs s JOIN pmax_volumes v ON v.id = s.volume WHERE s.sg = ? AND v.array = ?`, sg, array).Scan(&n)
	return n, err
}
