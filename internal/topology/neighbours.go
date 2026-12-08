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
	err = s.each(ctx, `SELECT array, sg, host_id FROM pmax_sg_hosts`, func(rs *sql.Rows) error {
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

// ONTAPVolumeVMs counts the VMs (datastore or RDM) on the LUNs of each
// named ONTAP volume (cluster, "svm/volume").
func (s *Snapshot) ONTAPVolumeVMs(ctx context.Context, vols [][2]string) (map[[2]string]int, error) {
	out := map[[2]string]int{}
	for _, k := range vols {
		svm, vol, _ := strings.Cut(k[1], "/")
		var n int
		err := s.db.QueryRowContext(ctx, `SELECT count(DISTINCT p.vm_id) FROM ontap_luns l
JOIN vm_paths p ON p.lun_id = l.lun_id WHERE l.cluster = ? AND l.svm = ? AND l.volume = ?`, k[0], svm, vol).Scan(&n)
		if err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, nil
}

// ISLHost is one ESXi HBA login whose zoned targets sit on another switch
// of the same fabric: its traffic leaves its switch over an ISL.
type ISLHost struct {
	Fabric, Switch, Port string // where the HBA logs in
	VC, Host             string
}

// ISLHosts is, per switch, the hosts whose traffic crosses one of its ISLs,
// and the VMs on each such host (vc/host -> VM names).
type ISLHosts struct {
	Hosts []ISLHost
	VMs   map[string][]string
}

// CrossingHosts lists the ESXi HBA logins zoned to a target (array port or
// NetApp LIF) that logs in on another switch of the same fabric. SANset
// reads no FSPF routes, so it does not say which ISL of the switch carries
// them: every ISL of the host's switch counts. Computed once per snapshot.
func (s *Snapshot) CrossingHosts(ctx context.Context) (*ISLHosts, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.islHosts != nil {
		return s.islHosts, nil
	}
	out := &ISLHosts{VMs: map[string][]string{}}
	err := s.each(ctx, `SELECT DISTINCT l.fabric, l.switch, l.port, c.name, ho.name FROM hbas h
JOIN hosts ho ON ho.id = h.host_id JOIN vcenters c ON c.id = ho.vc_id
JOIN fabric_logins l ON l.wwpn = h.wwpn
JOIN zone_members a ON a.wwpn = h.wwpn JOIN zone_members b ON b.zone_id = a.zone_id AND b.wwpn != a.wwpn
JOIN fabric_logins t ON t.wwpn = b.wwpn AND t.fabric = l.fabric AND t.switch != l.switch
WHERE NOT EXISTS (SELECT 1 FROM initiators x WHERE x.wwpn = b.wwpn)
ORDER BY l.fabric, l.switch, c.name, ho.name, l.port`, func(rs *sql.Rows) error {
		var h ISLHost
		if err := rs.Scan(&h.Fabric, &h.Switch, &h.Port, &h.VC, &h.Host); err != nil {
			return err
		}
		out.Hosts = append(out.Hosts, h)
		out.VMs[h.VC+"/"+h.Host] = nil
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT c.name, h.name, v.name FROM vms v JOIN hosts h ON h.id = v.host_id JOIN vcenters c ON c.id = v.vc_id ORDER BY v.name`, func(rs *sql.Rows) error {
		var vc, host, vm string
		if err := rs.Scan(&vc, &host, &vm); err != nil {
			return err
		}
		if list, ok := out.VMs[vc+"/"+host]; ok {
			out.VMs[vc+"/"+host] = append(list, vm)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.islHosts = out
	return out, nil
}
