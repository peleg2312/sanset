package topology

import (
	"context"
	"database/sql"
)

// SourceObjects says which source reports each array: PowerMax array serial
// to Unisphere source name, PowerFlex system name to PowerFlex source name.
// MDS sources are named after their switch, so switches need no map.
type SourceObjects struct {
	Arrays    map[string]string
	PowerFlex map[string]string
	// ONTAP: NetApp cluster name to "harvest" (Harvest reports them all).
	ONTAP map[string]string
}

// SourceObjects reads the maps (two small GROUP BY queries).
func (s *Snapshot) SourceObjects(ctx context.Context) (*SourceObjects, error) {
	out := &SourceObjects{Arrays: map[string]string{}, PowerFlex: map[string]string{}, ONTAP: map[string]string{}}
	for q, m := range map[string]map[string]string{
		"SELECT array, min(source) FROM pmax_volumes GROUP BY array":                                   out.Arrays,
		"SELECT system, min(source) FROM pflex_volumes GROUP BY system":                                out.PowerFlex,
		"SELECT cluster, 'harvest' FROM ontap_volumes UNION SELECT cluster, 'harvest' FROM ontap_luns": out.ONTAP,
	} {
		err := s.each(ctx, q, func(rs *sql.Rows) error {
			var k, v string
			if err := rs.Scan(&k, &v); err != nil {
				return err
			}
			m[k] = v
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
