package topology

import (
	"context"
	"database/sql"
	"regexp"
)

var reGbps = regexp.MustCompile(`\d+`)

// PortSpeeds lists, per switch, the port speeds in Gb/s seen on ports that
// are up ("64", "32", ...), for advisories that hit one speed only.
func (s *Snapshot) PortSpeeds(ctx context.Context) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	err := s.each(ctx, "SELECT DISTINCT switch, COALESCE(speed, '') FROM switch_ports WHERE speed IS NOT NULL AND speed != '' AND lower(state) IN ('up', 'trunking')", func(rs *sql.Rows) error {
		var sw, sp string
		if err := rs.Scan(&sw, &sp); err != nil {
			return err
		}
		g := reGbps.FindString(sp)
		if g == "" {
			return nil
		}
		// "64000" (Mb/s) or "64G"
		if len(g) >= 4 {
			g = g[:len(g)-3]
		}
		if out[sw] == nil {
			out[sw] = map[string]bool{}
		}
		out[sw][g] = true
		return nil
	})
	return out, err
}
