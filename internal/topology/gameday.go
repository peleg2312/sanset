package topology

import (
	"context"
	"database/sql"
	"strings"
)

// ZoneSet is the active zoneset a zone was read from ("" when not known),
// for the game day commands (docs/gamedays.md).
func (s *Snapshot) ZoneSet(ctx context.Context, fabric string, vsan int, zone string) string {
	var zs string
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(zoneset,'') FROM zones WHERE name = ? AND vsan = ? AND (fabric = ? OR ? = '') ORDER BY zoneset DESC LIMIT 1`,
		zone, vsan, fabric, fabric).Scan(&zs)
	return zs
}

// ShareRow is one thing that shares a container with a game's VM: another VM
// on its host, another LUN in its NetApp volume, another device in its
// PowerMax storage group, another volume in its PowerFlex pool, or one of
// its own disks. Obj is what the player names; VM is a VM that uses it.
type ShareRow struct {
	Obj, VC, VM, NAA, Datastore, Container string
}

// GameShares lists what shares the kind's container with the VM (vc/name)
// and its device naa: the candidates a game day's root can be. Rows with
// the game's own VM or device are left out (except kind "own-disk").
func (s *Snapshot) GameShares(ctx context.Context, kind, vc, name, naa string, limit int) ([]ShareRow, error) {
	if limit <= 0 {
		limit = 60
	}
	// a VM that uses each LUN (the first by name), its datastore when the LUN is one
	const user = `(SELECT c2.name || '|' || v2.name || '|' || COALESCE((SELECT d.name FROM datastores d JOIN ds_devices dd ON dd.ds_id = d.id WHERE dd.naa = l.naa LIMIT 1), '')
  FROM vm_paths p JOIN vms v2 ON v2.id = p.vm_id JOIN vcenters c2 ON c2.id = v2.vc_id WHERE p.lun_id = l.id ORDER BY v2.name LIMIT 1)`
	var q string
	args := []any{}
	switch kind {
	case "host-vm":
		q = `SELECT v.name, c.name || '|' || v.name || '|' || v.ds_name, '', h.name FROM vms v JOIN vcenters c ON c.id = v.vc_id JOIN hosts h ON h.id = v.host_id
WHERE v.host_id = (SELECT v0.host_id FROM vms v0 JOIN vcenters c0 ON c0.id = v0.vc_id WHERE c0.name = ? AND v0.name = ?) AND NOT (c.name = ? AND v.name = ?)
ORDER BY v.name LIMIT ?`
		args = append(args, vc, name, vc, name, limit)
	case "volume-lun":
		q = `SELECT o.name, ` + user + `, l.naa, o.svm || '/' || o.volume FROM ontap_luns o0 JOIN luns l0 ON l0.id = o0.lun_id
JOIN ontap_luns o ON o.cluster = o0.cluster AND o.svm = o0.svm AND o.volume = o0.volume AND o.id != o0.id JOIN luns l ON l.id = o.lun_id
WHERE l0.naa = ? ORDER BY o.name LIMIT ?`
		args = append(args, naa, limit)
	case "aggr-volume": // other volumes on the aggregate under the VM's volume, each with a LUN a VM uses
		q = `SELECT ov.name, ` + user + `, l.naa, ov.svm || '/' || ov.name FROM ontap_luns o0 JOIN luns l0 ON l0.id = o0.lun_id
JOIN ontap_volumes v0 ON v0.cluster = o0.cluster AND v0.svm = o0.svm AND v0.name = o0.volume
JOIN ontap_volumes ov ON ov.cluster = v0.cluster AND ov.aggr = v0.aggr AND NOT (ov.svm = v0.svm AND ov.name = v0.name)
JOIN ontap_luns o ON o.cluster = ov.cluster AND o.svm = ov.svm AND o.volume = ov.name JOIN luns l ON l.id = o.lun_id
WHERE l0.naa = ? AND v0.aggr != '' AND ov.name NOT IN (SELECT o1.volume FROM ontap_luns o1 JOIN luns l1 ON l1.id = o1.lun_id JOIN vm_paths p1 ON p1.lun_id = l1.id
  JOIN vms v1 ON v1.id = p1.vm_id JOIN vcenters c1 ON c1.id = v1.vc_id WHERE c1.name = ? AND v1.name = ?)
ORDER BY ov.name, o.name LIMIT ?`
		args = append(args, naa, vc, name, limit*8)
	case "sg-device":
		q = `SELECT pv.dev_id, ` + user + `, l.naa, g0.sg FROM pmax_volumes p0 JOIN pmax_vol_sgs g0 ON g0.volume = p0.id
JOIN pmax_vol_sgs g ON g.sg = g0.sg JOIN pmax_volumes pv ON pv.id = g.volume AND pv.array = p0.array AND pv.id != p0.id JOIN luns l ON l.id = pv.lun_id
WHERE p0.naa = ? AND g0.sg = (SELECT min(sg) FROM pmax_vol_sgs WHERE volume = p0.id) ORDER BY pv.dev_id LIMIT ?`
		args = append(args, naa, limit)
	case "pool-volume":
		q = `SELECT f.name, ` + user + `, l.naa, f.system || '/' || COALESCE(f.pool,'') FROM pflex_volumes f0 JOIN luns l0 ON l0.id = f0.lun_id
JOIN pflex_volumes f ON f.system = f0.system AND f.pool = f0.pool AND f.id != f0.id JOIN luns l ON l.id = f.lun_id
WHERE l0.naa = ? ORDER BY f.name LIMIT ?`
		args = append(args, naa, limit)
	case "own-disk":
		q = `SELECT COALESCE((SELECT d.name FROM datastores d JOIN ds_devices dd ON dd.ds_id = d.id WHERE dd.naa = l.naa LIMIT 1), 'RDM ' || l.naa),
  c.name || '|' || v.name || '|' || COALESCE((SELECT d.name FROM datastores d JOIN ds_devices dd ON dd.ds_id = d.id WHERE dd.naa = l.naa LIMIT 1), ''), l.naa, p.via
FROM vms v JOIN vcenters c ON c.id = v.vc_id JOIN vm_paths p ON p.vm_id = v.id JOIN luns l ON l.id = p.lun_id
WHERE c.name = ? AND v.name = ? GROUP BY l.naa ORDER BY 1 LIMIT ?`
		args = append(args, vc, name, limit)
	default:
		return nil, nil
	}
	var out []ShareRow
	seen := map[string]bool{}
	err := s.each(ctx, q, func(r *sql.Rows) error {
		var obj, cont string
		var use, lunNAA sql.NullString
		if err := r.Scan(&obj, &use, &lunNAA, &cont); err != nil {
			return err
		}
		parts := strings.SplitN(use.String, "|", 3)
		if len(parts) < 3 || parts[1] == "" || seen[obj] {
			return nil // a LUN no VM uses cannot slow anyone: not a candidate
		}
		if kind != "own-disk" && parts[0] == vc && parts[1] == name {
			return nil
		}
		if len(out) >= limit {
			return nil
		}
		seen[obj] = true
		out = append(out, ShareRow{Obj: obj, VC: parts[0], VM: parts[1], Datastore: parts[2], NAA: lunNAA.String, Container: cont})
		return nil
	}, args...)
	return out, err
}
