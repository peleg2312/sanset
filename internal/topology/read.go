package topology

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// Snapshot is a read-only handle on a topology.db.
type Snapshot struct {
	db *sql.DB

	mu       sync.Mutex
	reclaim  *Reclaim              // cached: a snapshot never changes
	holdings []Holding             // cached, as reclaim
	appGraph *AppGraph             // cached, as reclaim
	sgPorts  map[GroupKey][]string // cached, as reclaim

	swMu     sync.Mutex
	switches []Switch // cached: the flows and switch pages read it on every request
}

// Open opens a snapshot read-only and checks its schema version.
func Open(path string) (*Snapshot, error) {
	db, err := sql.Open("sqlite", "file:"+path+readDSN)
	if err != nil {
		return nil, err
	}
	// Keep the connections (and their page caches) between requests.
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(16)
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
	// Platform behind the device: powermax, powerflex, netapp, or "" (not known).
	// PowerFlex is reached over IP by the ESXi SDC, never through the FC fabric:
	// its rows carry no WWPN and no fabric hop, one row per device.
	Platform string
	// PFSystem, PFPool and PFVolume: the PowerFlex volume behind the device.
	PFSystem, PFPool, PFVolume string
	// NetAppSerial: the ONTAP LUN serial (hex) inside a NetApp NAA, for Harvest's lun_labels.
	NetAppSerial string
	// FabricPolled: at least one MDS switch is polled, so an HBA with no login
	// is really not logged in (false: no switch data at all, the fabric hop is unknown).
	FabricPolled bool
	// ZonesRead: some switch of this HBA's fabric reported its active zoneset,
	// so an empty Targets means "not zoned" rather than "not known".
	ZonesRead bool
}

// Target is one port zoned with a host HBA.
type Target struct {
	WWPN, Switch, SwitchPort, Zone string
	// Array and FEPort: the PowerMax front-end port with this WWPN ("FA-1D:4"), if Unisphere listed it.
	Array, FEPort string
	// Vendor from the WWPN: powermax (Dell EMC OUI or listed by Unisphere), netapp (OUI 00:a0:98), or "".
	Vendor string
}

// wwpnVendor names the storage vendor of a target port from its WWPN.
// NAA type 5 WWPNs carry the OUI in nibbles 2-7 (PowerMax: 5000097...), NAA
// type 2 in bytes 3-5 (ONTAP FC LIFs: 20:xx:00:a0:98:...).
func wwpnVendor(w string) string {
	h := strings.ToLower(strings.ReplaceAll(w, ":", ""))
	switch {
	case len(h) == 16 && h[0] == '5' && h[1:7] == "000097":
		return "powermax"
	case len(h) == 16 && h[0] == '5' && h[1:7] == "00a098", len(h) == 16 && h[0] == '2' && h[4:10] == "00a098":
		return "netapp"
	}
	return ""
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
	out = ipPaths(out)
	if err := s.addFabric(ctx, out); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Targets = targetsFor(&out[i], out[i].Targets)
	}
	return out, nil
}

// ipPaths folds the per-HBA rows of PowerFlex devices into one row per
// device with no WWPN: the SDC reaches PowerFlex over IP, not through an HBA.
func ipPaths(rows []PathRow) []PathRow {
	out := rows[:0]
	seen := map[string]int{}
	for _, r := range rows {
		if r.Platform != "powerflex" {
			out = append(out, r)
			continue
		}
		if i, ok := seen[r.NAA]; ok {
			out[i].HostSeesLUN = out[i].HostSeesLUN || r.HostSeesLUN
			continue
		}
		seen[r.NAA] = len(out)
		r.WWPN = ""
		out = append(out, r)
	}
	return out
}

