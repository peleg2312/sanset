package topology

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// Survivor sides of a maintenance impact (docs/maintenance-impact.md): when
// an FI, a port-channel member, a switch or a fabric goes down, its load
// moves to what is left. Each SurvivorGroup names the MDS ports that go
// down and the ports that take their load: the other FI of the domain (its
// uplinks or SAN port-channel members on the MDS), the FI's own uplinks
// left, or the other members of an MDS port-channel. The API reads the
// ports' stored load (internal/api/impact_survivor.go); nothing is asked
// of a switch.

// SurvivorPort is one MDS port of a group, with what the topology says of it.
type SurvivorPort struct {
	Switch, Port string
	Speed, State string // as "show interface" gave them ("32G", "up"); "" when not read
	ch           string // the MDS port-channel it is a member of, when read so
}

// SurvivorGroup is one moved load: Lost ports go down, Keep ports carry it.
type SurvivorGroup struct {
	Lost, Survivor string // for people: "ucs-dc19 FI-B", "ucs-dc19 FI-A uplinks (port-channel120 on mds-a-02)"
	// Link: the survivor's own page ("/fabric/fi/ucs-dc19/A", "/fabric/mds-a-01").
	Link      string
	LostPorts []SurvivorPort
	KeepPorts []SurvivorPort
	// UplinkGbps: the FI uplink speed (UCS), used for a landing port whose
	// speed the switch did not give; 0 when not an FI group.
	UplinkGbps int
}

// SurvivorKinds are the impact kinds that move load to a survivor.
var SurvivorKinds = []string{"fi", "port", "switch", "fabric"}

