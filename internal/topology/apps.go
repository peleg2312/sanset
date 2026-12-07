package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// AppGraph is what app tagging needs from a snapshot: every object that can
// carry an app, by row id, and who uses what. Built once per snapshot.
type AppGraph struct {
	VMs         []AppVM
	Hosts       []AppHost
	Datastores  []AppDatastore
	LUNs        []AppLUN
	Groups      []string   // PowerMax storage groups, "array/sg"
	RDMs        [][2]int64 // vm id, lun id
	OCPClusters []string
}

// AppVM is one VM.
type AppVM struct {
	ID              int64
	VC, Name        string
	Host, Datastore int64 // row ids; 0 = none
	Cluster         string
}

// AppHost is one ESXi host.
type AppHost struct {
	ID                int64
	VC, Name, Cluster string
}

// AppDatastore is one datastore and the LUN it sits on.
type AppDatastore struct {
	ID       int64
	VC, Name string
	LUN      int64 // 0 = not known
	Bytes    int64
}

// AppLUN is one device ESXi sees, with its storage groups and the OpenShift
// clusters whose volumes are on it.
type AppLUN struct {
	ID     int64
	NAA    string
	Bytes  int64
	Groups []int    // indexes into AppGraph.Groups
	OCP    []string // OpenShift clusters
}

// AppGraph returns the snapshot's app graph (cached).
func (s *Snapshot) AppGraph(ctx context.Context) (*AppGraph, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.appGraph != nil {
		return s.appGraph, nil
	}
	g, err := s.buildAppGraph(ctx)
	if err != nil {
		return nil, err
	}
	s.appGraph = g
	return g, nil
}

func (s *Snapshot) buildAppGraph(ctx context.Context) (*AppGraph, error) {
	g := &AppGraph{}
	err := s.each(ctx, `SELECT v.id, c.name, v.name, COALESCE(v.host_id,0), COALESCE(v.datastore_id,0), v.cluster
FROM vms v JOIN vcenters c ON c.id = v.vc_id ORDER BY v.id`, func(rs *sql.Rows) error {
		var v AppVM
		if err := rs.Scan(&v.ID, &v.VC, &v.Name, &v.Host, &v.Datastore, &v.Cluster); err != nil {
			return err
		}
		g.VMs = append(g.VMs, v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT h.id, c.name, h.name, COALESCE(h.cluster,'') FROM hosts h JOIN vcenters c ON c.id = h.vc_id ORDER BY h.id`, func(rs *sql.Rows) error {
		var h AppHost
		if err := rs.Scan(&h.ID, &h.VC, &h.Name, &h.Cluster); err != nil {
			return err
		}
		g.Hosts = append(g.Hosts, h)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT d.id, c.name, d.name, COALESCE(l.id,0), COALESCE(d.size_bytes,0)
FROM datastores d JOIN vcenters c ON c.id = d.vc_id LEFT JOIN luns l ON l.naa = d.naa ORDER BY d.id`, func(rs *sql.Rows) error {
		var d AppDatastore
		if err := rs.Scan(&d.ID, &d.VC, &d.Name, &d.LUN, &d.Bytes); err != nil {
			return err
		}
		g.Datastores = append(g.Datastores, d)
		return nil
	})
	if err != nil {
		return nil, err
	}
	idx := map[int64]int{}
	err = s.each(ctx, `SELECT id, naa FROM luns ORDER BY id`, func(rs *sql.Rows) error {
		var l AppLUN
		if err := rs.Scan(&l.ID, &l.NAA); err != nil {
			return err
		}
		idx[l.ID] = len(g.LUNs)
		g.LUNs = append(g.LUNs, l)
		return nil
	})
	if err != nil {
		return nil, err
	}
	gi := map[string]int{}
	err = s.each(ctx, `SELECT m.array, COALESCE(m.lun_id,0), COALESCE(m.size_bytes,0), COALESCE(group_concat(s.sg, char(31)),'')
FROM pmax_volumes m LEFT JOIN pmax_vol_sgs s ON s.volume = m.id GROUP BY m.id`, func(rs *sql.Rows) error {
		var array, sgs string
		var lun, size int64
		if err := rs.Scan(&array, &lun, &size, &sgs); err != nil {
			return err
		}
		var groups []int
		if sgs != "" {
			for _, sg := range strings.Split(sgs, "\x1f") {
				k := array + "/" + sg
				i, ok := gi[k]
				if !ok {
					i = len(g.Groups)
					gi[k] = i
					g.Groups = append(g.Groups, k)
				}
				groups = append(groups, i)
			}
		}
		if i, ok := idx[lun]; ok {
			l := &g.LUNs[i]
			l.Groups = append(l.Groups, groups...)
			l.Bytes = max(l.Bytes, size)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT l.id, max(f.size_bytes) FROM pflex_volumes f JOIN luns l ON l.id = f.lun_id GROUP BY l.id`, func(rs *sql.Rows) error {
		var lun int64
		var size sql.NullInt64
		if err := rs.Scan(&lun, &size); err != nil {
			return err
		}
		if i, ok := idx[lun]; ok && g.LUNs[i].Bytes == 0 {
			g.LUNs[i].Bytes = size.Int64
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, d := range g.Datastores {
		if i, ok := idx[d.LUN]; ok && g.LUNs[i].Bytes == 0 {
			g.LUNs[i].Bytes = d.Bytes
		}
	}
	err = s.each(ctx, `SELECT vm_id, lun_id FROM vm_rdms ORDER BY vm_id, lun_id`, func(rs *sql.Rows) error {
		var r [2]int64
		if err := rs.Scan(&r[0], &r[1]); err != nil {
			return err
		}
		g.RDMs = append(g.RDMs, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT DISTINCT lun_id, cluster FROM ocp_pvs WHERE lun_id IS NOT NULL ORDER BY 1, 2`, func(rs *sql.Rows) error {
		var lun int64
		var c string
		if err := rs.Scan(&lun, &c); err != nil {
			return err
		}
		if i, ok := idx[lun]; ok {
			g.LUNs[i].OCP = append(g.LUNs[i].OCP, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT name FROM ocp_clusters ORDER BY 1`, func(rs *sql.Rows) error {
		var c string
		if err := rs.Scan(&c); err != nil {
			return err
		}
		g.OCPClusters = append(g.OCPClusters, c)
		return nil
	})
	return g, err
}

// idSet is a filter on row ids passed to SQLite as one JSON array, so a
// filter of 30k VMs is one bound value, not 30k.
func idSet(col string, ids []int64) (string, any) {
	b, _ := json.Marshal(ids)
	return col + " IN (SELECT value FROM json_each(?))", string(b)
}
