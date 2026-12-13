package topology

import (
	"context"
	"database/sql"
	"strings"
)

// What an MDS switch port connects to. Every page that counts or labels
// ports (Fabric, switch page, Congestion, Top ports, Optics, Neighbours,
// What if, Impact, fabric map) asks PortKind; web/src/islkind.ts has the
// same rules for the UI.
const (
	KindISL    = "isl"    // E/TE: a link to another switch
	KindFI     = "fi"     // F/TF port (or port-channel) to a UCS FI in NPV mode: many vHBA logins
	KindCore   = "core"   // NP/TNP: this MDS is in NPV mode, the port is its uplink to the core switch
	KindHost   = "host"   // one login, a known ESXi HBA
	KindArray  = "array"  // an array front-end port
	KindOther  = "other"  // up, but nothing known logged in
	KindUnused = "unused" // down, nothing seen on it
)

// PortFacts is what PortKind needs to know about one port.
type PortFacts struct {
	Name, Mode, State string
	Logins            int    // distinct WWPNs logged in now
	WWPN              string // the first login (or the last seen one)
	Host, Array       string // that login's ESXi host / array, when known
	FIUplink          bool   // that login is a UCS FI's own (NPV uplink) pWWN
	// MemberModes: for a port-channel, its members' modes ("show
	// port-channel database"); used when the channel's own mode is empty.
	MemberModes []string
}

// IsPortChannel says whether an interface name is a port-channel in any of
// the spellings NX-OS uses ("port-channel10", "Port-Channel 10",
// "san-port-channel10", "po10").
func IsPortChannel(name string) bool {
	k := portNameKey(name)
	if strings.HasPrefix(k, "port-channel") {
		return true
	}
	if r, ok := strings.CutPrefix(k, "po"); ok && r != "" && r[0] >= '0' && r[0] <= '9' {
		return true
	}
	return false
}

// normMode is a port mode as the switch reports it, upper case; "--",
// "auto" and the like (no operational mode) are "".
func normMode(m string) string {
	m = strings.ToUpper(strings.TrimSpace(m))
	switch m {
	case "E", "TE", "F", "TF", "FL", "FX", "NP", "TNP", "SD", "ST", "B":
		return m
	}
	return ""
}

// ISLMode: E or TE (also a port-channel's own mode).
func ISLMode(m string) bool { m = normMode(m); return m == "E" || m == "TE" }

// portUp: up, trunking (or isolated, an ISL that came up and was refused);
// an unknown state counts as up so a release's new word hides nothing.
func portUp(state string) bool {
	s := strings.ToLower(strings.TrimSpace(state))
	switch {
	case s == "" || s == "up" || s == "trunking" || s == "isolated" || s == "online" || s == "active":
		return true
	case strings.HasPrefix(s, "up"):
		return true
	case strings.Contains(s, "down"), strings.Contains(s, "notconn"), strings.Contains(s, "not-conn"), strings.Contains(s, "not conn"),
		strings.Contains(s, "absent"), strings.Contains(s, "fail"), strings.Contains(s, "disabled"), strings.Contains(s, "offline"),
		strings.Contains(s, "suspend"), strings.Contains(s, "inactive"), strings.Contains(s, "init"), strings.Contains(s, "nos"):
		return false
	}
	return true
}

// PortUp says whether a port state counts as up (see portUp).
func PortUp(state string) bool { return portUp(state) }

// ArrayWWPN: a target WWPN by vendor OUI (PowerMax/VMAX, Unity/VNX,
// NetApp, Pure, Hitachi), for a target SANset has not matched to an array.
func ArrayWWPN(w string) bool {
	w = strings.ToLower(w)
	return strings.HasPrefix(w, "50:00:09:7") || strings.HasPrefix(w, "50:06:01:6") || strings.Contains(w, ":00:a0:98:") ||
		strings.HasPrefix(w, "52:4a:93:") || strings.HasPrefix(w, "50:06:0e:8")
}

// PortKind says what a switch port connects to:
//   - down with nothing seen on it: unused (a down E port is not an ISL);
//   - a port-channel with no mode of its own takes its members' mode; with
//     none known it is never called an ISL (no evidence: other, or fi with
//     logins); an MDS with no ISLs has only F/NPV uplink channels;
//   - E/TE: isl; NP/TNP: core (the uplink of an NPV-mode MDS, never a host);
//   - an array front-end port by match or target OUI: array;
//   - an FI's own login, or several logins on one port: fi (NPV uplink);
//   - one known ESXi HBA: host; else other.
func PortKind(f PortFacts) string {
	m := normMode(f.Mode)
	pc := IsPortChannel(f.Name)
	if pc && m == "" {
		for _, mm := range f.MemberModes {
			if x := normMode(mm); x != "" {
				m = x
				if ISLMode(x) {
					break
				}
			}
		}
	}
	seen := f.Logins > 0 || f.WWPN != "" || f.Host != "" || f.Array != ""
	if !portUp(f.State) && !seen {
		return KindUnused
	}
	switch m {
	case "E", "TE":
		if !portUp(f.State) {
			return KindUnused
		}
		return KindISL
	case "NP", "TNP":
		return KindCore
	}
	switch {
	case f.Array != "" || ArrayWWPN(f.WWPN):
		return KindArray
	case f.FIUplink || f.Logins > 1:
		return KindFI
	case f.Host != "":
		return KindHost
	}
	if !portUp(f.State) {
		return KindUnused
	}
	return KindOther
}

// KindOf is PortKind for a FabricPort.
func (p FabricPort) KindOf() string {
	return PortKind(PortFacts{Name: p.Port, Mode: p.Mode, State: p.State, Logins: p.Logins, WWPN: p.WWPN, Host: p.Host,
		Array: p.Array, FIUplink: p.FIUplink, MemberModes: p.MemberModes})
}

