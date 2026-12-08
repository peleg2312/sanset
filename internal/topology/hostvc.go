package topology

import (
	"context"
	"strings"
)

// HostRefs maps each ESXi host's short name (lower case, no domain), as
// syslog names it, to its ref "vc/name" for the host page. A short name
// found twice (two vCenters) maps to "": the caller cannot pick one.
func (s *Snapshot) HostRefs(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.name, h.name FROM hosts h JOIN vcenters c ON c.id = h.vc_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var vc, h string
		if err := rows.Scan(&vc, &h); err != nil {
			return nil, err
		}
		k := strings.ToLower(h)
		if i := strings.IndexByte(k, '.'); i > 0 {
			k = k[:i]
		}
		ref := vc + "/" + h
		if _, dup := out[k]; dup {
			ref = ""
		}
		out[k] = ref
	}
	return out, rows.Err()
}
