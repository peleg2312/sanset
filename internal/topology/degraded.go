package topology

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// HostDegraded is a host that already runs with a storage path down: no
// working HBA (PathsNone), working HBAs on one fabric only (PathsOne: one
// more failure and it loses storage), or an HBA down while both fabrics
// still work (PathsDegraded). The host and VM pages show Line as one
// warning; the maintenance impact and change plan lists flag these hosts.
// An HBA whose login is not known (hba_login_unknown: a switch unread, NPV
// logins through a UCS FI) is never counted as down: the host list calls
// such a host "unknown", and so does this.
type HostDegraded struct {
	State string    // PathsNone | PathsOne | PathsDegraded
	Line  string    // plain words: what is down
	Down  []DownHBA `json:",omitempty"` // the HBAs that are down, for links (empty from the host list alone)
}

// DownHBA is one HBA that does not carry a path, and why.
type DownHBA struct {
	WWPN, Fabric string
	Why          string // "not logged in" | "in no zone" | "array ports down"
	// Switch, Port: where it logs in (only when it does); UCSDomain, FISide: its fabric interconnect.
	Switch, Port      string `json:",omitempty"`
	UCSDomain, FISide string `json:",omitempty"`
}

// HBAPathState is one HBA's part in its host's path state (hostPathsCTE's hb row).
type HBAPathState struct {
	Hop      HBAHop
	LoggedIn bool // some polled switch sees it log in
	Up       bool // logged in, zoned (or no zoneset read) and an array port it is zoned to is up
	Unknown  bool // logged in nowhere SANset read, but a switch is unread: not known, not down
}

// DegradedOf says why a host with path state p already runs degraded, or
// nil when it does not (ok, or not known). hbas, when given, names the HBAs
// that are down; without them (the host list) the line says only which
// fabric is left.
func DegradedOf(p HostPaths, hbas []HBAPathState) *HostDegraded {
	if p.State != PathsNone && p.State != PathsOne && p.State != PathsDegraded {
		return nil
	}
	d := &HostDegraded{State: p.State}
	for _, h := range hbas {
		if h.Up || (h.Unknown && !h.LoggedIn) {
			continue
		}
		x := DownHBA{WWPN: h.Hop.WWPN, Fabric: h.Hop.Fabric, Switch: h.Hop.Switch, Port: h.Hop.Port, UCSDomain: h.Hop.UCSDomain, FISide: h.Hop.FISide}
		if x.Fabric == "" {
			x.Fabric = h.Hop.FISide // a logged-out HBA has no switch to tell its fabric; its FI side does
		}
		switch {
		case !h.LoggedIn:
			x.Why, x.Switch, x.Port = "not logged in", "", ""
		case h.Hop.Zones == 0:
			x.Why = "in no zone"
		default:
			x.Why = "array ports down"
		}
		d.Down = append(d.Down, x)
	}
	// On one fabric: the HBAs worth naming are those of the lost fabric.
	down := d.Down
	if p.State == PathsOne {
		down = slices.DeleteFunc(slices.Clone(d.Down), func(x DownHBA) bool { return slices.Contains(p.Fabrics, x.Fabric) })
	}
	var parts []string
	for i, x := range down {
		if i == 2 {
			parts = append(parts, fmt.Sprintf("%d more HBAs down", len(down)-2))
			break
		}
		f := "fabric " + x.Fabric
		if x.Fabric == "" {
			f = "fabric not known:"
		}
		parts = append(parts, fmt.Sprintf("%s HBA %s %s", f, x.WWPN, x.Why))
	}
	what := strings.Join(parts, ", ")
	switch p.State {
	case PathsNone:
		if what == "" {
			what = "no HBA is logged in and zoned"
		}
		d.Line = "No working storage path: " + what + "."
	case PathsOne:
		f := strings.Join(p.Fabrics, "")
		if what == "" {
			what = "no working HBA on the other fabric"
		}
		d.Line = fmt.Sprintf("Already on one fabric (%s): %s. One more failure on fabric %s cuts its storage off.", f, what, f)
	case PathsDegraded:
		if what == "" {
			what = "an HBA is down"
		}
		d.Line = "Already running with an HBA down (both fabrics still work): " + what + "."
	}
	return d
}