// targetsFor keeps the zoned ports that can serve this row's device: the
// ports of its PowerMax array, or the NetApp ports for a NetApp LUN. When none
// match (ports not listed, or vendor unknown) every zoned port stays.
func targetsFor(r *PathRow, ts []Target) []Target {
	if len(ts) == 0 || r.Platform == "" {
		return ts
	}
	var keep []Target
	for _, t := range ts {
		v := t.Vendor
		if t.Array != "" {
			v = "powermax"
		}
		if v == r.Platform && (r.Platform != "powermax" || t.Array == "" || r.Array == "" || t.Array == r.Array) {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		return ts
	}
	return keep
}

// addDevice fills the array device and storage groups of each row, once per LUN.
func (s *Snapshot) addDevice(ctx context.Context, rows []PathRow) error {
	done := map[string]*PMVolume{}
	pfs := map[string]*PFVolume{}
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
			rows[i].Platform = "powermax"
			continue
		}
		if sr := NetAppSerial(rows[i].NAA); sr != "" {
			rows[i].Platform, rows[i].NetAppSerial = "netapp", sr
			continue
		}
		if !strings.HasPrefix(strings.ToLower(rows[i].NAA), "eui.") {
			continue
		}
		pf, ok := pfs[rows[i].NAA]
		if !ok {
			var err error
			if pf, err = s.pflexVolume(ctx, rows[i].NAA); err != nil {
				return err
			}
			pfs[rows[i].NAA] = pf
		}
		if pf != nil {
			rows[i].Platform, rows[i].PFSystem, rows[i].PFPool, rows[i].PFVolume = "powerflex", pf.System, pf.Pool, pf.Name
		}
	}
	return nil
}

// NetAppSerial is the ONTAP LUN serial (hex) inside a NetApp device id, or "".
// ONTAP builds the NAA as 600a0980 followed by the hex of the 12-character
// serial, which Harvest exports as lun_labels{serial_hex}.
func NetAppSerial(naa string) string {
	const pre = "naa.600a0980"
	naa = strings.ToLower(naa)
	if !strings.HasPrefix(naa, pre) || len(naa) != len(pre)+24 {
		return ""
	}
	return naa[len(pre):]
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
		if w == "" {
			continue // PowerFlex over IP
		}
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
		r.FabricPolled = len(zonesRead) > 0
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
		if t.Vendor = wwpnVendor(t.WWPN); t.Array != "" {
			t.Vendor = "powermax"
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

const searchMatches = 300

// Search does a prefix match on names, WWPNs and NAAs.
func (s *Snapshot) Search(ctx context.Context, q string, limit int) ([]Hit, error) {
	var terms []string
	for _, t := range strings.Fields(q) {
		terms = append(terms, `"`+strings.ReplaceAll(t, `"`, `""`)+`"*`)
	}
	if len(terms) == 0 {
		return nil, nil
	}
	// Rank only the first searchMatches hits on the name and the first on
	// any column (host, datastore, WWPNs, NAAs): name hits first, then the
	// shortest name (the closest to what was typed). Ranking every match of
	// a short prefix such as "naa.6000" (26k devices) took over 100 ms.
	m := strings.Join(terms, " ")
	// Name hits rank before every other hit, so when the name match alone
	// gives a full page the all-column match cannot change it: skip it. A
	// short ID prefix ("naa.6000") then costs one prefix scan, not three.
	if limit > 0 {
		hits, err := s.nameHits(ctx, "name : ("+m+")")
		if err != nil {
			return nil, err
		}
		if len(hits) >= limit {
			return hits[:limit], nil
		}
	}
	rows, err := s.db.QueryContext(ctx, `
WITH n AS (SELECT rowid AS r FROM search WHERE search MATCH ? LIMIT `+fmt.Sprint(searchMatches)+`),
     a AS (SELECT rowid AS r FROM search WHERE search MATCH ? LIMIT `+fmt.Sprint(searchMatches)+`)
SELECT kind, ref, name FROM search WHERE rowid IN (SELECT r FROM n UNION SELECT r FROM a)
ORDER BY rowid NOT IN (SELECT r FROM n), length(name), name LIMIT ?`, "name : ("+m+")", m, limit)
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

// nameHits returns the first searchMatches hits of a name match, in the
// order Search ranks them: the shortest name first, then by name (SQLite's
// length() counts characters, its BINARY collation compares bytes).
func (s *Snapshot) nameHits(ctx context.Context, match string) ([]Hit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, ref, name FROM search WHERE search MATCH ? LIMIT `+fmt.Sprint(searchMatches), match)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		li, lj := utf8.RuneCountInString(out[i].Name), utf8.RuneCountInString(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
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
