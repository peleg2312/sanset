package topology

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// Snapshot is a read-only handle on a topology.db.
type Snapshot struct{ db *sql.DB }

// Open opens a snapshot read-only and checks its schema version.
func Open(path string) (*Snapshot, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	var v string
	if err := db.QueryRow("SELECT value FROM meta WHERE key='schema_version'").Scan(&v); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if v != fmt.Sprint(SchemaVersion) {
		db.Close()
		return nil, fmt.Errorf("open %s: schema %s, this build reads %d", path, v, SchemaVersion)
	}
	return &Snapshot{db: db}, nil
}

// Close releases the file.
func (s *Snapshot) Close() error { return s.db.Close() }

// PathRow is one hop set of a VM's path to one device through one HBA.
type PathRow struct {
	VM, VC, Host, Cluster, FI, WWPN, NAA, Via, LUNKind string
	HostSeesLUN                                        bool
}

// VMPath returns every VM → host → HBA → device row for one VM.
func (s *Snapshot) VMPath(ctx context.Context, vc, vm string) ([]PathRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT v.name, c.name, h.name, COALESCE(h.cluster,''), COALESCE(h.fi,''), p.wwpn, l.naa, p.via, l.kind, p.host_sees_lun
FROM vms v
JOIN vcenters c ON c.id = v.vc_id
JOIN vm_paths p ON p.vm_id = v.id
JOIN hosts h ON h.id = p.host_id
JOIN luns l ON l.id = p.lun_id
WHERE c.name = ? AND v.name = ?
ORDER BY p.via, l.naa, p.wwpn`, vc, vm)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PathRow
	for rows.Next() {
		var r PathRow
		if err := rows.Scan(&r.VM, &r.VC, &r.Host, &r.Cluster, &r.FI, &r.WWPN, &r.NAA, &r.Via, &r.LUNKind, &r.HostSeesLUN); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LUNUsers answers "can I remove this LUN": every VM that reaches it, and how.
func (s *Snapshot) LUNUsers(ctx context.Context, naa string) (kind string, vms []string, err error) {
	var id int64
	if err = s.db.QueryRowContext(ctx, "SELECT id, kind FROM luns WHERE naa = ?", naa).Scan(&id, &kind); err != nil {
		return "", nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT c.name || '/' || v.name FROM vm_paths p
JOIN vms v ON v.id = p.vm_id JOIN vcenters c ON c.id = v.vc_id
WHERE p.lun_id = ? ORDER BY 1`, id)
	if err != nil {
		return kind, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return kind, nil, err
		}
		vms = append(vms, n)
	}
	return kind, vms, rows.Err()
}

// Hit is one search result.
type Hit struct{ Kind, Ref, Name string }

// Search does a prefix match on names, WWPNs and NAAs.
func (s *Snapshot) Search(ctx context.Context, q string, limit int) ([]Hit, error) {
	var terms []string
	for _, t := range strings.Fields(q) {
		terms = append(terms, `"`+strings.ReplaceAll(t, `"`, `""`)+`"*`)
	}
	if len(terms) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT kind, ref, name FROM search WHERE search MATCH ? ORDER BY rank LIMIT ?", strings.Join(terms, " "), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.Kind, &h.Ref, &h.Name); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// IssueCounts returns how many of each data problem the build found.
func (s *Snapshot) IssueCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT kind, count(*) FROM issues GROUP BY kind")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}
