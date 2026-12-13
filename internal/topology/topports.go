package topology

import (
	"context"
	"database/sql"
	"errors"
)

// PortExtra is what the top ports list adds to a FabricPort: the port's
// speed, how many ESXi hosts log in on it, and the UCS FI behind it.
type PortExtra struct {
	Speed string
	Hosts int    // distinct ESXi hosts with an HBA logged in on the port
	FI    string // "domain/A" when a UCS FI uplink or vHBA logs in on it
}

// PortExtras returns PortExtra per "switch/port" for every polled port,
// in four flat reads (no per-port query: ~6,000 ports at full scale).
func (s *Snapshot) PortExtras(ctx context.Context) (map[string]PortExtra, error) {
	out := map[string]PortExtra{}
	err := s.each(ctx, "SELECT switch, port, COALESCE(speed,'') FROM switch_ports", func(rs *sql.Rows) error {
		var sw, p, sp string
		if err := rs.Scan(&sw, &p, &sp); err != nil {
			return err
		}
		out[sw+"/"+p] = PortExtra{Speed: sp}
		return nil
	})
	if err != nil {
		return nil, err
	}
	hostOf := map[string]int64{}
	if err := s.each(ctx, "SELECT wwpn, min(host_id) FROM hbas GROUP BY wwpn", func(rs *sql.Rows) error {
		var w string
		var h int64
		if err := rs.Scan(&w, &h); err != nil {
			return err
		}
		hostOf[w] = h
		return nil
	}); err != nil {
		return nil, err
	}
	fiOf := map[string]string{}
	if err := s.each(ctx, `SELECT wwpn, domain || '/' || fi FROM ucs_vhbas
UNION ALL SELECT wwpn, domain || '/' || fi FROM ucs_uplinks WHERE wwpn IS NOT NULL AND wwpn != ''`, func(rs *sql.Rows) error {
		var w, f string
		if err := rs.Scan(&w, &f); err != nil {
			return err
		}
		fiOf[w] = f
		return nil
	}); err != nil {
		return nil, err
	}
	hosts := map[string]map[int64]bool{}
	err = s.each(ctx, "SELECT switch, port, wwpn FROM fabric_logins", func(rs *sql.Rows) error {
		var sw, p, w string
		if err := rs.Scan(&sw, &p, &w); err != nil {
			return err
		}
		k := sw + "/" + p
		e := out[k]
		if h, ok := hostOf[w]; ok {
			if hosts[k] == nil {
				hosts[k] = map[int64]bool{}
			}
			hosts[k][h] = true
			e.Hosts = len(hosts[k])
		}
		if f := fiOf[w]; f != "" && (e.FI == "" || f < e.FI) {
			e.FI = f
		}
		out[k] = e
		return nil
	})
	return out, err
}

// ErrNoSwitch and ErrNoPort: the topology knows the switch list (or the
// switch's ports) and the name asked for is not in it.
var (
	ErrNoSwitch = errors.New("no such switch")
	ErrNoPort   = errors.New("no such port on this switch")
)

// SwitchPortInfo returns the fabric and speed of one port, ErrNoSwitch or
// ErrNoPort when the topology does not have it. A port-channel known only
// from its members ("show port-channel database") counts as known.
func (s *Snapshot) SwitchPortInfo(ctx context.Context, sw, port string) (fabric, speed string, err error) {
	q := "SELECT fabric FROM switches WHERE name = ?1"
	if s.hasTable(ctx, "port_fabrics") { // a switch that carries both fabrics: the port's own
		q = "SELECT COALESCE((SELECT fabric FROM port_fabrics WHERE switch = ?1 AND port = ?2), fabric) FROM switches WHERE name = ?1"
	}
	if err := s.db.QueryRowContext(ctx, q, sw, port).Scan(&fabric); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", ErrNoSwitch
		}
		return "", "", err
	}
	err = s.db.QueryRowContext(ctx, "SELECT COALESCE(speed,'') FROM switch_ports WHERE switch = ? AND port = ?", sw, port).Scan(&speed)
	if errors.Is(err, sql.ErrNoRows) && s.hasTable(ctx, "port_channel_members") {
		var one int
		err = s.db.QueryRowContext(ctx, "SELECT 1 FROM port_channel_members WHERE switch = ? AND channel = ? LIMIT 1", sw, port).Scan(&one)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fabric, "", ErrNoPort
	}
	return fabric, speed, err
}
