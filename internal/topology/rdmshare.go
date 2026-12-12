package topology

import (
	"context"
	"strings"
)

// LUNRDMVMCounts is how many VMs map each LUN as a raw device (2 or more: a
// disk shared by a guest cluster, such as WSFC, whose nodes reserve it by
// design). LUNs not in the snapshot are absent.
func (s *Snapshot) LUNRDMVMCounts(ctx context.Context, naas []string) (map[string]int, error) {
	out := map[string]int{}
	if len(naas) == 0 {
		return out, nil
	}
	var args []any
	for _, n := range naas {
		args = append(args, strings.ToLower(n))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT naa, rdm_vm_count FROM luns WHERE naa IN (`+marks(len(naas))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		var c int
		if err := rows.Scan(&n, &c); err != nil {
			return nil, err
		}
		out[n] = c
	}
	return out, rows.Err()
}
