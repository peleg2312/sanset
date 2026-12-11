package topology

import (
	"context"
	"errors"
	"strings"
)

// Rows runs one read-only SELECT on the snapshot and returns each row as
// column -> value (string, int64, float64 or nil). It is for the object pages
// (internal/api/obj_*.go), which read a handful of rows about one object; the
// list pages keep their own typed queries.
func (s *Snapshot) Rows(ctx context.Context, q string, args ...any) ([]map[string]any, error) {
	if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(q)), "SELECT") && !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(q)), "WITH") {
		return nil, errors.New("topology: Rows takes a SELECT only")
	}
	rs, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	cols, err := rs.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for rs.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				m[c] = string(b)
			} else {
				m[c] = vals[i]
			}
		}
		out = append(out, m)
	}
	return out, rs.Err()
}

// HasTable says whether the snapshot has the table (older snapshots lack newer tables).
func (s *Snapshot) HasTable(ctx context.Context, name string) bool { return s.hasTable(ctx, name) }

// HasColumn says whether the snapshot's table has the column.
func (s *Snapshot) HasColumn(ctx context.Context, table, col string) bool {
	return s.hasColumn(ctx, table, col)
}
