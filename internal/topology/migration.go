package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
)

// Migration wave tracker, topology half (docs/migration.md): which array
// each device is on (now, and for devices gone since, from their recorded
// history), every VM that touches the arrays of a migration now or did since
// it started (its devices now and its recorded deltas, docs/time-machine.md),
// the PVs on them, and the path health of VMs on the new arrays.

// ArrayKey names an array across platforms: "powermax/000197900412",
// "ontap/ntap-01", "powerflex/pflex-dc1", "vast/vast-01".
func ArrayKey(platform, name string) string { return platform + "/" + name }

// DeviceArrays maps every device NAA to its array key: the devices in the
// topology now, and devices removed since whose last state the per-object
// history kept ("array" field). Meant to be cached per snapshot.
func (s *Snapshot) DeviceArrays(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	qs := []struct{ plat, q string }{
		{PlatPowerMax, `SELECT naa, array FROM pmax_volumes WHERE naa IS NOT NULL AND naa != ''`},
		{PlatONTAP, `SELECT l.naa, o.cluster FROM ontap_luns o JOIN luns l ON l.id = o.lun_id`},
		{PlatPowerFlex, `SELECT l.naa, p.system FROM pflex_volumes p JOIN luns l ON l.id = p.lun_id`},
	}
	if s.hasTable(ctx, "vast_volumes") {
		qs = append(qs, struct{ plat, q string }{PlatVAST, `SELECT l.naa, v.cluster FROM vast_volumes v JOIN luns l ON l.id = v.lun_id`})
	}
	if s.hasTable(ctx, "obj_history") {
		// Removed devices first, so the current mapping wins for a NAA in both.
		err := s.each(ctx, `SELECT substr(ref, 5), state FROM obj_history WHERE ref LIKE 'lun:%' AND state LIKE '%"array"%' ORDER BY until`, func(rs *sql.Rows) error {
			var naa, st string
			if err := rs.Scan(&naa, &st); err != nil {
				return err
			}
			var old ObjState
			if json.Unmarshal([]byte(st), &old) != nil {
				return nil
			}
			if k := arrayOfField(old[fArray]); k != "" {
				out[naa] = k
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for _, x := range qs {
		err := s.each(ctx, x.q, func(rs *sql.Rows) error {
			var naa, name string
			if err := rs.Scan(&naa, &name); err != nil {
				return err
			}
			out[naa] = ArrayKey(x.plat, name)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// arrayOfField reads the time machine's "array" field of a device
// ("PowerMax 000197900412 device 00123", "NetApp ntap-01 svm/vol/lun",
// "PowerFlex pflex-dc1 volume v1") as an array key; "" when it does not parse.
func arrayOfField(v string) string {
	f := strings.Fields(v)
	if len(f) < 2 {
		return ""
	}
	switch f[0] {
	case "PowerMax":
		return ArrayKey(PlatPowerMax, f[1])
	case "NetApp":
		return ArrayKey(PlatONTAP, f[1])
	case "PowerFlex":
		return ArrayKey(PlatPowerFlex, f[1])
	}
	return ""
}

// MigVM is one VM of a migration: its state now and its recorded deltas.
type MigVM struct {
	Key    string // vc/name
	Now    ObjState
	Deltas []Delta // newest first
}

// MigDevices is the device list of a VM state: its datastores' devices and its RDMs.
func MigDevices(st ObjState) []string {
	var out []string
	for _, f := range []string{fDevices, fRDMs} {
		for _, n := range strings.Split(st[f], ", ") {
			if n = strings.TrimSpace(n); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

// MigExists says whether the VM existed in the state.
func MigExists(st ObjState) bool { return st[fExists] != "no" }

// MigField reads a field of a VM state: "host", "cluster", "datastores".
func MigField(st ObjState, f string) string { return st[f] }

// MigrationVMs lists the VMs that touch one of naas now, or whose recorded
// state since `since` (RFC 3339 UTC) did. history is the oldest time the
// per-object history covers ("" when the snapshot keeps none).
func (s *Snapshot) MigrationVMs(ctx context.Context, naas []string, since string) (vms map[string]*MigVM, history string, err error) {
	vms = map[string]*MigVM{}
	want := map[string]bool{}
	for _, n := range naas {
		want[n] = true
	}
	r := &stateReader{ctx: ctx, db: s.db}
	ids := decomJSON(naas)
	dsVMs := `SELECT vd.vm_id FROM vm_datastores vd JOIN ds_devices dd ON dd.ds_id = vd.ds_id WHERE dd.naa IN (SELECT value FROM json_each(?))`
	if !s.hasTable(ctx, "vm_datastores") {
		dsVMs = `SELECT v2.id FROM vms v2 JOIN ds_devices dd ON dd.ds_id = v2.datastore_id WHERE dd.naa IN (SELECT value FROM json_each(?))`
	}
	cur := r.vmStates(&filter{"v.id IN (" + dsVMs + ` UNION SELECT x.vm_id FROM vm_rdms x JOIN luns l ON l.id = x.lun_id WHERE l.naa IN (SELECT value FROM json_each(?)))`, []any{ids, ids}})
	if r.err != nil {
		return nil, "", r.err
	}
	for k, rec := range cur {
		vms[k] = &MigVM{Key: k, Now: rec.f}
	}
	if !s.hasTable(ctx, "obj_history") {
		return vms, "", nil
	}
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key='obj_history_from'").Scan(&history)
	deltas := map[string][]Delta{}
	touched := map[string]bool{}
	err = s.each(ctx, `SELECT substr(ref, 4), until, since, state FROM obj_history WHERE ref LIKE 'vm:%' AND until > ?
AND (state LIKE '%"devices"%' OR state LIKE '%"rdms"%' OR state LIKE '%"exists"%' OR state LIKE '%"host"%' OR state LIKE '%"cluster"%')
ORDER BY ref, until DESC`, func(rs *sql.Rows) error {
		var key, st string
		var d Delta
		if err := rs.Scan(&key, &d.Until, &d.Since, &st); err != nil {
			return err
		}
		if json.Unmarshal([]byte(st), &d.Old) != nil {
			return nil
		}
		deltas[key] = append(deltas[key], d)
		for _, n := range MigDevices(d.Old) {
			if want[n] {
				touched[key] = true
			}
		}
		return nil
	}, since)
	if err != nil {
		return nil, "", err
	}
	var missing []string
	for k := range touched {
		if vms[k] == nil {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		got := chunked(missing, func(f *filter) map[string]*objRec { return r.vmStates(f) }, "(c.name, v.name)")
		if r.err != nil {
			return nil, "", r.err
		}
		for _, k := range missing {
			m := &MigVM{Key: k, Now: ObjState{fExists: "no"}}
			if rec := got[k]; rec != nil {
				m.Now = rec.f
			}
			vms[k] = m
		}
	}
	for k, m := range vms {
		m.Deltas = deltas[k]
	}
	return vms, history, nil
}

// PVPlace is one OpenShift PV and the array it sits on.
type PVPlace struct {
	Cluster, Name, Claim, Namespace string
	Array                           string // array key; "" when not known
	Device                          string `json:",omitempty"`
}

// PVArrays places every OpenShift PV on its array: by device NAA (FC,
// Trident SAN), PowerFlex volume, Trident ONTAP volume (by name, when one
// cluster has it) or VAST.
func (s *Snapshot) PVArrays(ctx context.Context, devArr map[string]string) ([]PVPlace, error) {
	if !s.hasTable(ctx, "ocp_pvs") {
		return nil, nil
	}
	onVol := map[string]string{} // ONTAP volume name -> cluster ("" when two clusters have it)
	if err := s.each(ctx, "SELECT name, cluster FROM ontap_volumes", func(rs *sql.Rows) error {
		var n, c string
		if err := rs.Scan(&n, &c); err != nil {
			return err
		}
		if old, ok := onVol[n]; ok && old != c {
			onVol[n] = ""
		} else {
			onVol[n] = c
		}
		return nil
	}); err != nil {
		return nil, err
	}
	vastPV := map[int64]string{}
	if s.hasTable(ctx, "ocp_vast") {
		if err := s.each(ctx, "SELECT pv, COALESCE(cluster,'') FROM ocp_vast", func(rs *sql.Rows) error {
			var id int64
			var c string
			if err := rs.Scan(&id, &c); err != nil {
				return err
			}
			vastPV[id] = c
			return nil
		}); err != nil {
			return nil, err
		}
	}
	var out []PVPlace
	err := s.each(ctx, `SELECT p.id, p.cluster, p.name, COALESCE(p.claim,''), COALESCE(l.naa,''), COALESCE(f.system,''), COALESCE(f.name,''), COALESCE(p.ontap_volume,'')
FROM ocp_pvs p LEFT JOIN luns l ON l.id = p.lun_id LEFT JOIN pflex_volumes f ON f.id = p.pflex_volume ORDER BY p.cluster, p.claim, p.name`, func(rs *sql.Rows) error {
		var id int64
		var pv PVPlace
		var naa, sys, vol, onv string
		if err := rs.Scan(&id, &pv.Cluster, &pv.Name, &pv.Claim, &naa, &sys, &vol, &onv); err != nil {
			return err
		}
		if ns, _, ok := strings.Cut(pv.Claim, "/"); ok {
			pv.Namespace = ns
		}
		switch {
		case sys != "":
			pv.Array, pv.Device = ArrayKey(PlatPowerFlex, sys), vol
		case naa != "" && devArr[naa] != "":
			pv.Array, pv.Device = devArr[naa], naa
		case onv != "" && onVol[onv] != "":
			pv.Array, pv.Device = ArrayKey(PlatONTAP, onVol[onv]), onv
		case vastPV[id] != "":
			pv.Array = ArrayKey(PlatVAST, vastPV[id])
		}
		out = append(out, pv)
		return nil
	})
	return out, err
}

// MigPath is the path health of one VM to its devices on the new arrays.
type MigPath struct {
	Devices  int      // its devices on the new arrays
	Unseen   int      // of those, devices its host does not see
	MinPaths *int     `json:",omitempty"` // fewest paths to one of them (multipath record); nil: no record
	Dead     int      // dead paths
	Fabrics  []string `json:",omitempty"` // fabrics where an HBA of its host is logged in and zoned to a new array port
	FC       bool     // the new devices are reached over FC (PowerMax, NetApp)
	Zoning   bool     // zones and logins were read (at least one switch)
}

// MigrationPaths reads the path health of VMs (vc/name) to the devices naas
// (the new arrays' devices), whose FC ports are ports (lower-case WWPNs).
func (s *Snapshot) MigrationPaths(ctx context.Context, vms []string, naas []string, ports []string) (map[string]*MigPath, error) {
	out := map[string]*MigPath{}
	if len(vms) == 0 {
		return out, nil
	}
	type hostLUN struct {
		vm        string
		host, lun int64
	}
	var rows []hostLUN
	hostSet := map[int64]bool{}
	for i := 0; i < len(vms); i += tmChunk {
		chunk := vms[i:min(i+tmChunk, len(vms))]
		args := make([]any, 0, 2*len(chunk)+1)
		for _, k := range chunk {
			vc, name, _ := strings.Cut(k, "/")
			args = append(args, vc, name)
		}
		args = append(args, decomJSON(naas))
		vals := strings.TrimSuffix(strings.Repeat("(?,?),", len(chunk)), ",")
		err := s.each(ctx, `SELECT DISTINCT c.name || '/' || v.name, COALESCE(v.host_id,0), l.id FROM vms v JOIN vcenters c ON c.id = v.vc_id
JOIN vm_paths p ON p.vm_id = v.id JOIN luns l ON l.id = p.lun_id
WHERE (c.name, v.name) IN (VALUES `+vals+`) AND l.naa IN (SELECT value FROM json_each(?))`, func(rs *sql.Rows) error {
			var x hostLUN
			if err := rs.Scan(&x.vm, &x.host, &x.lun); err != nil {
				return err
			}
			rows = append(rows, x)
			hostSet[x.host] = true
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
	}
	// Devices that reach a VM only through its datastore list or RDMs (no FC path row, e.g. PowerFlex over IP).
	var hosts []int64
	for h := range hostSet {
		hosts = append(hosts, h)
	}
	type hl struct{ host, lun int64 }
	seen := map[hl]bool{}
	paths := map[hl][2]int{} // paths, dead (-1 paths: no record)
	err := s.each(ctx, `SELECT hl.host_id, hl.lun_id, COALESCE(m.paths,-1), COALESCE(m.dead,0) FROM host_luns hl LEFT JOIN mp_profiles m ON m.id = hl.mp
WHERE hl.host_id IN (SELECT value FROM json_each(?))`, func(rs *sql.Rows) error {
		var k hl
		var p, d int
		if err := rs.Scan(&k.host, &k.lun, &p, &d); err != nil {
			return err
		}
		seen[k] = true
		paths[k] = [2]int{p, d}
		return nil
	}, decomJSON(hosts))
	if err != nil {
		return nil, err
	}
	var nSw int
	_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM switches").Scan(&nSw)
	fab := map[int64][]string{}
	if len(ports) > 0 && nSw > 0 {
		err = s.each(ctx, `SELECT DISTINCT b.host_id, l.fabric FROM hbas b JOIN fabric_logins l ON l.wwpn = b.wwpn
JOIN zone_members m1 ON m1.wwpn = b.wwpn JOIN zone_members m2 ON m2.zone_id = m1.zone_id
WHERE b.host_id IN (SELECT value FROM json_each(?)) AND lower(m2.wwpn) IN (SELECT value FROM json_each(?))
AND EXISTS (SELECT 1 FROM fabric_logins t WHERE t.wwpn = m2.wwpn) ORDER BY l.fabric`, func(rs *sql.Rows) error {
			var h int64
			var f string
			if err := rs.Scan(&h, &f); err != nil {
				return err
			}
			fab[h] = append(fab[h], f)
			return nil
		}, decomJSON(hosts), decomJSON(ports))
		if err != nil {
			return nil, err
		}
	}
	for _, x := range rows {
		m := out[x.vm]
		if m == nil {
			m = &MigPath{FC: len(ports) > 0, Zoning: nSw > 0, Fabrics: fab[x.host]}
			out[x.vm] = m
		}
		m.Devices++
		k := hl{x.host, x.lun}
		if !seen[k] {
			m.Unseen++
			continue
		}
		if p := paths[k]; p[0] >= 0 {
			if m.MinPaths == nil || p[0] < *m.MinPaths {
				v := p[0]
				m.MinPaths = &v
			}
			m.Dead += p[1]
		}
	}
	return out, nil
}