// SurvivorGroups lists the survivor groups of taking one element down
// (kind and value as Impact takes them). Nil for a kind that moves no FI or
// port-channel load (a host, an array) or an element with none.
func (s *Snapshot) SurvivorGroups(ctx context.Context, kind, value string) ([]SurvivorGroup, error) {
	value = strings.TrimSpace(value)
	var (
		fis   [][2]string // domain, side
		downP = map[[2]string]bool{}
		downS = map[string]bool{}
	)
	isDown := func(p SurvivorPort) bool {
		return downS[p.Switch] || downP[[2]string{p.Switch, p.Port}] || (p.ch != "" && downP[[2]string{p.Switch, p.ch}])
	}
	switch kind {
	case "fi":
		dom, side, ok := strings.Cut(value, "/")
		if !ok {
			return nil, nil
		}
		fis = append(fis, [2]string{dom, strings.ToUpper(side)})
	case "switch":
		downS[value] = true
	case "fabric":
		// A switch that carries both fabrics (one per VSAN) loses only this
		// fabric's ports (port_fabrics), not the whole switch.
		sf := s.switchFabricsSQL(ctx)
		f := value
		q, args := "SELECT f.switch, (SELECT count(*) FROM "+sf+" g WHERE g.switch = f.switch) FROM "+sf+" f WHERE f.fabric = ?", []any{value}
		if site, l, ok := strings.Cut(value, "/"); ok {
			f = l
			q, args = "SELECT f.switch, (SELECT count(*) FROM "+sf+" g WHERE g.switch = f.switch) FROM "+sf+" f WHERE f.site = ? AND f.fabric = ?", []any{site, l}
		}
		var split []string
		err := s.each(ctx, q, func(rs *sql.Rows) error {
			var n string
			var k int
			if err := rs.Scan(&n, &k); err != nil {
				return err
			}
			if k > 1 {
				split = append(split, n)
			} else {
				downS[n] = true
			}
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
		for _, sw := range split {
			if err := s.each(ctx, "SELECT port FROM port_fabrics WHERE switch = ? AND fabric = ?", func(rs *sql.Rows) error {
				var port string
				if err := rs.Scan(&port); err != nil {
					return err
				}
				downP[[2]string{sw, port}] = true
				return nil
			}, sw, f); err != nil {
				return nil, err
			}
		}
	case "port":
		sw, port, ok := strings.Cut(value, "/")
		if !ok {
			return nil, nil
		}
		downP[[2]string{sw, port}] = true
	default:
		return nil, nil
	}
	if len(downS) == 0 && len(downP) == 0 && len(fis) == 0 {
		return nil, nil
	}
	// The FIs whose uplinks log in on a port or switch that goes down (or
	// on the port-channel of a member that goes down).
	if kind != "fi" {
		var err error
		if fis, err = s.fisLandingOn(ctx, downS, downP); err != nil {
			return nil, err
		}
	}
	var out []SurvivorGroup
	land := map[[2]string]*fiLanding{}
	landing := func(fi [2]string) (*fiLanding, error) {
		if l, ok := land[fi]; ok {
			return l, nil
		}
		l, err := s.fiLand(ctx, fi[0], fi[1])
		land[fi] = l
		return l, err
	}
	for _, fi := range fis {
		l, err := landing(fi)
		if err != nil {
			return nil, err
		}
		if l == nil || len(l.ports) == 0 {
			continue
		}
		var lost, keep []SurvivorPort
		for _, p := range l.ports {
			if kind == "fi" || isDown(p) {
				lost = append(lost, p)
			} else {
				keep = append(keep, p)
			}
		}
		if len(lost) == 0 {
			continue
		}
		g := SurvivorGroup{Lost: fi[0] + " FI-" + fi[1], LostPorts: lost, UplinkGbps: l.gbps}
		if len(keep) > 0 {
			// Part of the FI's uplinks go: the FI's own uplinks left take the load.
			g.Lost = fmt.Sprintf("%s FI-%s: %s", fi[0], fi[1], portsText(lost))
			g.Survivor = fmt.Sprintf("%s FI-%s, the uplinks left (%s)", fi[0], fi[1], portsText(keep))
			g.Link, g.KeepPorts = "/fabric/fi/"+fi[0]+"/"+fi[1], keep
			out = append(out, g)
			continue
		}
		// The whole FI goes: its vHBAs' I/O moves to the other FI of the domain.
		peer := [2]string{fi[0], map[string]string{"A": "B", "B": "A"}[fi[1]]}
		g.Link = "/fabric/fi/" + peer[0] + "/" + peer[1]
		g.Survivor = fmt.Sprintf("%s FI-%s uplinks", peer[0], peer[1])
		pl, err := landing(peer)
		if err != nil {
			return nil, err
		}
		if pl != nil {
			for _, p := range pl.ports {
				if !isDown(p) {
					g.KeepPorts = append(g.KeepPorts, p)
				}
			}
			if g.UplinkGbps == 0 {
				g.UplinkGbps = pl.gbps
			}
			if pl.where != "" {
				g.Survivor += " (" + pl.where + ")"
			}
		}
		out = append(out, g)
	}
	// A port-channel member that no FI lands on (an ISL or array channel):
	// the channel's other members carry its load.
	if kind == "port" && len(out) == 0 {
		for p := range downP {
			g, err := s.memberGroup(ctx, p[0], p[1])
			if err != nil {
				return nil, err
			}
			if g != nil {
				out = append(out, *g)
			}
		}
	}
	return out, nil
}

func portsText(ps []SurvivorPort) string {
	if len(ps) == 0 {
		return "none"
	}
	sw := ps[0].Switch
	var names []string
	for _, p := range ps {
		if p.Switch != sw {
			return fmt.Sprintf("%d ports", len(ps))
		}
		names = append(names, p.Port)
	}
	if len(names) > 3 {
		return fmt.Sprintf("%d ports on %s", len(names), sw)
	}
	return strings.Join(names, ", ") + " on " + sw
}

// fiLanding is where one FI's uplinks land on the MDS.
type fiLanding struct {
	ports []SurvivorPort
	where string // "port-channel120 on mds-a-02"
	gbps  int    // the uplinks' speed (UCS), 0 when not reported
}

// fiLand reads the MDS ports one FI's uplinks land on: the members of the
// MDS port-channel its SAN port-channel lands on (counters are per member),
// else the port-channel itself, else each uplink's own port. Nil when the
// FI is not known.
func (s *Snapshot) fiLand(ctx context.Context, dom, side string) (*fiLanding, error) {
	p, err := s.FIDetail(ctx, dom, side)
	if IsUnknown(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l := &fiLanding{}
	seen := map[[2]string]bool{}
	var keys [][2]string
	chOf := map[[2]string]string{}
	add := func(sw, port string) {
		k := [2]string{sw, port}
		if sw == "" || port == "" || seen[k] {
			return
		}
		seen[k] = true
		keys = append(keys, k)
	}
	placed := map[string]bool{}
	var where []string
	for _, pc := range p.PortChannels {
		switch {
		case len(pc.MDSMembers) > 0:
			for _, m := range pc.MDSMembers {
				add(pc.Switch, m)
				chOf[[2]string{pc.Switch, m}] = pc.SwitchPort
			}
		case pc.Switch != "" && pc.SwitchPort != "":
			add(pc.Switch, pc.SwitchPort)
		default:
			continue
		}
		placed[pc.ID] = true
		where = append(where, pc.SwitchPort+" on "+pc.Switch)
	}
	for _, u := range p.Uplinks {
		if u.Speed > l.gbps && isUp(u.State) {
			l.gbps = u.Speed
		}
		if u.PortChannel != "" && placed[u.PortChannel] {
			continue
		}
		add(u.Switch, u.SwitchPort)
	}
	if len(where) == 1 {
		l.where = where[0]
	}
	if len(keys) == 0 {
		return l, nil
	}
	if l.ports, err = s.survivorPorts(ctx, keys); err != nil {
		return nil, err
	}
	for i := range l.ports {
		l.ports[i].ch = chOf[[2]string{l.ports[i].Switch, l.ports[i].Port}]
	}
	return l, nil
}

// survivorPorts reads speed and state of the given switch ports.
func (s *Snapshot) survivorPorts(ctx context.Context, keys [][2]string) ([]SurvivorPort, error) {
	out := make([]SurvivorPort, 0, len(keys))
	for _, k := range keys {
		p := SurvivorPort{Switch: k[0], Port: k[1]}
		err := s.db.QueryRowContext(ctx, "SELECT COALESCE(speed,''), COALESCE(state,'') FROM switch_ports WHERE switch = ? AND port = ?", k[0], k[1]).Scan(&p.Speed, &p.State)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// fisLandingOn lists the FIs ("domain", "side") whose uplinks log in on a
// down switch or port, or on the port-channel holding a down port.
func (s *Snapshot) fisLandingOn(ctx context.Context, downS map[string]bool, downP map[[2]string]bool) ([][2]string, error) {
	set := map[[2]string]bool{}
	scan := func(rs *sql.Rows) error {
		var k [2]string
		if err := rs.Scan(&k[0], &k[1]); err != nil {
			return err
		}
		set[k] = true
		return nil
	}
	const q = "SELECT DISTINCT u.domain, u.fi FROM ucs_uplinks u JOIN fabric_logins l ON l.wwpn = u.wwpn WHERE l.switch = ?"
	for sw := range downS {
		if err := s.each(ctx, q, scan, sw); err != nil {
			return nil, err
		}
	}
	for p := range downP {
		ports := []string{p[1]}
		if s.hasTable(ctx, "port_channel_members") {
			err := s.each(ctx, "SELECT channel FROM port_channel_members WHERE switch = ? AND member = ?", func(rs *sql.Rows) error {
				var c string
				if err := rs.Scan(&c); err != nil {
					return err
				}
				ports = append(ports, c)
				return nil
			}, p[0], p[1])
			if err != nil {
				return nil, err
			}
		}
		for _, port := range ports {
			if err := s.each(ctx, q+" AND l.port = ?", scan, p[0], port); err != nil {
				return nil, err
			}
		}
	}
	out := make([][2]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0]+out[i][1] < out[j][0]+out[j][1] })
	return out, nil
}

// memberGroup is a port-channel member going down: the channel's other
// members take its load. Nil when the port is in no known channel.
func (s *Snapshot) memberGroup(ctx context.Context, sw, port string) (*SurvivorGroup, error) {
	if !s.hasTable(ctx, "port_channel_members") {
		return nil, nil
	}
	var ch string
	err := s.db.QueryRowContext(ctx, "SELECT channel FROM port_channel_members WHERE switch = ? AND member = ?", sw, port).Scan(&ch)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ms, err := s.mdsMembers(ctx, sw, ch)
	if err != nil {
		return nil, err
	}
	var keep [][2]string
	for _, m := range ms {
		if m != port {
			keep = append(keep, [2]string{sw, m})
		}
	}
	lost, err := s.survivorPorts(ctx, [][2]string{{sw, port}})
	if err != nil {
		return nil, err
	}
	g := &SurvivorGroup{Lost: sw + " " + port, Link: "/fabric/" + sw,
		Survivor: fmt.Sprintf("%s on %s, the %d other member%s", ch, sw, len(keep), map[bool]string{true: "", false: "s"}[len(keep) == 1]), LostPorts: lost}
	if g.KeepPorts, err = s.survivorPorts(ctx, keep); err != nil {
		return nil, err
	}
	return g, nil
}
