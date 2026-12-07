package topology

import (
	"context"
	"strings"
)

// VMDevice is one device a VM uses (its datastore's LUN or an RDM) and the
// PowerMax array, device and storage group behind it, when Unisphere knows it.
type VMDevice struct {
	NAA, Via             string // via: datastore | rdm
	Array, Device, Group string
}

// VMStorage is a VM with its place and every device it uses.
type VMStorage struct {
	VC, Name, Cluster, Host, Datastore string
	Fabrics                            int
	Devices                            []VMDevice
}

// VMsStorage looks VMs up by name (metrics carry the VM name only, so a name
// that exists in two vCenters returns both) with their devices.
func (s *Snapshot) VMsStorage(ctx context.Context, names []string) ([]VMStorage, error) {
	if len(names) == 0 {
		return nil, nil
	}
	var out []VMStorage
	idx := map[int64]int{}
	for start := 0; start < len(names); start += 500 {
		chunk := names[start:min(start+500, len(names))]
		args := make([]any, len(chunk))
		for i, n := range chunk {
			args[i] = n
		}
		in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + ")"
		rows, err := s.db.QueryContext(ctx, `
SELECT v.id, c.name, v.name, v.cluster, v.host_name, v.ds_name, COALESCE(v.fabrics, 0)
FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE v.name IN `+in, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var r VMStorage
			if err := rows.Scan(&id, &r.VC, &r.Name, &r.Cluster, &r.Host, &r.Datastore, &r.Fabrics); err != nil {
				rows.Close()
				return nil, err
			}
			idx[id] = len(out)
			out = append(out, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(idx) == 0 {
		return out, nil
	}
	ids := make([]any, 0, len(idx))
	for id := range idx {
		ids = append(ids, id)
	}
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + ")"
		// One row per (VM, device): the paths table has one per HBA, so group.
		rows, err := s.db.QueryContext(ctx, `
SELECT p.vm_id, l.naa, min(p.via), COALESCE(pv.array,''), COALESCE(pv.dev_id,''),
       COALESCE((SELECT min(sg) FROM pmax_vol_sgs g WHERE g.volume = pv.id), '')
FROM vm_paths p JOIN luns l ON l.id = p.lun_id LEFT JOIN pmax_volumes pv ON pv.lun_id = l.id
WHERE p.vm_id IN `+in+` GROUP BY p.vm_id, l.id ORDER BY p.vm_id, min(p.via), l.naa`, chunk...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var d VMDevice
			if err := rows.Scan(&id, &d.NAA, &d.Via, &d.Array, &d.Device, &d.Group); err != nil {
				rows.Close()
				return nil, err
			}
			if i, ok := idx[id]; ok {
				out[i].Devices = append(out[i].Devices, d)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ArrayGroups counts devices per PowerMax array and storage group, for the
// estate overview (which arrays exist, how big each group is).
type ArrayGroup struct {
	Array, Group string
	Devices      int
	Bytes        int64 // allocated size of its devices
}

// ArrayGroups lists every storage group with its device count.
func (s *Snapshot) ArrayGroups(ctx context.Context) ([]ArrayGroup, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT v.array, g.sg, count(*), COALESCE(sum(v.size_bytes),0) FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume GROUP BY v.array, g.sg ORDER BY v.array, g.sg`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArrayGroup
	for rows.Next() {
		var a ArrayGroup
		if err := rows.Scan(&a.Array, &a.Group, &a.Devices, &a.Bytes); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
