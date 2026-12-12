package topology

import (
	"context"
	"database/sql"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Real ESXi paths (docs/vcenter.md). A direct vCenter source reads each
// host's multipath table: for every device the HBA, the array port (target
// WWPN) and the path state. With it the VM path view stops guessing the
// array ports from zoning and masking: it shows the ports ESXi really uses,
// with their state, and moves zoned ports ESXi does not use to Unmasked.
// Without it (no vCenter source, an older snapshot) nothing changes.

// ESXPath is one ESXi path of a device through an HBA.
type ESXPath struct {
	Target string // array port WWPN
	State  string // active, standby, dead, off
	// HBA is ESXi's adapter name (vmhba2) and T its target number for this
	// array port (vmhba2:C0:T1), -1 when the export does not say.
	HBA string `json:",omitempty"`
	T   int
}

// addESXPaths fills ESXPaths and the targets' PathState of FC rows whose
// host a vCenter source reads.
func (s *Snapshot) addESXPaths(ctx context.Context, rows []PathRow) error {
	if len(rows) == 0 || !s.hasTable(ctx, "mp_its") {
		return nil
	}
	var naas []string
	seen := map[string]bool{}
	hosts := map[string]bool{}
	for _, r := range rows {
		if r.WWPN == "" {
			continue
		}
		hosts[r.VC+"\x00"+r.Host] = true
		if !seen[r.NAA] {
			seen[r.NAA] = true
			naas = append(naas, r.NAA)
		}
	}
	if len(naas) == 0 {
		return nil
	}
	type hk struct{ vc, host string }
	its := map[hk]string{} // (vc, host) + naa -> it
	hostID := map[hk]int64{}
	err := s.eachIn(ctx, `SELECT c.name, h.name, h.id, l.naa, mi.it FROM luns l JOIN host_luns hl ON hl.lun_id = l.id
JOIN mp_its mi ON mi.mp = hl.mp JOIN hosts h ON h.id = hl.host_id JOIN vcenters c ON c.id = h.vc_id WHERE l.naa IN (%s)`, naas, func(rs *sql.Rows) error {
		var vc, host, naa, it string
		var id int64
		if err := rs.Scan(&vc, &host, &id, &naa, &it); err != nil {
			return err
		}
		if hosts[vc+"\x00"+host] {
			its[hk{vc, host + "\x00" + naa}] = it
			hostID[hk{vc, host}] = id
		}
		return nil
	})
	if err != nil || len(hostID) == 0 {
		return err
	}
	var ids []string
	byID := map[string]hk{}
	for k, id := range hostID {
		v := itoa(int(id))
		ids = append(ids, v)
		byID[v] = k
	}
	nexus := map[hk][]kuparashit.ITNexus{}
	tcol := "NULL" // a snapshot from before the target column
	if s.hasColumn(ctx, "esx_its", "target") {
		tcol = "target"
	}
	err = s.eachIn(ctx, `SELECT host_id, idx, hba, hba_wwpn, target_wwpn, `+tcol+` FROM esx_its WHERE host_id IN (%s) ORDER BY host_id, idx`, ids, func(rs *sql.Rows) error {
		var id string
		var idx int
		var n kuparashit.ITNexus
		var tn sql.NullInt64
		if err := rs.Scan(&id, &idx, &n.HBA, &n.HBAWWPN, &n.TargetWWPN, &tn); err != nil {
			return err
		}
		if tn.Valid {
			t := int(tn.Int64)
			n.Target = &t
		}
		k := byID[id]
		l := nexus[k]
		for len(l) < idx {
			l = append(l, kuparashit.ITNexus{})
		}
		nexus[k] = append(l, n)
		return nil
	})
	if err != nil {
		return err
	}
	for i := range rows {
		r := &rows[i]
		it, ok := its[hk{r.VC, r.Host + "\x00" + r.NAA}]
		if !ok || r.WWPN == "" {
			continue
		}
		ns := nexus[hk{r.VC, r.Host}]
		r.ESXPathsRead = true
		r.ESXPaths = nil
		state := map[string]string{}
		tnum := map[string]int{}
		for _, p := range kuparashit.DecodeIT(it) {
			if p.Index >= len(ns) || !strings.EqualFold(ns[p.Index].HBAWWPN, r.WWPN) {
				continue
			}
			n := ns[p.Index]
			e := ESXPath{Target: n.TargetWWPN, State: p.State, HBA: n.HBA, T: -1}
			if n.Target != nil {
				e.T = *n.Target
				tnum[strings.ToLower(n.TargetWWPN)] = e.T
			}
			r.ESXPaths = append(r.ESXPaths, e)
			state[strings.ToLower(n.TargetWWPN)] = p.State
		}
		useESXPaths(r, state)
		for i := range r.Targets {
			if t, ok := tnum[strings.ToLower(r.Targets[i].WWPN)]; ok {
				r.Targets[i].ESXHBA, r.Targets[i].ESXT = ns0HBA(r.ESXPaths), &t
			}
		}
	}
	return nil
}

// useESXPaths keeps in Targets the ports ESXi uses (with their state), moves
// zoned ports it does not use to Unmasked and adds used ports SANset did not
// find zoned (a switch not polled).
func useESXPaths(r *PathRow, state map[string]string) {
	var keep, drop []Target
	have := map[string]bool{}
	for _, t := range append(append([]Target{}, r.Targets...), r.Unmasked...) {
		k := strings.ToLower(t.WWPN)
		if have[k] {
			continue
		}
		have[k] = true
		if st, ok := state[k]; ok {
			t.PathState = st
			keep = append(keep, t)
		} else {
			t.PathState = ""
			drop = append(drop, t)
		}
	}
	for _, p := range r.ESXPaths {
		if k := strings.ToLower(p.Target); !have[k] {
			have[k] = true
			t := Target{WWPN: p.Target, PathState: p.State}
			t.setVendor()
			keep = append(keep, t)
		}
	}
	r.Targets, r.Unmasked = keep, drop
}

// ns0HBA is the ESXi adapter name of a row's paths (one HBA per row).
func ns0HBA(ps []ESXPath) string {
	for _, p := range ps {
		if p.HBA != "" {
			return p.HBA
		}
	}
	return ""
}
