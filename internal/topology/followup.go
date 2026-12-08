package topology

import (
	"context"
	"strings"
)

// Lookups for following a change plan up (api/followup.go) and finding its
// gaps (api/plangaps.go). Read-only queries on the snapshot; no schema change.

// DevSG is a PowerMax device and the storage groups it is in now.
type DevSG struct {
	Array, DevID, NAA string
	SGs               []string
}

// StorageGroupNames maps every PowerMax storage group name (lower case) to
// the arrays that have it.
func (s *Snapshot) StorageGroupNames(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT v.array, s.sg FROM pmax_vol_sgs s JOIN pmax_volumes v ON v.id = s.volume ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a, sg string
		if err := rows.Scan(&a, &sg); err != nil {
			return nil, err
		}
		l := strings.ToLower(sg)
		out[l] = append(out[l], a+"/"+sg)
	}
	return out, rows.Err()
}

// DevicesByID finds PowerMax devices by id ("00A3F") on the given arrays
// (all arrays when none), with their storage groups now.
func (s *Snapshot) DevicesByID(ctx context.Context, arrays, ids []string) ([]DevSG, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	q := `SELECT v.array, v.dev_id, COALESCE(v.naa,''), COALESCE(GROUP_CONCAT(s.sg, ','),'') FROM pmax_volumes v
LEFT JOIN pmax_vol_sgs s ON s.volume = v.id WHERE UPPER(v.dev_id) IN (` + marks(len(ids)) + `)`
	var args []any
	for _, id := range ids {
		args = append(args, strings.ToUpper(id))
	}
	if len(arrays) > 0 {
		q += ` AND v.array IN (` + marks(len(arrays)) + `)`
		for _, a := range arrays {
			args = append(args, a)
		}
	}
	return s.devSGs(ctx, q+` GROUP BY v.id ORDER BY v.array, v.dev_id`, args)
}

// DevicesByNAA finds PowerMax devices by NAA, with their storage groups now.
func (s *Snapshot) DevicesByNAA(ctx context.Context, naas []string) ([]DevSG, error) {
	if len(naas) == 0 {
		return nil, nil
	}
	var args []any
	for _, n := range naas {
		args = append(args, strings.ToLower(n))
	}
	return s.devSGs(ctx, `SELECT v.array, v.dev_id, COALESCE(v.naa,''), COALESCE(GROUP_CONCAT(s.sg, ','),'') FROM pmax_volumes v
LEFT JOIN pmax_vol_sgs s ON s.volume = v.id WHERE v.naa IN (`+marks(len(naas))+`) GROUP BY v.id ORDER BY v.array, v.dev_id`, args)
}

func (s *Snapshot) devSGs(ctx context.Context, q string, args []any) ([]DevSG, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DevSG
	for rows.Next() {
		var d DevSG
		var sgs string
		if err := rows.Scan(&d.Array, &d.DevID, &d.NAA, &sgs); err != nil {
			return nil, err
		}
		if sgs != "" {
			d.SGs = strings.Split(sgs, ",")
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// LUNHostCounts is how many ESXi hosts see each LUN now (absent: not in the snapshot).
func (s *Snapshot) LUNHostCounts(ctx context.Context, naas []string) (map[string]int, error) {
	out := map[string]int{}
	if len(naas) == 0 {
		return out, nil
	}
	var args []any
	for _, n := range naas {
		args = append(args, strings.ToLower(n))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT naa, host_count FROM luns WHERE naa IN (`+marks(len(naas))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		var c int
		if err := rows.Scan(&n, &c); err != nil {
			return nil, err
		}
		out[n] = c
	}
	return out, rows.Err()
}

// HostFabricRefs gives the change-history refs of hosts ("vc/name"): the
// host and its HBA WWPNs, plus the fabrics and switches its HBAs log in to.
func (s *Snapshot) HostFabricRefs(ctx context.Context, hosts []string) (refs []string, fabrics []string, err error) {
	seen := map[string]bool{}
	fab := map[string]bool{}
	for _, h := range hosts {
		vc, name, _ := strings.Cut(h, "/")
		seen["host:"+h] = true
		rows, err := s.db.QueryContext(ctx, `SELECT b.wwpn, COALESCE(l.switch,''), COALESCE(sw.fabric,'') FROM hbas b JOIN hosts h ON h.id = b.host_id
JOIN vcenters c ON c.id = h.vc_id LEFT JOIN fabric_logins l ON l.wwpn = b.wwpn LEFT JOIN switches sw ON sw.name = l.switch
WHERE c.name = ? AND h.name = ?`, vc, name)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var w, sw, f string
			if err := rows.Scan(&w, &sw, &f); err != nil {
				rows.Close()
				return nil, nil, err
			}
			seen["wwpn:"+w] = true
			if sw != "" {
				seen["switch:"+sw] = true
			}
			if f != "" {
				fab[f] = true
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	for r := range seen {
		refs = append(refs, r)
	}
	for f := range fab {
		fabrics = append(fabrics, f)
	}
	return refs, fabrics, nil
}

// PFDomainState is a PowerFlex protection domain's health as the hourly
// inventory read it.
type PFDomainState struct {
	State         string // protectionDomainState (Active, ...)
	DegradedBytes int64  // sum over its pools
	RebuildBps    int64  // sum over its pools
	HealthRead    bool   // pool health was read
}

// PFDomains maps each SDS ("system/sds") to its protection domain
// ("system/pd"), and each domain to its health.
func (s *Snapshot) PFDomains(ctx context.Context) (map[string]string, map[string]PFDomainState, error) {
	sdsPD := map[string]string{}
	pds := map[string]PFDomainState{}
	rows, err := s.db.QueryContext(ctx, `SELECT d.system, d.name, COALESCE(d.state,''),
COALESCE((SELECT SUM(degraded_bytes) FROM pflex_pools p WHERE p.source = d.source AND p.pd_id = d.pd_id),0),
COALESCE((SELECT SUM(rebuild_bps) FROM pflex_pools p WHERE p.source = d.source AND p.pd_id = d.pd_id),0),
COALESCE((SELECT MAX(health_read) FROM pflex_pools p WHERE p.source = d.source AND p.pd_id = d.pd_id),0)
FROM pflex_pds d`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var sys, name string
		var st PFDomainState
		var hr int
		if err := rows.Scan(&sys, &name, &st.State, &st.DegradedBytes, &st.RebuildBps, &hr); err != nil {
			rows.Close()
			return nil, nil, err
		}
		st.HealthRead = hr > 0
		pds[sys+"/"+name] = st
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT x.system, x.name, COALESCE(d.name,'') FROM pflex_sds x
LEFT JOIN pflex_pds d ON d.source = x.source AND d.pd_id = x.pd_id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sys, name, pd string
		if err := rows.Scan(&sys, &name, &pd); err != nil {
			return nil, nil, err
		}
		if pd != "" {
			sdsPD[sys+"/"+name] = sys + "/" + pd
		}
	}
	return sdsPD, pds, rows.Err()
}
