package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"
)

// FIUplink is one FC uplink port of a fabric interconnect, with where its
// own pWWN logged in on the MDS (the FI is in NPV mode: each uplink is an
// NP port that logs in on one MDS F port, or a member of a SAN port-channel
// that lands on an MDS port-channel).
type FIUplink struct {
	Port, PortChannel, State string
	Speed, MaxSpeed          int // Gbps, 0 when not reported
	Xcvr                     string
	WWPN                     string
	Switch, SwitchPort       string // the MDS port it logged in on, "" when not seen
	Fabric                   string
	Pinned                   int // vHBAs the FI pinned to this port (dcxVc); -1 when not reported
}

// FIPortChannel is one SAN port-channel of a fabric interconnect.
type FIPortChannel struct {
	ID, Name, State    string
	Speed              int // Gbps: the sum of its members that are up (else fabricFcSanPc's speed)
	Members, MembersUp int
	Switch, SwitchPort string // the MDS port (port-channel) its members land on, when one
	// SwitchPorts: how many MDS ports its members land on when they are all on
	// one switch but SANset knows no MDS port-channel holding them (SwitchPort "").
	SwitchPorts int `json:",omitempty"`
	Pinned      int // vHBAs pinned to it; -1 when not reported
	// MDSMembers: the member ports of the MDS port-channel it lands on (an F
	// port-channel's counters, TxWait above all, are per member).
	MDSMembers []string `json:",omitempty"`
}

// FIVHBA is one server vHBA carried by the FI.
type FIVHBA struct {
	WWPN, VHBA, Profile, Server string
	VC, Host                    string // the ESXi host with this HBA, "" when not an ESXi HBA
	Pinned                      string // "1/25", "pc-10", "" when not reported
	Switch, SwitchPort          string // where the vHBA logged in on the MDS
	// LoginOnly: UCS gave no readable WWPN for this vHBA; it is here because
	// it logged in on this FI's uplink port (no vHBA, profile or pinning).
	LoginOnly bool `json:",omitempty"`
}

// FIPage is one fabric interconnect: its uplinks, port-channels and vHBAs.
type FIPage struct {
	Domain, Side, Site string
	Uplinks            []FIUplink
	PortChannels       []FIPortChannel
	VHBAs              []FIVHBA
	// PinningKnown: the source reported the FI's pinning (dcxVc). When
	// not, a vHBA's uplink is inferred from the MDS port it logged in on.
	PinningKnown bool
	// Peer is the other FI of the domain ("A" for "B"), "" when UCS
	// reported only one side.
	Peer string
	// Stale: UCS Central cannot see the domain now; the FI numbers are the
	// last good read, kept since StaleSince, for StaleReason.
	Stale       bool      `json:",omitempty"`
	StaleReason string    `json:",omitempty"`
	StaleSince  time.Time `json:",omitzero"`
}

