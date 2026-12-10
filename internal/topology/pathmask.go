package topology

import (
	"context"
	"database/sql"
	"slices"
	"sort"
	"strings"
)

// maskPaths keeps, on each PowerMax row, only the zoned array ports in the
// port groups of its device's masking views (as impact judges lanes); the
// zoned ports outside them move to Unmasked. A row whose device has no known
// masking view keeps every zoned port (judged by zoning alone, as impact).
func (s *Snapshot) maskPaths(ctx context.Context, rows []PathRow) error {
	m, err := s.maskingForRows(ctx, rows)
	if err != nil || m == nil {
		return err
	}
	for i := range rows {
		r := &rows[i]
		if r.Platform != "powermax" || r.WWPN == "" || len(r.Targets) == 0 {
			continue
		}
		ps := m.portsOf(r.Array, r.StorageGroups, r.WWPN)
		if !ps.ok {
			continue
		}
		var in, out []Target
		for _, t := range r.Targets {
			if ps.ports[t.WWPN] {
				in = append(in, t)
			} else {
				out = append(out, t)
			}
		}
		r.Targets, r.Unmasked = in, out
		r.PortGroups = splitKey(ps.key)
	}
	return nil
}

// splitKey lists the port group names of a portSet key (sorted, joined by ",").
func splitKey(k string) []string {
	if k == "" {
		return nil
	}
	return slices.Compact(strings.Split(k, ","))
}

// maskingForRows reads the masking of the arrays and storage groups of rows
// only (a VM page reads a few views, not every array's). nil when none of
// their arrays had its masking read.
func (s *Snapshot) maskingForRows(ctx context.Context, rows []PathRow) (*maskData, error) {
	sgs := map[string]map[string]bool{} // array -> storage groups on the path
	for _, r := range rows {
		if r.Platform != "powermax" || r.Array == "" || r.WWPN == "" {
			continue
		}
		if sgs[r.Array] == nil {
			sgs[r.Array] = map[string]bool{}
		}
		for _, g := range r.StorageGroups {
			sgs[r.Array][g] = true
		}
	}
	if len(sgs) == 0 {
		return nil, nil
	}
	arrays := make([]string, 0, len(sgs))
	for a := range sgs {
		arrays = append(arrays, a)
	}
	sort.Strings(arrays)
	m := &maskData{read: map[string]bool{}, views: map[string][]mview{}, pg: map[string]map[string]bool{},
		ig: map[string]map[string]bool{}, memo: map[string]portSet{}}
	if err := s.eachIn(ctx, "SELECT array FROM pmax_masking_read WHERE array IN (%s)", arrays, func(rs *sql.Rows) error {
		var a string
		if err := rs.Scan(&a); err != nil {
			return err
		}
		m.read[a] = true
		return nil
	}); err != nil || len(m.read) == 0 {
		return nil, err
	}
	pgs, igs := map[[2]string]bool{}, map[[2]string]bool{}
	if err := s.eachIn(ctx, "SELECT array, name, sg, pg, ig FROM pmax_mviews WHERE array IN (%s) ORDER BY array, name", arrays, func(rs *sql.Rows) error {
		var a, sg string
		var v mview
		if err := rs.Scan(&a, &v.name, &sg, &v.pg, &v.ig); err != nil {
			return err
		}
		if !sgs[a][sg] {
			return nil
		}
		m.views[a+"\x00"+sg] = append(m.views[a+"\x00"+sg], v)
		pgs[[2]string{a, v.pg}] = true
		igs[[2]string{a, v.ig}] = true
		return nil
	}); err != nil {
		return nil, err
	}
	set := func(q string, keys map[[2]string]bool, into map[string]map[string]bool) error {
		for k := range keys {
			err := s.each(ctx, q, func(rs *sql.Rows) error {
				var w string
				if err := rs.Scan(&w); err != nil {
					return err
				}
				g := k[0] + "\x00" + k[1]
				if into[g] == nil {
					into[g] = map[string]bool{}
				}
				into[g][w] = true
				return nil
			}, k[0], k[1])
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := set("SELECT wwpn FROM pmax_pg_ports WHERE array = ? AND pg = ? AND wwpn IS NOT NULL", pgs, m.pg); err != nil {
		return nil, err
	}
	if err := set("SELECT wwpn FROM pmax_ig_wwpns WHERE array = ? AND ig = ?", igs, m.ig); err != nil {
		return nil, err
	}
	if s.hasTable(ctx, "pmax_pg_ip") {
		m.ip = map[string]bool{}
		if err := s.eachIn(ctx, "SELECT array, pg FROM pmax_pg_ip WHERE array IN (%s)", arrays, func(rs *sql.Rows) error {
			var a, g string
			if err := rs.Scan(&a, &g); err != nil {
				return err
			}
			m.ip[a+"\x00"+g] = true
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return m, nil
}
