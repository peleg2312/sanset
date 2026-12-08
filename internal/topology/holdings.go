package topology

import (
	"context"
	"database/sql"
	"strings"
)

// Holding is one provisioned device or volume and who uses it: the input of
// the capacity breakdown by storage group and owner.
type Holding struct {
	Platform string   // powermax | powerflex
	Array    string   // PowerMax serial or PowerFlex system
	Groups   []string // PowerMax storage groups (parent and child both, when cascaded); PowerFlex: its pool
	Bytes    int64
	LUN      int64 // the device ESXi sees (luns.id); 0 = none
	// Who uses it: the vSphere compute cluster whose hosts see it (the first
	// by name when several do), or the OpenShift cluster and namespace of the
	// PV on it. Both empty: nothing uses it that SANset can see.
	Cluster   string
	OCP       string // OpenShift cluster
	Namespace string
	OtherHost bool   // mapped to a PowerFlex SDC that no VMware or OpenShift user SANset reads explains
	Volume    string // PowerFlex volume name (the id its latency series carry)
}

// Holdings lists every PowerMax device and PowerFlex volume (not snapshots)
// with its size and user. Computed once per snapshot and cached.
func (s *Snapshot) Holdings(ctx context.Context) ([]Holding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holdings != nil {
		return s.holdings, nil
	}
	h, err := s.buildHoldings(ctx)
	if err != nil {
		return nil, err
	}
	s.holdings = h
	return h, nil
}

func (s *Snapshot) buildHoldings(ctx context.Context) ([]Holding, error) {
	// The cluster that sees each LUN (the first by name; the builder stores it).
	cluster := map[int64]string{}
	err := s.each(ctx, `SELECT id, cluster FROM luns WHERE cluster != ''`, func(rs *sql.Rows) error {
		var id int64
		var c string
		if err := rs.Scan(&id, &c); err != nil {
			return err
		}
		cluster[id] = c
		return nil
	})
	if err != nil {
		return nil, err
	}
	type pv struct{ cluster, ns string }
	byLUN, byVol := map[int64]pv{}, map[int64]pv{}
	err = s.each(ctx, `SELECT lun_id, pflex_volume, cluster, COALESCE(claim,'') FROM ocp_pvs WHERE lun_id IS NOT NULL OR pflex_volume IS NOT NULL`, func(rs *sql.Rows) error {
		var lun, vol sql.NullInt64
		var c, claim string
		if err := rs.Scan(&lun, &vol, &c, &claim); err != nil {
			return err
		}
		ns, _, ok := strings.Cut(claim, "/")
		if !ok {
			ns = ""
		}
		if lun.Valid {
			byLUN[lun.Int64] = pv{c, ns}
		}
		if vol.Valid {
			byVol[vol.Int64] = pv{c, ns}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	var out []Holding
	user := func(h *Holding, lun sql.NullInt64, p pv, hasPV bool) {
		if !hasPV && lun.Valid {
			p, hasPV = byLUN[lun.Int64]
		}
		if hasPV {
			h.OCP, h.Namespace = p.cluster, p.ns
			return
		}
		if lun.Valid {
			h.Cluster = cluster[lun.Int64]
		}
	}
	setLUN := func(h *Holding, lun sql.NullInt64) {
		if lun.Valid {
			h.LUN = lun.Int64
		}
	}
	err = s.each(ctx, `SELECT v.array, COALESCE(v.size_bytes,0), v.lun_id, COALESCE(group_concat(g.sg, char(31)),'')
FROM pmax_volumes v LEFT JOIN pmax_vol_sgs g ON g.volume = v.id GROUP BY v.id`, func(rs *sql.Rows) error {
		h := Holding{Platform: "powermax"}
		var lun sql.NullInt64
		var sgs string
		if err := rs.Scan(&h.Array, &h.Bytes, &lun, &sgs); err != nil {
			return err
		}
		if sgs != "" {
			h.Groups = strings.Split(sgs, "\x1f")
		}
		user(&h, lun, pv{}, false)
		setLUN(&h, lun)
		out = append(out, h)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT p.id, p.system, p.name, COALESCE(p.pool,''), COALESCE(p.size_bytes,0), p.lun_id,
 EXISTS (SELECT 1 FROM pflex_maps m WHERE m.volume = p.id) -- any SDC: an ESXi SDC no host SANset reads reports is not "not in use"
FROM pflex_volumes p WHERE p.snapshot = 0`, func(rs *sql.Rows) error {
		h := Holding{Platform: "powerflex"}
		var id int64
		var pool string
		var lun sql.NullInt64
		if err := rs.Scan(&id, &h.Array, &h.Volume, &pool, &h.Bytes, &lun, &h.OtherHost); err != nil {
			return err
		}
		if pool != "" {
			h.Groups = []string{pool}
		}
		p, ok := byVol[id]
		user(&h, lun, p, ok)
		setLUN(&h, lun)
		if h.OCP != "" || h.Cluster != "" {
			h.OtherHost = false
		}
		out = append(out, h)
		return nil
	})
	return out, err
}