// hostHops is each HBA of a host with its fabric hop, FI and zone count in
// one query (wwpn_hop and ucs_vhbas hold at most one row per WWPN).
func (s *Snapshot) hostHops(ctx context.Context, id int64) ([]HBAHop, error) {
	lu := "''" // older snapshots have no hba_login_unknown
	if s.hasTable(ctx, "hba_login_unknown") {
		lu = "COALESCE((SELECT why FROM hba_login_unknown lu WHERE lu.wwpn = b.wwpn), '')"
	}
	hr, err := s.db.QueryContext(ctx, strings.Replace(`SELECT b.wwpn, COALESCE(hop.fabric,''), COALESCE(hop.switch,''), COALESCE(hop.port,''),
  COALESCE(u.domain,''), COALESCE(u.fi,''), COALESCE(u.profile,''), COALESCE(u.server,''), (SELECT count(DISTINCT z.fabric || '/' || COALESCE(z.vsan,0) || '/' || z.name) FROM zone_members zm JOIN zones z ON z.id = zm.zone_id WHERE zm.wwpn = b.wwpn),
  COALESCE(i.model,''), COALESCE(i.driver,''), COALESCE(i.firmware,''),
  COALESCE(sp.state,''), COALESCE(sp.speed,''),
  (SELECT count(*) FROM ucs_uplinks x WHERE x.domain = u.domain AND x.fi = u.fi),
  (SELECT count(*) FROM ucs_uplinks x WHERE x.domain = u.domain AND x.fi = u.fi AND lower(x.state) = 'up'),
  @LU@
FROM hbas b LEFT JOIN wwpn_hop hop ON hop.wwpn = b.wwpn LEFT JOIN ucs_vhbas u ON u.wwpn = b.wwpn
LEFT JOIN hba_info i ON i.wwpn = b.wwpn AND i.host_id = b.host_id
LEFT JOIN switch_ports sp ON sp.switch = hop.switch AND sp.port = hop.port
WHERE b.host_id = ? ORDER BY b.wwpn`, "@LU@", lu, 1), id)
	if err != nil {
		return nil, err
	}
	defer hr.Close()
	var out []HBAHop
	for hr.Next() {
		var h HBAHop
		var srv string
		if err := hr.Scan(&h.WWPN, &h.Fabric, &h.Switch, &h.Port, &h.UCSDomain, &h.FISide, &h.Profile, &srv, &h.Zones, &h.Model, &h.Driver, &h.Firmware,
			&h.PortState, &h.PortSpeed, &h.FIUplinks, &h.FIUplinksUp, &h.LoginUnknown); err != nil {
			return nil, err
		}
		h.Server = ucsServerKey(srv)
		out = append(out, h)
	}
	return out, hr.Err()
}

// hostDegraded is DegradedOf for one host, by the host list's own rules
// (hostPathsCTE): the same state the Hosts tab's Path problems shows.
func (s *Snapshot) hostDegraded(ctx context.Context, id int64, hops []HBAHop) (*HostDegraded, error) {
	cte := s.pathsCTE(ctx)
	var p HostPaths
	var f1, f2 string
	err := s.db.QueryRowContext(ctx, cte+`SELECT st, li, up, COALESCE(f1,''), COALESCE(f2,'') FROM ps WHERE host_id = ?`, id).Scan(&p.State, &p.LoggedIn, &p.Up, &f1, &f2)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // no HBA listed: not known
	}
	if err != nil {
		return nil, err
	}
	for _, f := range []string{f1, f2} {
		if f != "" && !slices.Contains(p.Fabrics, f) {
			p.Fabrics = append(p.Fabrics, f)
		}
	}
	if p.State != PathsNone && p.State != PathsOne && p.State != PathsDegraded {
		return nil, nil
	}
	byWWPN := map[string]HBAHop{}
	for _, h := range hops {
		byWWPN[h.WWPN] = h
	}
	var hbas []HBAPathState
	err = s.each(ctx, cte+`SELECT wwpn, COALESCE(fabric,''), li, up, unk FROM hb WHERE host_id = ? ORDER BY wwpn`, func(rs *sql.Rows) error {
		var x HBAPathState
		var fab string
		if err := rs.Scan(&x.Hop.WWPN, &fab, &x.LoggedIn, &x.Up, &x.Unknown); err != nil {
			return err
		}
		if h, ok := byWWPN[x.Hop.WWPN]; ok {
			x.Hop = h
		} else {
			x.Hop.Fabric = fab
		}
		hbas = append(hbas, x)
		return nil
	}, id)
	if err != nil {
		return nil, err
	}
	return DegradedOf(p, hbas), nil
}

// vmHostDegraded is hostDegraded for a VM's host (nil without a host).
func (s *Snapshot) vmHostDegraded(ctx context.Context, vmID int64) (*HostDegraded, error) {
	var hostID sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT host_id FROM vms WHERE id = ?`, vmID).Scan(&hostID); err != nil || !hostID.Valid {
		return nil, err
	}
	hops, err := s.hostHops(ctx, hostID.Int64)
	if err != nil {
		return nil, err
	}
	return s.hostDegraded(ctx, hostID.Int64, hops)
}
