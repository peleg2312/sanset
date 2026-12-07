package topology

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
)

// ReclaimItem is one object that may be removed to free space.
type ReclaimItem struct {
	Kind      string // lun | datastore | powerflex | pv
	Ref       string // what the UI links to: NAA for lun/powerflex/pv when known, vc/name for datastore
	Name      string
	Where     string // vCenter, PowerFlex system or OpenShift cluster
	SizeBytes int64  // 0 = unknown (kuparashit exports carry no LUN size)
	Detail    string
	Safe      bool   // every check SANset can make passed
	Reason    string // why, or what to do first
}

// Risk is one kind of topology risk with a count and a few examples.
type Risk struct {
	Kind     string
	Count    int
	Examples []string
}

// Reclaim is the Reclaim and risks page.
type Reclaim struct {
	Items      []ReclaimItem
	Totals     map[string]ReclaimTotal // by kind
	Risks      []Risk
	FabricRead bool // switch data was part of the build (single-fabric risk is computed)
}

// ReclaimTotal sums one kind of candidate.
type ReclaimTotal struct {
	Count, Safe int
	Bytes       int64
}

// Reclaim lists reclaim candidates and topology risks. The result depends
// only on the snapshot, so it is computed once per snapshot and cached.
func (s *Snapshot) Reclaim(ctx context.Context) (*Reclaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reclaim != nil {
		return s.reclaim, nil
	}
	r, err := s.buildReclaim(ctx)
	if err != nil {
		return nil, err
	}
	s.reclaim = r
	return r, nil
}

