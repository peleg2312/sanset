package topology

import "context"

// ZoneSet is the active zoneset a zone was read from ("" when not known),
// for the game day commands (docs/gamedays.md).
func (s *Snapshot) ZoneSet(ctx context.Context, fabric string, vsan int, zone string) string {
	var zs string
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(zoneset,'') FROM zones WHERE name = ? AND vsan = ? AND (fabric = ? OR ? = '') ORDER BY zoneset DESC LIMIT 1`,
		zone, vsan, fabric, fabric).Scan(&zs)
	return zs
}
