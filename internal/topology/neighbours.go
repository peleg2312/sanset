package topology

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

// GroupKey names a PowerMax storage group.
type GroupKey struct{ Array, Group string }

// GroupPorts maps every PowerMax storage group to the front-end ports
// ("FA-1D:4") its hosts are zoned to on the group's own array: the shared
// ports and directors its I/O goes through. Groups seen only by OpenShift
// nodes or not zoned are left out. Computed once per snapshot and cached.
func (s *Snapshot) GroupPorts(ctx context.Context) (map[GroupKey][]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sgPorts != nil {
		return s.sgPorts, nil
	}
	m, err := s.buildGroupPorts(ctx)
	if err != nil {
		return nil, err
	}
	s.sgPorts = m
	return m, nil
}

func (s *Snapshot) buildGroupPorts(ctx context.Context) (map[GroupKey][]string, error) {
	// Host -> array ports it is zoned to (a few thousand hosts, ~8 ports each).
	type ap struct{ array, port string }
	hostPorts := map[int64][]ap{}
	err := s.each(ctx, `SELECT DISTINCT h.host_id, pp.array, pp.port FROM hbas h
JOIN zone_members a ON a.wwpn = h.wwpn JOIN zone_members b ON b.zone_id = a.zone_id AND b.wwpn != a.wwpn
JOIN pmax_ports pp ON pp.wwpn = b.wwpn`, func(rs *sql.Rows) error {
		var id int64
		var x ap
		if err := rs.Scan(&id, &x.array, &x.port); err != nil {
			return err
		}
		hostPorts[id] = append(hostPorts[id], x)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Group -> hosts that see its devices.
	sets := map[GroupKey]map[string]bool{}
	err = s.each(ctx, `SELECT DISTINCT v.array, g.sg, hl.host_id FROM pmax_vol_sgs g
JOIN pmax_volumes v ON v.id = g.volume JOIN host_luns hl ON hl.lun_id = v.lun_id`, func(rs *sql.Rows) error {
		var k GroupKey
		var id int64
		if err := rs.Scan(&k.Array, &k.Group, &id); err != nil {
			return err
		}
		for _, p := range hostPorts[id] {
			if p.array != k.Array {
				continue
			}
			if sets[k] == nil {
				sets[k] = map[string]bool{}
			}
			sets[k][p.port] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make(map[GroupKey][]string, len(sets))
	for k, set := range sets {
		ports := make([]string, 0, len(set))
		for p := range set {
			ports = append(ports, p)
		}
		slices.Sort(ports)
		out[k] = ports
	}
	return out, nil
}

// Director is the front-end director of a port id: "FA-1D:4" -> "FA-1D".
func Director(port string) string {
	d, _, _ := strings.Cut(port, ":")
	return d
}

// GroupVMs counts the VMs on each of the given storage groups (datastores and RDMs).
func (s *Snapshot) GroupVMs(ctx context.Context, groups []GroupKey) (map[GroupKey]int, error) {
	out := map[GroupKey]int{}
	for _, k := range groups {
		var n int
		err := s.db.QueryRowContext(ctx, `SELECT count(DISTINCT p.vm_id) FROM pmax_vol_sgs g
JOIN pmax_volumes v ON v.id = g.volume JOIN vm_paths p ON p.lun_id = v.lun_id
WHERE g.sg = ? AND v.array = ?`, k.Group, k.Array).Scan(&n)
		if err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, nil
}

// PoolVolumeVMs counts the VMs on each named PowerFlex volume (system, name).
func (s *Snapshot) PoolVolumeVMs(ctx context.Context, vols [][2]string) (map[[2]string]int, error) {
	out := map[[2]string]int{}
	for _, k := range vols {
		var n int
		err := s.db.QueryRowContext(ctx, `SELECT count(DISTINCT p.vm_id) FROM pflex_volumes v
JOIN vm_paths p ON p.lun_id = v.lun_id WHERE v.system = ? AND v.name = ?`, k[0], k[1]).Scan(&n)
		if err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, nil
}