func (s *Snapshot) buildReclaim(ctx context.Context) (*Reclaim, error) {
	r := &Reclaim{Totals: map[string]ReclaimTotal{}}
	add := func(it ReclaimItem) {
		r.Items = append(r.Items, it)
		t := r.Totals[it.Kind]
		t.Count++
		t.Bytes += it.SizeBytes
		if it.Safe {
			t.Safe++
		}
		r.Totals[it.Kind] = t
	}
	var nOCP int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM ocp_clusters").Scan(&nOCP); err != nil {
		return nil, err
	}

	// LUNs that hosts see but no datastore or VM uses. The same checks as the
	// LUN page's delete check, done in SQL so thousands of LUNs stay fast.
	err := s.each(ctx, `SELECT l.naa, l.host_count,
 COALESCE(p.size_bytes, x.size_bytes, 0), COALESCE(p.system, x.array, ''), COALESCE(x.dev_id, ''),
 (SELECT count(*) FROM ocp_pvs o WHERE o.lun_id = l.id),
 (SELECT count(*) FROM pflex_maps m WHERE m.volume = p.id AND lower(COALESCE(m.os,'')) != 'esx')
FROM luns l LEFT JOIN pflex_volumes p ON p.lun_id = l.id
LEFT JOIN pmax_volumes x ON x.id = (SELECT min(id) FROM pmax_volumes WHERE lun_id = l.id)
WHERE l.kind = 'unused' AND l.rdm_no_hosts = 0`, func(rs *sql.Rows) error {
		var it ReclaimItem
		var hosts, pvs, nonESX int
		var dev string
		if err := rs.Scan(&it.Ref, &hosts, &it.SizeBytes, &it.Where, &dev, &pvs, &nonESX); err != nil {
			return err
		}
		if pvs > 0 || nonESX > 0 {
			return nil // in use outside VMware: not a candidate
		}
		it.Kind, it.Name = "lun", it.Ref
		if dev != "" {
			it.Name = dev // PowerMax device id; Ref keeps the NAA
		}
		it.Detail = fmt.Sprintf("seen by %s, no datastore or RDM", plural(hosts, "host"))
		it.Reason = fmt.Sprintf("Unmask from %s and rescan first.", plural(hosts, "host"))
		if nOCP == 0 {
			it.Reason += " OpenShift not checked."
		}
		add(it)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Datastores no VM lives on. kuparashit lists no files, so always a check.
	err = s.each(ctx, `SELECT c.name, d.name, COALESCE(d.naa,''), COALESCE(d.size_bytes,0),
 (SELECT count(*) FROM host_luns hl JOIN luns l ON l.id = hl.lun_id WHERE l.naa = d.naa)
FROM datastores d JOIN vcenters c ON c.id = d.vc_id
WHERE NOT EXISTS (SELECT 1 FROM vms v WHERE v.datastore_id = d.id)`, func(rs *sql.Rows) error {
		var it ReclaimItem
		var naa string
		var hosts int
		if err := rs.Scan(&it.Where, &it.Name, &naa, &it.SizeBytes, &hosts); err != nil {
			return err
		}
		it.Kind, it.Ref = "datastore", naa
		it.Detail = "no VMs, mounted on " + plural(hosts, "host")
		it.Reason = "Check for files (ISOs, templates, backups), unmount, then unmask."
		add(it)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// PowerFlex volumes mapped to no SDC that no OpenShift PV uses.
	err = s.each(ctx, `SELECT p.system, p.name, p.vol_id, COALESCE(p.size_bytes,0), p.snapshot, COALESCE(l.naa,'')
FROM pflex_volumes p LEFT JOIN luns l ON l.id = p.lun_id
WHERE p.sdc_count = 0 AND NOT EXISTS (SELECT 1 FROM ocp_pvs o WHERE o.pflex_volume = p.id)`, func(rs *sql.Rows) error {
		var it ReclaimItem
		var volID, naa string
		var snap bool
		if err := rs.Scan(&it.Where, &it.Name, &volID, &it.SizeBytes, &snap, &naa); err != nil {
			return err
		}
		it.Kind, it.Ref = "powerflex", naa
		it.Detail = "mapped to no SDC, volume id " + volID
		if snap {
			it.Detail = "snapshot, mapped to no SDC, volume id " + volID
		}
		if nOCP > 0 {
			it.Safe, it.Reason = true, "Mapped nowhere and no OpenShift PV points at it."
		} else {
			it.Reason = "Mapped nowhere. OpenShift not checked."
		}
		add(it)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// OpenShift PVs that are not bound to a claim.
	err = s.each(ctx, `SELECT o.cluster, o.name, COALESCE(o.claim,''), COALESCE(o.phase,''), COALESCE(o.size_bytes,0),
 COALESCE(l.naa, pl.naa, '')
FROM ocp_pvs o LEFT JOIN luns l ON l.id = o.lun_id
LEFT JOIN pflex_volumes p ON p.id = o.pflex_volume LEFT JOIN luns pl ON pl.id = p.lun_id
WHERE COALESCE(o.phase,'') != 'Bound' AND o.pods = 0`, func(rs *sql.Rows) error {
		var it ReclaimItem
		var claim, phase string
		if err := rs.Scan(&it.Where, &it.Name, &claim, &phase, &it.SizeBytes, &it.Ref); err != nil {
			return err
		}
		it.Kind = "pv"
		it.Detail = phase + " PV, no pods"
		if claim != "" {
			it.Detail += ", last claim " + claim
		}
		it.Reason = "Ask the namespace owner; a Retain PV may hold data on purpose."
		add(it)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(r.Items, func(i, j int) bool {
		if r.Items[i].Safe != r.Items[j].Safe {
			return r.Items[i].Safe
		}
		return r.Items[i].SizeBytes > r.Items[j].SizeBytes
	})

	risks, fabric, err := s.risks(ctx)
	if err != nil {
		return nil, err
	}
	r.Risks, r.FabricRead = risks, fabric
	return r, nil
}

// riskKinds are the build issues shown as topology risks, in page order.
var riskKinds = []string{"hba_not_logged_in", "zone_member_unresolved", "hba_not_zoned", "rdm_no_hosts", "lun_conflict", "path_host_blind"}

func (s *Snapshot) risks(ctx context.Context) ([]Risk, bool, error) {
	var out []Risk
	var nSw int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM switches").Scan(&nSw); err != nil {
		return nil, false, err
	}
	if nSw > 0 {
		// VMs whose every working lane goes through one fabric.
		r := Risk{Kind: "single_fabric"}
		err := s.each(ctx, `SELECT c.name || '/' || v.name FROM vms v JOIN vcenters c ON c.id = v.vc_id
WHERE v.fabrics = 1 ORDER BY v.name`, func(rs *sql.Rows) error {
			var ref string
			if err := rs.Scan(&ref); err != nil {
				return err
			}
			if r.Count++; len(r.Examples) < 5 {
				r.Examples = append(r.Examples, ref)
			}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
		out = append(out, r)

		// Active zones with a member that is logged in nowhere: dead entries,
		// or a host or array port that is down.
		z := Risk{Kind: "zone_member_offline"}
		err = s.each(ctx, `SELECT z.fabric || '/' || z.name, count(*) FROM zones z JOIN zone_members m ON m.zone_id = z.id
WHERE NOT EXISTS (SELECT 1 FROM fabric_logins l WHERE l.wwpn = m.wwpn)
GROUP BY z.id ORDER BY z.fabric, z.name`, func(rs *sql.Rows) error {
			var name string
			var n int
			if err := rs.Scan(&name, &n); err != nil {
				return err
			}
			if z.Count++; len(z.Examples) < 3 {
				z.Examples = append(z.Examples, fmt.Sprintf("%s (%d offline)", name, n))
			}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
		if z.Count > 0 {
			out = append(out, z)
		}
	}
	for _, k := range riskKinds {
		r := Risk{Kind: k}
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM issues WHERE kind = ?", k).Scan(&r.Count); err != nil {
			return nil, false, err
		}
		if r.Count == 0 {
			continue
		}
		ex, err := s.strings(ctx, "SELECT object || CASE WHEN detail != '' THEN ': ' || detail ELSE '' END FROM issues WHERE kind = ? ORDER BY object LIMIT 3", k)
		if err != nil {
			return nil, false, err
		}
		r.Examples = ex
		out = append(out, r)
	}
	return out, nSw > 0, nil
}

// each runs q with args and calls fn for each row.
func (s *Snapshot) each(ctx context.Context, q string, fn func(*sql.Rows) error, args ...any) error {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
