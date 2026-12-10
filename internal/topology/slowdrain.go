package topology

import (
	"context"
	"database/sql"
)

// SlowDrainLogin is one ESXi HBA logged in on a switch port, with the VMs on
// its host (slow-drain protection coverage, docs/slow-drain-protection.md).
type SlowDrainLogin struct {
	Switch, Port, WWPN string
	Host               string // vc/host
	VMs                int    // VMs on that host
}

// SlowDrainLogins lists every switch-port login that is a known ESXi HBA,
// NPIV logins behind a UCS fabric interconnect's uplink included (they log
// in on the uplink port). Two reads: VM counts per host, then the logins.
func (s *Snapshot) SlowDrainLogins(ctx context.Context) ([]SlowDrainLogin, error) {
	vms := map[int64]int{}
	err := s.each(ctx, `SELECT host_id, count(*) FROM vms WHERE host_id IS NOT NULL GROUP BY host_id`, func(rs *sql.Rows) error {
		var id int64
		var n int
		if err := rs.Scan(&id, &n); err != nil {
			return err
		}
		vms[id] = n
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []SlowDrainLogin
	err = s.each(ctx, `SELECT fl.switch, fl.port, fl.wwpn, h.id, c.name || '/' || h.name FROM fabric_logins fl
JOIN hbas b ON b.wwpn = fl.wwpn JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
ORDER BY fl.switch, fl.port, fl.wwpn`, func(rs *sql.Rows) error {
		var l SlowDrainLogin
		var id int64
		if err := rs.Scan(&l.Switch, &l.Port, &l.WWPN, &id, &l.Host); err != nil {
			return err
		}
		l.VMs = vms[id]
		out = append(out, l)
		return nil
	})
	return out, err
}
