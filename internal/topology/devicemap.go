package topology

import (
	"context"
	"database/sql"
)

// DeviceMap is every VM with the devices it uses and what each device sits
// on (PowerMax storage groups, PowerFlex pool and volume, ONTAP volume and
// aggregate). The estate groups slow storage by root cause with it and
// counts the VMs on each cause without Aria. Built once per snapshot.
type DeviceMap struct {
	VMs  []DMVM
	LUNs []DMLUN
	// NAAggr is every ONTAP volume's aggregate, keyed cluster/svm/volume
	// (volumes without a LUN on a VM too).
	NAAggr map[string]string
}

// DMVM is one VM and the devices it uses (indexes into DeviceMap.LUNs;
// devices on no known array are left out).
type DMVM struct {
	VC, Name, Cluster, Host, Datastore string
	Fabrics                            int
	LUNs                               []int32
	// Unplaced counts the VM's devices on no known array (an array SANset
	// does not read, or whose inventory has not come in yet).
	Unplaced int
}

// DMLUN is what one device sits on. A device is on one platform; the others stay empty.
type DMLUN struct {
	Array  string   // PowerMax
	Groups []string // its storage groups
	// PowerFlex
	PFSystem, PFPool, PFVolume string
	// ONTAP
	NACluster, NASVM, NAVolume, NAAggr string
	NANode                             string // the ONTAP node that owns the LUN (headroom and CPs: internal/api/netapp_pressure.go)
}

// DeviceMap reads the map (cached on the snapshot).
func (s *Snapshot) DeviceMap(ctx context.Context) (*DeviceMap, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.devMap != nil {
		return s.devMap, nil
	}
	m, err := s.buildDeviceMap(ctx)
	if err != nil {
		return nil, err
	}
	s.devMap = m
	return m, nil
}

func (s *Snapshot) buildDeviceMap(ctx context.Context) (*DeviceMap, error) {
	m := &DeviceMap{NAAggr: map[string]string{}}
	lun := map[int64]int32{} // luns.id -> index in m.LUNs
	at := func(id int64) *DMLUN {
		i, ok := lun[id]
		if !ok {
			i = int32(len(m.LUNs))
			lun[id] = i
			m.LUNs = append(m.LUNs, DMLUN{})
		}
		return &m.LUNs[i]
	}
	err := s.each(ctx, `SELECT pv.lun_id, pv.array, g.sg FROM pmax_volumes pv JOIN pmax_vol_sgs g ON g.volume = pv.id
WHERE pv.lun_id IS NOT NULL ORDER BY pv.lun_id, g.sg`, func(rs *sql.Rows) error {
		var id int64
		var a, g string
		if err := rs.Scan(&id, &a, &g); err != nil {
			return err
		}
		l := at(id)
		l.Array = a
		if n := len(l.Groups); n == 0 || l.Groups[n-1] != g {
			l.Groups = append(l.Groups, g)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT lun_id, system, COALESCE(pool, ''), name FROM pflex_volumes WHERE lun_id IS NOT NULL`, func(rs *sql.Rows) error {
		var id int64
		var x DMLUN
		if err := rs.Scan(&id, &x.PFSystem, &x.PFPool, &x.PFVolume); err != nil {
			return err
		}
		l := at(id)
		l.PFSystem, l.PFPool, l.PFVolume = x.PFSystem, x.PFPool, x.PFVolume
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT cluster, svm, name, COALESCE(aggr, '') FROM ontap_volumes`, func(rs *sql.Rows) error {
		var c, v, n, a string
		if err := rs.Scan(&c, &v, &n, &a); err != nil {
			return err
		}
		if a != "" {
			m.NAAggr[c+"/"+v+"/"+n] = a
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT lun_id, cluster, svm, volume, COALESCE(node, '') FROM ontap_luns WHERE lun_id IS NOT NULL`, func(rs *sql.Rows) error {
		var id int64
		var x DMLUN
		if err := rs.Scan(&id, &x.NACluster, &x.NASVM, &x.NAVolume, &x.NANode); err != nil {
			return err
		}
		l := at(id)
		l.NACluster, l.NASVM, l.NAVolume, l.NANode = x.NACluster, x.NASVM, x.NAVolume, x.NANode
		l.NAAggr = m.NAAggr[x.NACluster+"/"+x.NASVM+"/"+x.NAVolume]
		return nil
	})
	if err != nil {
		return nil, err
	}
	vm := map[int64]int{}
	err = s.each(ctx, `SELECT v.id, c.name, v.name, v.cluster, v.host_name, v.ds_name, COALESCE(v.fabrics, 0)
FROM vms v JOIN vcenters c ON c.id = v.vc_id ORDER BY v.id`, func(rs *sql.Rows) error {
		var id int64
		var x DMVM
		if err := rs.Scan(&id, &x.VC, &x.Name, &x.Cluster, &x.Host, &x.Datastore, &x.Fabrics); err != nil {
			return err
		}
		vm[id] = len(m.VMs)
		m.VMs = append(m.VMs, x)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// One row per VM and device (vm_paths has one per HBA).
	err = s.each(ctx, `SELECT DISTINCT vm_id, lun_id FROM vm_paths`, func(rs *sql.Rows) error {
		var v, l int64
		if err := rs.Scan(&v, &l); err != nil {
			return err
		}
		i, ok := lun[l]
		j, okv := vm[v]
		switch {
		case ok && okv:
			m.VMs[j].LUNs = append(m.VMs[j].LUNs, i)
		case okv:
			m.VMs[j].Unplaced++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}
