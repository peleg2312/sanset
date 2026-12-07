package topology

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
)

// Snapshot is a read-only handle on a topology.db.
type Snapshot struct {
	db *sql.DB

	mu      sync.Mutex
	reclaim *Reclaim // cached: a snapshot never changes
}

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
	// Fabric hop, from the MDS FLOGI database. Empty when the HBA is not logged in to a polled switch.
	Fabric, Switch, SwitchPort string
	VSAN                       int
	// Targets are the WWPNs zoned with this HBA (array ports), with where they log in.
	Targets []Target
	// UCSDomain and FISide: the fabric interconnect carrying this vHBA (from UCS), if known.
	UCSDomain, FISide string
	// Array, Device and StorageGroups: the PowerMax device behind the LUN, if Unisphere knows it.
	Array, Device string
	StorageGroups []string
	// ZonesRead: some switch of this HBA's fabric reported its active zoneset,
	// so an empty Targets means "not zoned" rather than "not known".
	ZonesRead bool
}

// Target is one port zoned with a host HBA.
type Target struct {
	WWPN, Switch, SwitchPort, Zone string
	// Array and FEPort: the PowerMax front-end port with this WWPN ("FA-1D:4"), if Unisphere listed it.
	Array, FEPort string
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.addDevice(ctx, out); err != nil {
		return nil, err
	}
	return out, s.addFabric(ctx, out)
}

// addDevice fills the array device and storage groups of each row, once per LUN.
func (s *Snapshot) addDevice(ctx context.Context, rows []PathRow) error {
	done := map[string]*PMVolume{}
	for i := range rows {
		v, ok := done[rows[i].NAA]
		if !ok {
			var err error
			if v, err = s.pmaxVolume(ctx, rows[i].NAA); err != nil {
				return err
			}
			done[rows[i].NAA] = v
		}
		if v != nil {
			rows[i].Array, rows[i].Device, rows[i].StorageGroups = v.Array, v.Device, v.StorageGroups
		}
	}
	return nil
}

// addFabric fills the MDS hop and zoned targets of each row, once per HBA.
func (s *Snapshot) addFabric(ctx context.Context, rows []PathRow) error {
	type hop struct {
		fabric, sw, port string
		domain, fi       string
		vsan             int
		targets          []Target
	}
	done := map[string]*hop{}
	zonesRead := map[string]bool{}
	zr, err := s.db.QueryContext(ctx, "SELECT fabric, max(zones_read) FROM switches GROUP BY fabric")
	if err != nil {
		return err
	}
	for zr.Next() {
		var f string
		var r bool
		if err := zr.Scan(&f, &r); err != nil {
			zr.Close()
			return err
		}
		zonesRead[f] = r
	}
	zr.Close()
	for i := range rows {
		w := rows[i].WWPN
		h, ok := done[w]
		if !ok {
			h = &hop{}
			done[w] = h
			err := s.db.QueryRowContext(ctx, `SELECT fabric, switch, port, COALESCE(vsan,0) FROM fabric_logins WHERE wwpn = ? ORDER BY switch, port LIMIT 1`, w).
				Scan(&h.fabric, &h.sw, &h.port, &h.vsan)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			err = s.db.QueryRowContext(ctx, "SELECT domain, fi FROM ucs_vhbas WHERE wwpn = ?", w).Scan(&h.domain, &h.fi)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			if h.targets, err = s.zonedWith(ctx, w); err != nil {
				return err
			}
		}
		r := &rows[i]
		r.Fabric, r.Switch, r.SwitchPort, r.VSAN, r.Targets = h.fabric, h.sw, h.port, h.vsan, h.targets
		r.ZonesRead = h.sw != "" && zonesRead[h.fabric]
		r.UCSDomain, r.FISide = h.domain, h.fi
	}
	return nil
}

// zonedWith lists the non-host WWPNs that share an active zone with wwpn.
func (s *Snapshot) zonedWith(ctx context.Context, wwpn string) ([]Target, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT m2.wwpn, COALESCE(fl.switch,''), COALESCE(fl.port,''), MIN(z.name), COALESCE(pp.array,''), COALESCE(pp.port,'')
FROM zone_members m1
JOIN zone_members m2 ON m2.zone_id = m1.zone_id AND m2.wwpn != m1.wwpn
JOIN zones z ON z.id = m1.zone_id
LEFT JOIN fabric_logins fl ON fl.wwpn = m2.wwpn
LEFT JOIN pmax_ports pp ON pp.wwpn = m2.wwpn
WHERE m1.wwpn = ? AND NOT EXISTS (SELECT 1 FROM hbas h WHERE h.wwpn = m2.wwpn)
GROUP BY m2.wwpn ORDER BY m2.wwpn`, wwpn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Target
	for rows.Next() {
		var t Target
		if err := rows.Scan(&t.WWPN, &t.Switch, &t.SwitchPort, &t.Zone, &t.Array, &t.FEPort); err != nil {
			return nil, err
		}
		out = append(out, t)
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
