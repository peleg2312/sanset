package topology

import (
	"context"
	"database/sql"
	"sort"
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
	Bytes        int64 // provisioned size of its devices
	// A device in several groups (a cascaded parent and its child, or two
	// masking groups) counts in each, so Devices and Bytes add up to more
	// than the array has. Own counts each device once, in the biggest group
	// it is in (ties: the first by name): the sums over an array are exact.
	OwnDevices int
	OwnBytes   int64
}

// ArrayGroups lists every storage group with its device count.
func (s *Snapshot) ArrayGroups(ctx context.Context) ([]ArrayGroup, error) {
	type gk struct{ array, sg string }
	type dev struct {
		g    gk
		size int64
	}
	at := map[gk]int{}
	var out []ArrayGroup
	byVol := map[int64][]dev{}
	err := s.each(ctx, `SELECT v.id, v.array, g.sg, COALESCE(v.size_bytes,0) FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume`, func(rs *sql.Rows) error {
		var id int64
		var d dev
		if err := rs.Scan(&id, &d.g.array, &d.g.sg, &d.size); err != nil {
			return err
		}
		i, ok := at[d.g]
		if !ok {
			i = len(out)
			at[d.g] = i
			out = append(out, ArrayGroup{Array: d.g.array, Group: d.g.sg})
		}
		out[i].Devices++
		out[i].Bytes += d.size
		byVol[id] = append(byVol[id], d)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, ds := range byVol {
		home := ds[0]
		for _, d := range ds[1:] {
			a, b := out[at[d.g]], out[at[home.g]]
			if a.Devices > b.Devices || a.Devices == b.Devices && d.g.sg < home.g.sg {
				home = d
			}
		}
		h := &out[at[home.g]]
		h.OwnDevices++
		h.OwnBytes += home.size
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Array != out[j].Array {
			return out[i].Array < out[j].Array
		}
		return out[i].Group < out[j].Group
	})
	return out, nil
}