// FIDetail reads one fabric interconnect. side is "A" or "B".
func (s *Snapshot) FIDetail(ctx context.Context, domain, side string) (*FIPage, error) {
	side = strings.ToUpper(side)
	p := &FIPage{Domain: domain, Side: side}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM ucs_vhbas WHERE domain = ? AND fi = ?) + (SELECT count(*) FROM ucs_uplinks WHERE domain = ? AND fi = ?)`,
		domain, side, domain, side).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, &UnknownError{Kind: "fi", Value: domain + "/" + side}
	}
	peer := map[string]string{"A": "B", "B": "A"}[side]
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ucs_vhbas WHERE domain = ? AND fi = ?) OR EXISTS (SELECT 1 FROM ucs_uplinks WHERE domain = ? AND fi = ?)`,
		domain, peer, domain, peer).Scan(&n); err == nil && n == 1 {
		p.Peer = peer
	}
	if s.hasTable(ctx, "ucs_domain_state") {
		var since int64
		err := s.db.QueryRowContext(ctx, `SELECT reason, since FROM ucs_domain_state WHERE domain = ?`, domain).Scan(&p.StaleReason, &since)
		if err == nil {
			p.Stale, p.StaleSince = true, time.Unix(since, 0).UTC()
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	info := s.hasTable(ctx, "ucs_uplink_info")
	q := `SELECT u.port, u.pc, COALESCE(u.state,''), COALESCE(u.wwpn,''), COALESCE(l.switch,''), COALESCE(l.port,''), COALESCE(l.fabric,''), `
	if info {
		q += `COALESCE(i.speed,0), COALESCE(i.max_speed,0), COALESCE(i.xcvr,'') FROM ucs_uplinks u LEFT JOIN ucs_uplink_info i ON i.domain = u.domain AND i.fi = u.fi AND i.port = u.port`
	} else {
		q += `0, 0, '' FROM ucs_uplinks u`
	}
	q += ` LEFT JOIN fabric_logins l ON l.wwpn = u.wwpn WHERE u.domain = ? AND u.fi = ? ORDER BY u.port, l.switch, l.port`
	seen := map[string]bool{}
	err := s.each(ctx, q, func(rs *sql.Rows) error {
		var u FIUplink
		if err := rs.Scan(&u.Port, &u.PortChannel, &u.State, &u.WWPN, &u.Switch, &u.SwitchPort, &u.Fabric, &u.Speed, &u.MaxSpeed, &u.Xcvr); err != nil {
			return err
		}
		if seen[u.Port] { // an uplink pWWN seen on two switches: the first
			return nil
		}
		seen[u.Port] = true
		u.Pinned = -1
		p.Uplinks = append(p.Uplinks, u)
		return nil
	}, domain, side)
	if err != nil {
		return nil, err
	}
	sort.Slice(p.Uplinks, func(i, j int) bool { return portLess(p.Uplinks[i].Port, p.Uplinks[j].Port) })

	pins := map[string]string{}
	if s.hasTable(ctx, "ucs_pins") {
		err := s.each(ctx, "SELECT wwpn, pinned FROM ucs_pins WHERE domain = ? AND fi = ?", func(rs *sql.Rows) error {
			var w, pin string
			if err := rs.Scan(&w, &pin); err != nil {
				return err
			}
			pins[w] = pin
			return nil
		}, domain, side)
		if err != nil {
			return nil, err
		}
	}
	p.PinningKnown = len(pins) > 0

	err = s.each(ctx, `SELECT v.wwpn, COALESCE(v.vhba,''), COALESCE(v.profile,''), COALESCE(v.server,''),
 COALESCE((SELECT c.name || char(31) || h.name FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id WHERE b.wwpn = v.wwpn ORDER BY c.name, h.name LIMIT 1), ''),
 COALESCE((SELECT l.switch || char(31) || l.port FROM wwpn_hop l WHERE l.wwpn = v.wwpn), '')
FROM ucs_vhbas v WHERE v.domain = ? AND v.fi = ? ORDER BY v.wwpn`, func(rs *sql.Rows) error {
		var v FIVHBA
		var host, login string
		if err := rs.Scan(&v.WWPN, &v.VHBA, &v.Profile, &v.Server, &host, &login); err != nil {
			return err
		}
		if vc, h, ok := strings.Cut(host, "\x1f"); ok {
			v.VC, v.Host = vc, h
		}
		if sw, port, ok := strings.Cut(login, "\x1f"); ok {
			v.Switch, v.SwitchPort = sw, port
		}
		v.Pinned = pins[v.WWPN]
		v.LoginOnly = v.VHBA == "" && v.Profile == "" && v.Server == ""
		p.VHBAs = append(p.VHBAs, v)
		return nil
	}, domain, side)
	if err != nil {
		return nil, err
	}

	// Port-channels: from fabricFcSanPc when read, else from the members.
	pcs := map[string]*FIPortChannel{}
	var order []string
	get := func(id string) *FIPortChannel {
		if pcs[id] == nil {
			pcs[id] = &FIPortChannel{ID: id, Pinned: -1}
			order = append(order, id)
		}
		return pcs[id]
	}
	if s.hasTable(ctx, "ucs_pcs") {
		err := s.each(ctx, "SELECT pc, name, state, speed FROM ucs_pcs WHERE domain = ? AND fi = ?", func(rs *sql.Rows) error {
			var id, name, state string
			var speed int
			if err := rs.Scan(&id, &name, &state, &speed); err != nil {
				return err
			}
			pc := get(id)
			pc.Name, pc.State, pc.Speed = name, state, speed
			return nil
		}, domain, side)
		if err != nil {
			return nil, err
		}
	}
	landing := map[string]map[[2]string]bool{}
	for _, u := range p.Uplinks {
		if u.PortChannel == "" {
			continue
		}
		pc := get(u.PortChannel)
		pc.Members++
		if isUp(u.State) {
			pc.MembersUp++
		}
		if u.Switch != "" {
			if landing[pc.ID] == nil {
				landing[pc.ID] = map[[2]string]bool{}
			}
			landing[pc.ID][[2]string{u.Switch, u.SwitchPort}] = true
		}
	}
	sort.Slice(order, func(i, j int) bool { return portLess(order[i], order[j]) })
	// An F port-channel (site: UCS FIs in NPV mode, TF trunking): the members
	// log in nowhere, the FI logs in on the MDS port-channel and its vHBAs
	// FDISC behind it. With one port-channel that no member landing places,
	// it lands where all the FI's logged-in vHBAs do.
	var unplaced []string
	for _, id := range order {
		if len(landing[id]) == 0 {
			unplaced = append(unplaced, id)
		}
	}
	if len(unplaced) == 1 && len(order) == 1 {
		at := map[[2]string]bool{}
		for _, v := range p.VHBAs {
			if v.Switch != "" {
				at[[2]string{v.Switch, v.SwitchPort}] = true
			}
		}
		if len(at) == 1 {
			landing[unplaced[0]] = at
		}
	}
	speedOf := map[string]int{}
	for _, u := range p.Uplinks {
		if u.PortChannel != "" && isUp(u.State) {
			speedOf[u.PortChannel] += u.Speed
		}
	}
	for _, id := range order {
		pc := pcs[id]
		// fabricFcSanPc reports its members' speed; the channel carries the
		// sum of the members that are up.
		if speedOf[id] > 0 {
			pc.Speed = speedOf[id]
		}
		if pc.State == "" && pc.Members > 0 {
			pc.State = "up"
			if pc.MembersUp == 0 {
				pc.State = "down"
			}
		}
		if len(landing[id]) == 1 {
			for k := range landing[id] {
				pc.Switch, pc.SwitchPort = k[0], k[1]
			}
		} else if len(landing[id]) > 1 {
			// Each member lands on its own MDS port: name the MDS port-channel
			// that bundles them, or say "switch, N ports".
			sw, ports := "", []string{}
			for k := range landing[id] {
				if sw != "" && k[0] != sw {
					sw = ""
					break
				}
				sw = k[0]
				ports = append(ports, k[1])
			}
			if sw != "" {
				pc.Switch, pc.SwitchPorts = sw, len(ports)
				if ch, err := s.mdsChannelOf(ctx, sw, ports); err != nil {
					return nil, err
				} else if ch != "" {
					pc.SwitchPort, pc.SwitchPorts = ch, 0
				}
			}
		}
		if strings.HasPrefix(portNameKey(pc.SwitchPort), "port-channel") {
			ms, err := s.mdsMembers(ctx, pc.Switch, pc.SwitchPort)
			if err != nil {
				return nil, err
			}
			pc.MDSMembers = ms
		}
		p.PortChannels = append(p.PortChannels, *pc)
	}
	if p.PinningKnown {
		count := map[string]int{}
		for _, v := range p.VHBAs {
			count[v.Pinned]++
		}
		for i := range p.Uplinks {
			p.Uplinks[i].Pinned = count[p.Uplinks[i].Port]
		}
		for i := range p.PortChannels {
			p.PortChannels[i].Pinned = count["pc-"+p.PortChannels[i].ID]
		}
	}
	p.Site = s.SiteMap(ctx, SiteUCS)[domain]
	return p, nil
}

func isUp(state string) bool {
	st := strings.ToLower(state)
	return st == "up" || st == "link-up"
}

// HostFIs maps each ESXi host ("vc/host") to the fabric interconnects its
// HBAs go through ("domain/A"), by WWPN.
func (s *Snapshot) HostFIs(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	err := s.each(ctx, `SELECT DISTINCT c.name, h.name, u.domain, u.fi FROM ucs_vhbas u JOIN hbas b ON b.wwpn = u.wwpn
JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id ORDER BY c.name, h.name, u.domain, u.fi`, func(rs *sql.Rows) error {
		var vc, host, dom, fi string
		if err := rs.Scan(&vc, &host, &dom, &fi); err != nil {
			return err
		}
		k := vc + "/" + host
		out[k] = append(out[k], dom+"/"+fi)
		return nil
	})
	return out, err
}

// FIUplinkPort is one FI uplink and the MDS port its pWWN logged in on.
type FIUplinkPort struct{ Domain, Side, Port, State, Switch, SwitchPort string }

// FIUplinkPorts lists every FI uplink with its MDS port ("" when not seen).
func (s *Snapshot) FIUplinkPorts(ctx context.Context) ([]FIUplinkPort, error) {
	var out []FIUplinkPort
	err := s.each(ctx, `SELECT u.domain, u.fi, u.port, COALESCE(u.state,''), COALESCE(min(l.switch),''), COALESCE(min(l.port),'')
FROM ucs_uplinks u LEFT JOIN fabric_logins l ON l.wwpn = u.wwpn GROUP BY u.domain, u.fi, u.port ORDER BY u.domain, u.fi, u.port`, func(rs *sql.Rows) error {
		var p FIUplinkPort
		if err := rs.Scan(&p.Domain, &p.Side, &p.Port, &p.State, &p.Switch, &p.SwitchPort); err != nil {
			return err
		}
		out = append(out, p)
		return nil
	})
	return out, err
}

// mdsChannelOf is the one MDS port-channel that holds every given port of the
// switch, or "" (no port-channel table, members in none or in several).
func (s *Snapshot) mdsChannelOf(ctx context.Context, sw string, ports []string) (string, error) {
	if !s.hasTable(ctx, "port_channel_members") {
		return "", nil
	}
	pj, _ := json.Marshal(ports)
	chans := map[string]int{}
	err := s.each(ctx, "SELECT channel FROM port_channel_members WHERE switch = ? AND member IN (SELECT value FROM json_each(?))", func(rs *sql.Rows) error {
		var c string
		if err := rs.Scan(&c); err != nil {
			return err
		}
		chans[c]++
		return nil
	}, sw, string(pj))
	if err != nil || len(chans) != 1 {
		return "", err
	}
	for c, n := range chans {
		if n == len(ports) {
			return c, nil
		}
	}
	return "", nil
}

// mdsMembers lists the member ports of MDS port-channel ch of switch sw.
func (s *Snapshot) mdsMembers(ctx context.Context, sw, ch string) ([]string, error) {
	if !s.hasTable(ctx, "port_channel_members") {
		return nil, nil
	}
	var out []string
	err := s.each(ctx, "SELECT member FROM port_channel_members WHERE switch = ? AND channel = ? ORDER BY member", func(rs *sql.Rows) error {
		var m string
		if err := rs.Scan(&m); err != nil {
			return err
		}
		out = append(out, m)
		return nil
	}, sw, ch)
	return out, err
}

// ucsServerRe finds the server part of a UCS dn (as ucs.ServerKey).
var ucsServerRe = regexp.MustCompile(`(chassis-\d+/blade-\d+|rack-unit-\d+)`)

// ucsServerKey gives "chassis-1/blade-3" of "sys/chassis-1/blade-3" (UCS
// Manager pnDn) or "chassis-1/blade-3" (Central): the label the UCS
// server-port series carry. "" when the dn names no server.
func ucsServerKey(dn string) string { return ucsServerRe.FindString(dn) }