// addMemberModes fills each port-channel's MemberModes (for one with no mode
// of its own) and each member's Channel. Older snapshots have no members
// table: nothing to add.
func (s *Snapshot) addMemberModes(ctx context.Context, ports []FabricPort) error {
	if len(ports) == 0 || !s.hasTable(ctx, "port_channel_members") {
		return nil
	}
	modes := map[string][]string{}
	chOf := map[string]string{}
	err := s.each(ctx, `SELECT m.switch, m.channel, m.member, COALESCE(p.mode,'') FROM port_channel_members m
LEFT JOIN switch_ports p ON p.switch = m.switch AND p.port = m.member`, func(rs *sql.Rows) error {
		var sw, ch, member, mode string
		if err := rs.Scan(&sw, &ch, &member, &mode); err != nil {
			return err
		}
		modes[sw+"/"+ch] = append(modes[sw+"/"+ch], mode)
		chOf[sw+"/"+member] = ch
		return nil
	})
	if err != nil {
		return err
	}
	for i := range ports {
		k := ports[i].Switch + "/" + ports[i].Port
		if IsPortChannel(ports[i].Port) {
			ports[i].MemberModes = modes[k]
		} else {
			ports[i].Channel = chOf[k]
		}
	}
	// NPV: a member of an F port-channel with logins (an FI's uplinks, the
	// vHBAs behind them) has none of its own: it carries what logs in on its
	// channel, so its optics and errors say what they reach.
	at := map[string]int{}
	for i := range ports {
		if IsPortChannel(ports[i].Port) {
			at[ports[i].Switch+"/"+ports[i].Port] = i
		}
	}
	for i := range ports {
		p := &ports[i]
		j, ok := at[p.Switch+"/"+p.Channel]
		if p.Channel == "" || !ok || p.WWPN != "" || p.Logins > 0 {
			continue
		}
		if c := ports[j]; c.Logins > 1 || c.FIUplink {
			p.Host, p.FIUplink = c.Host, true
		}
	}
	return nil
}

// islPorts lists the ISLs (PortKind) of the named switches, one row per
// link: the members of an ISL port-channel are left out next to it, so their
// traffic is not counted twice, while an E port in no port-channel stays.
// With no member list read, a switch that shows an ISL port-channel keeps
// only its port-channels (members cannot be told apart from lone E ports).
func (s *Snapshot) islPorts(ctx context.Context, switches []string) ([]WIISL, error) {
	if len(switches) == 0 {
		return nil, nil
	}
	pcs, err := s.PortChannels(ctx)
	if err != nil {
		return nil, err
	}
	type row struct {
		WIISL
		state, mode string
		logins      int
	}
	var all []row
	mode := map[string]string{}
	for i := 0; i < len(switches); i += wiMaxIn {
		part := switches[i:min(i+wiMaxIn, len(switches))]
		args := make([]any, len(part))
		for j, n := range part {
			args[j] = n
		}
		err := s.each(ctx, `SELECT sp.switch, sp.port, COALESCE(`+s.portFabricSQL(ctx, "sp", "sw")+`,''), COALESCE(sp.speed,''), COALESCE(sp.state,''), COALESCE(sp.mode,''), sp.logins
FROM switch_ports sp JOIN switches sw ON sw.name = sp.switch
WHERE sp.switch IN (`+inList(len(part))+`) ORDER BY sp.switch, sp.port`, func(rs *sql.Rows) error {
			var r row
			if err := rs.Scan(&r.Switch, &r.Port, &r.Fabric, &r.Speed, &r.state, &r.mode, &r.logins); err != nil {
				return err
			}
			mode[r.Switch+"/"+r.Port] = r.mode
			all = append(all, r)
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
	}
	var isl []row
	islPC := map[string]bool{} // switch/channel
	hasPC := map[string]bool{} // switch
	for _, r := range all {
		var mm []string
		if IsPortChannel(r.Port) {
			for _, pc := range pcs.BySwitch(r.Switch) {
				if pc.Name == r.Port {
					for _, m := range pc.Members {
						mm = append(mm, mode[r.Switch+"/"+m.Port])
					}
				}
			}
		}
		if PortKind(PortFacts{Name: r.Port, Mode: r.mode, State: r.state, Logins: r.logins, MemberModes: mm}) != KindISL {
			continue
		}
		if IsPortChannel(r.Port) {
			islPC[r.Switch+"/"+r.Port] = true
			hasPC[r.Switch] = true
		}
		isl = append(isl, r)
	}
	var out []WIISL
	for _, r := range isl {
		if !IsPortChannel(r.Port) {
			if pcs.Known {
				if ch := pcs.MemberOf[r.Switch+"/"+r.Port]; ch != "" && islPC[r.Switch+"/"+ch] {
					continue
				}
			} else if hasPC[r.Switch] {
				continue
			}
		}
		out = append(out, r.WIISL)
	}
	return out, nil
}

// memberModes are the modes of a port-channel's members (nil for a port).
func (s *Snapshot) memberModes(ctx context.Context, sw, port string) []string {
	if !IsPortChannel(port) || !s.hasTable(ctx, "port_channel_members") {
		return nil
	}
	var out []string
	_ = s.each(ctx, `SELECT COALESCE(p.mode,'') FROM port_channel_members m JOIN switch_ports p ON p.switch = m.switch AND p.port = m.member
WHERE m.switch = ? AND m.channel = ?`, func(rs *sql.Rows) error {
		var m string
		if err := rs.Scan(&m); err != nil {
			return err
		}
		out = append(out, m)
		return nil
	}, sw, port)
	return out
}
