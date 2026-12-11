package topology

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
)

// The LUN list's default view is sorted by a live number (latency, IOPS) or
// by size, so every new filter text asks for every matching LUN in order.
// Through SQLite that is a scan of all ~80k LUNs per keystroke: 100-270 ms
// at full scale (measured), over the 150 ms page budget. lunIndex keeps the
// few columns those orders and the common filters (text, kind) need in
// memory, read once per snapshot, so a new filter costs a few milliseconds.
// Filters it does not cover (array, groups, PowerFlex volume, NAA lists,
// row ids) still go to SQLite.

// lunIdxRow is one LUN's sort and filter keys.
type lunIdxRow struct {
	naa, array, group, kind, q string
	sys, vol                   string
	dev                        string // array/device of its PowerMax device
	noHosts                    bool
	size                       int64
}

// lunIndex is every LUN in NAA order (SQLite's BINARY order, the same as Go's).
func (s *Snapshot) lunIndex(ctx context.Context) ([]lunIdxRow, error) {
	s.lunMu.Lock()
	defer s.lunMu.Unlock()
	if s.lunIdx != nil {
		return s.lunIdx, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT naa, pm_array, pm_group, kind, q, rdm_no_hosts, size_bytes, sys, vol, COALESCE((SELECT m.array || '/' || m.dev_id FROM pmax_volumes m WHERE m.lun_id = l.id ORDER BY m.array = l.pm_array DESC, m.id LIMIT 1), '') FROM luns l WHERE "+notExcludedSQL+" AND l.id NOT IN "+snapLUNs+" ORDER BY naa")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []lunIdxRow{}
	for rows.Next() {
		var r lunIdxRow
		if err := rows.Scan(&r.naa, &r.array, &r.group, &r.kind, &r.q, &r.noHosts, &r.size, &r.sys, &r.vol, &r.dev); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.lunIdx = out
	return out, nil
}

// lunIndexKinds are the kinds lunMatcher knows: the stored ones and stale_rdm.
// Any other kind (a filter added later, such as a group of kinds) goes to SQLite.
var lunIndexKinds = map[string]bool{"": true, "datastore": true, "rdm": true, "conflict": true, "unused": true, KindNoHost: true, KindNoNAA: true, "stale_rdm": true}

// lunIndexed reports whether lunIndex can answer f: text and a known kind,
// nothing else. Fails closed: a field added to LUNFilter later makes the
// filter go to SQLite until lunMatcher learns it.
func lunIndexed(f LUNFilter) bool {
	if !lunIndexKinds[f.Kind] {
		return false
	}
	rest := f
	rest.Q, rest.Kind = "", ""
	return reflect.DeepEqual(rest, LUNFilter{})
}

// lunMatcher is lunWhere's text and kind conditions for one row. q is
// lower-cased by SQLite (ASCII) and the needle by strings.ToLower, so a
// plain substring test is what LIKE '%needle%' does on them.
func lunMatcher(f LUNFilter) func(r *lunIdxRow) bool {
	needle := strings.ToLower(strings.TrimSpace(f.Q))
	return func(r *lunIdxRow) bool {
		switch {
		case f.Kind == "stale_rdm":
			if !r.noHosts {
				return false
			}
		case f.Kind != "":
			if r.kind != f.Kind {
				return false
			}
		}
		return f.Q == "" || strings.Contains(r.q, needle)
	}
}

// lunKeysIndexed is LUNKeys from the index.
func (s *Snapshot) lunKeysIndexed(ctx context.Context, f LUNFilter) ([]LUNKey, error) {
	idx, err := s.lunIndex(ctx)
	if err != nil {
		return nil, err
	}
	match := lunMatcher(f)
	var out []LUNKey
	for i := range idx {
		if r := &idx[i]; match(r) {
			out = append(out, LUNKey{NAA: r.naa, Array: r.array, Group: r.group, Sys: r.sys, Vol: r.vol, Dev: r.dev})
		}
	}
	return out, nil
}

// lunOrderIndexed is LUNOrder from the index: by size or first storage
// group, ties by NAA, every key descending with "-" (orderBy).
func (s *Snapshot) lunOrderIndexed(ctx context.Context, f LUNFilter, sort string) ([]string, error) {
	idx, err := s.lunIndex(ctx)
	if err != nil {
		return nil, err
	}
	match := lunMatcher(f)
	var sel []*lunIdxRow
	for i := range idx {
		if r := &idx[i]; match(r) {
			sel = append(sel, r)
		}
	}
	key := strings.TrimPrefix(sort, "-")
	slices.SortStableFunc(sel, func(a, b *lunIdxRow) int {
		c := 0
		if key == "size" {
			c = cmp.Compare(a.size, b.size)
		} else {
			c = cmp.Compare(a.group, b.group)
		}
		if c == 0 {
			c = cmp.Compare(a.naa, b.naa)
		}
		if strings.HasPrefix(sort, "-") {
			c = -c
		}
		return c
	})
	if len(sel) == 0 {
		return nil, nil
	}
	out := make([]string, len(sel))
	for i, r := range sel {
		out[i] = r.naa
	}
	return out, nil
}
