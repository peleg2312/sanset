package topology

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// The fabric map (docs/fabric-map.md): every polled switch with its model
// and what logs in on it, and every ISL joined end to end from "show
// topology". A link is listed once, from the switch whose name sorts first.

// MapSwitch is one switch on the map.
type MapSwitch struct {
	Name, Fabric, Site        string
	Hostname, MgmtIP, Version string
	Model, Serial, Desc       string
	Ports, PortsUp, Logins    int
	Hosts, Storage, FIs       int // logins: ESXi HBAs, array front-end ports (PowerMax, NetApp), UCS FI uplinks
	ISLsRead                  bool
	HW                        *mds.Hardware `json:"-"`
	HWRead                    bool
	FanBad, PowerBad, TempHot int    // items not ok
	LicenceSoon               string // earliest licence end date within 90 days, "" when none
}

// MapLink is one ISL (an E/TE port or port-channel) with both ends.
type MapLink struct {
	A, APort, B, BPort string
	Speed              string // of the A end, as the switch says
	State              string // of the A end
	BState             string // of the B end ("" when the far switch is not polled)
	Members            int    // port-channel members (0 for a single port)
	MembersUp          int
	VSAN               int
	OneSided           bool // only one end listed the other (the far switch's read is older or refused)
}

// MapISL is an ISL whose far end is not a polled switch, or an E/TE port with no topology row.
type MapISL struct {
	Switch, Port, State, Speed string
	PeerName, PeerIP, PeerPort string
	PeerDomain                 int
	Why                        string // "not polled" | "no peer read" | "peers not read" (the switch's topology was never read)
}

// FabricMap is the whole map.
type FabricMap struct {
	Known     bool // false on a snapshot built before ISL peers were read
	Switches  []MapSwitch
	Links     []MapLink
	Unmatched []MapISL
}

// FabricMap reads the map once per snapshot.
func (s *Snapshot) FabricMap(ctx context.Context) (*FabricMap, error) {
	sws, err := s.Switches(ctx)
	if err != nil {
		return nil, err
	}
	pcs, err := s.PortChannels(ctx)
	if err != nil {
		return nil, err
	}
	s.swMu.Lock()
	defer s.swMu.Unlock()
	if s.fmap != nil {
		return s.fmap, nil
	}
	out := &FabricMap{Switches: []MapSwitch{}, Links: []MapLink{}, Unmatched: []MapISL{}}
	idx := map[string]int{}
	for _, w := range sws {
		idx[w.Name] = len(out.Switches)
		out.Switches = append(out.Switches, MapSwitch{Name: w.Name, Fabric: w.Fabric, Site: w.Site, Ports: w.Ports, PortsUp: w.PortsUp, Logins: w.Logins, Hosts: w.HostHBAs})
	}
	// Array ports and FI uplinks per switch.
	rows, err := s.db.QueryContext(ctx, `
SELECT l.switch,
  sum(CASE WHEN EXISTS (SELECT 1 FROM pmax_ports p WHERE p.wwpn = l.wwpn) OR EXISTS (SELECT 1 FROM ontap_lifs n WHERE n.wwpn = l.wwpn) THEN 1 ELSE 0 END),
  -- FI uplinks: the ports an FI uplink logs in on (an F port-channel's
  -- members log in nowhere: the FI logs in on the channel), or that two or
  -- more UCS vHBAs share (an NPV uplink whose own pWWN UCS did not give).
  -- Not a port with one vHBA: that is a host's own login (UX audit F137:
  -- "459 FI uplinks" counted every vHBA's port).
  (SELECT count(*) FROM (
     SELECT f.port FROM fabric_logins f WHERE f.switch = l.switch AND EXISTS (SELECT 1 FROM ucs_uplinks u WHERE u.wwpn = f.wwpn)
     UNION
     SELECT f.port FROM fabric_logins f JOIN ucs_vhbas v ON v.wwpn = f.wwpn WHERE f.switch = l.switch GROUP BY f.port HAVING count(*) >= 2))
FROM fabric_logins l GROUP BY l.switch`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sw string
		var st, fi int
		if err := rows.Scan(&sw, &st, &fi); err != nil {
			rows.Close()
			return nil, err
		}
		if i, ok := idx[sw]; ok {
			out.Switches[i].Storage, out.Switches[i].FIs = st, fi
		}
	}
	rows.Close()
	if !s.hasTable(ctx, "isl_peers") {
		s.fmap = out
		return out, nil
	}
	out.Known = true
	rows, err = s.db.QueryContext(ctx, `SELECT switch, hostname, mgmt_ip, version, isls_read, COALESCE(hw,'') FROM switch_hw`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sw, host, ip, ver, hw string
		var read bool
		if err := rows.Scan(&sw, &host, &ip, &ver, &read, &hw); err != nil {
			rows.Close()
			return nil, err
		}
		i, ok := idx[sw]
		if !ok {
			continue
		}
		m := &out.Switches[i]
		m.Hostname, m.MgmtIP, m.Version, m.ISLsRead = host, ip, ver, read
		if hw != "" {
			var h mds.Hardware
			if json.Unmarshal([]byte(hw), &h) == nil {
				m.HW, m.HWRead = &h, true
				m.Model, m.Serial, m.Desc = h.Model()
				for _, f := range h.Fans {
					if !f.OK {
						m.FanBad++
					}
				}
				for _, p := range h.Power {
					if !p.OK {
						m.PowerBad++
					}
				}
				for _, t := range h.Temps {
					if t.Minor > 0 && t.Celsius >= t.Minor {
						m.TempHot++
					}
				}
			}
		}
	}
	rows.Close()

	// Port state and speed, for both ends.
	type pinfo struct {
		state, speed, mode string
		logins             int
	}
	ports := map[string]pinfo{}
	rows, err = s.db.QueryContext(ctx, `SELECT switch, port, COALESCE(state,''), COALESCE(speed,''), COALESCE(mode,''), logins FROM switch_ports
WHERE port LIKE '%channel%' OR upper(mode) IN ('E','TE') OR port IN (SELECT port FROM isl_peers i WHERE i.switch = switch_ports.switch)`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sw, p string
		var x pinfo
		if err := rows.Scan(&sw, &p, &x.state, &x.speed, &x.mode, &x.logins); err != nil {
			rows.Close()
			return nil, err
		}
		ports[sw+"/"+p] = x
	}
	rows.Close()

	type peer struct {
		sw, port, peerSw, peerPort, name, ip string
		vsan, dom                            int
	}
	var ps []peer
	listed := map[string]bool{} // switch/port with a topology row
	rows, err = s.db.QueryContext(ctx, `SELECT switch, port, COALESCE(vsan,0), peer_switch, peer_port, peer_name, peer_ip, COALESCE(peer_domain,0) FROM isl_peers ORDER BY switch, port`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p peer
		if err := rows.Scan(&p.sw, &p.port, &p.vsan, &p.peerSw, &p.peerPort, &p.name, &p.ip, &p.dom); err != nil {
			rows.Close()
			return nil, err
		}
		ps = append(ps, p)
		listed[p.sw+"/"+p.port] = true
	}
	rows.Close()
	members := func(sw, port string) (n, up int) {
		for _, pc := range pcs.BySwitch(sw) {
			if pc.Name == port {
				for _, m := range pc.Members {
					n++
					if isUpState(m.State) {
						up++
					}
				}
			}
		}
		return
	}
	seen := map[string]bool{}
	for _, p := range ps {
		if p.peerSw == "" {
			x := ports[p.sw+"/"+p.port]
			out.Unmatched = append(out.Unmatched, MapISL{Switch: p.sw, Port: p.port, State: x.state, Speed: x.speed, PeerName: p.name, PeerIP: p.ip, PeerPort: p.peerPort, PeerDomain: p.dom, Why: "not polled"})
			continue
		}
		a, ap, b, bp := p.sw, p.port, p.peerSw, p.peerPort
		if b < a || (b == a && bp < ap) {
			a, ap, b, bp = b, bp, a, ap
		}
		k := a + "/" + ap + "|" + b + "/" + bp
		if seen[k] {
			continue
		}
		seen[k] = true
		xa, xb := ports[a+"/"+ap], ports[b+"/"+bp]
		l := MapLink{A: a, APort: ap, B: b, BPort: bp, Speed: xa.speed, State: xa.state, BState: xb.state, VSAN: p.vsan}
		if l.Speed == "" {
			l.Speed = xb.speed
		}
		l.Members, l.MembersUp = members(a, ap)
		if l.Members == 0 {
			l.Members, l.MembersUp = members(b, bp)
		}
		out.Links = append(out.Links, l)
	}
	// One-sided: the far switch did not list this link back.
	back := map[string]bool{}
	for _, p := range ps {
		back[p.sw+"/"+p.port+">"+p.peerSw+"/"+p.peerPort] = true
	}
	for i := range out.Links {
		l := &out.Links[i]
		l.OneSided = !(back[l.A+"/"+l.APort+">"+l.B+"/"+l.BPort] && back[l.B+"/"+l.BPort+">"+l.A+"/"+l.APort])
	}
	// E/TE ports and port-channels without a topology row (switch read the peers, port not listed).
	read := map[string]bool{}
	for _, m := range out.Switches {
		read[m.Name] = m.ISLsRead
	}
	pcMember := pcs.MemberOf
	for k, x := range ports {
		sw, port, _ := strings.Cut(k, "/")
		if listed[k] || pcMember[k] != "" || !isUpState(x.state) {
			continue
		}
		// Only ISLs: an F/TF port-channel to a UCS FI is an NPV uplink (PortKind).
		var mm []string
		for _, pc := range pcs.BySwitch(sw) {
			if pc.Name == port {
				for _, m := range pc.Members {
					mm = append(mm, ports[sw+"/"+m.Port].mode)
				}
			}
		}
		if PortKind(PortFacts{Name: port, Mode: x.mode, State: x.state, Logins: x.logins, MemberModes: mm}) != KindISL {
			continue
		}
		// A switch whose "show topology" was never read: its ISLs are there (inventory counts them), their far ends unknown.
		why := "no peer read"
		if !read[sw] {
			why = "peers not read"
		}
		out.Unmatched = append(out.Unmatched, MapISL{Switch: sw, Port: port, State: x.state, Speed: x.speed, Why: why})
	}
	sort.Slice(out.Links, func(i, j int) bool {
		if out.Links[i].A != out.Links[j].A {
			return out.Links[i].A < out.Links[j].A
		}
		return portLess(out.Links[i].APort, out.Links[j].APort)
	})
	sort.Slice(out.Unmatched, func(i, j int) bool {
		if out.Unmatched[i].Switch != out.Unmatched[j].Switch {
			return out.Unmatched[i].Switch < out.Unmatched[j].Switch
		}
		return portLess(out.Unmatched[i].Port, out.Unmatched[j].Port)
	})
	s.fmap = out
	return out, nil
}

func isUpState(s string) bool {
	s = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "*")))
	return s == "up" || s == "trunking" || strings.HasPrefix(s, "up")
}

// SwitchHardware is one switch's map entry with its full hardware read (nil HW when unread).
func (s *Snapshot) SwitchHardware(ctx context.Context, name string) (*MapSwitch, error) {
	m, err := s.FabricMap(ctx)
	if err != nil {
		return nil, err
	}
	for i := range m.Switches {
		if m.Switches[i].Name == name {
			x := m.Switches[i]
			return &x, nil
		}
	}
	return nil, nil
}
