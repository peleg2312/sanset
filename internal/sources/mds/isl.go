package mds

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ISL peers (docs/fabric-map.md): which switch and port sits at the far end
// of each E/TE port and port-channel, from "show topology". Read with the
// hourly inventory call (no extra NX-API call), kept when a release refuses
// it and asked again a day later. NDFC draws its fabric topology from the
// same FSPF neighbour data.

// cmdTopology is the read-only ISL neighbour command.
const cmdTopology = "show topology"

// ISLPeer is one ISL as this switch sees it.
type ISLPeer struct {
	Port       string `json:"port"`                  // port-channel10, fc1/45
	VSAN       int    `json:"vsan,omitempty"`        // the VSAN the row was listed under (a trunk lists one row per VSAN)
	PeerPort   string `json:"peer_port,omitempty"`   // the far switch's interface
	PeerDomain int    `json:"peer_domain,omitempty"` // FC domain id of the far switch
	PeerIP     string `json:"peer_ip,omitempty"`     // management IP of the far switch
	PeerName   string `json:"peer_name,omitempty"`   // the far switch's name as it calls itself
	PeerWWN    string `json:"peer_wwn,omitempty"`    // the far switch's WWN, when the release gives it
}

// Key names, checked on a real switch by `sanset probe` (docs/fabric-map.md
// "Assumptions to check on site"). Squashed: lower case, letters and digits.
var (
	topoPortKeys   = []string{"interface", "ifname", "localinterface", "intf", "port"}
	topoPeerPort   = []string{"peerinterface", "peerintf", "peerport", "peerifname", "remoteinterface"}
	topoPeerDomain = []string{"peerdomain", "peerdomainid", "peerdom", "remotedomain"}
	topoPeerIP     = []string{"peeripaddress", "peerip", "peeripaddr", "peermgmtip", "peeripaddressswitchname", "remoteip"}
	topoPeerName   = []string{"peerswitchname", "peersysname", "peername", "switchname", "peerswitch", "remoteswitchname"}
	topoPeerWWN    = []string{"peerswwn", "peerswitchwwn", "peerwwn", "remoteswitchwwn"}
	topoVSANKeys   = []string{"vsanid", "vsan", "topovsan"}
	// topoParentVSAN: Cisco's layout gives the VSAN as "id" on the
	// ROW_topology_vsan row that holds the peers (TABLE_topology_vsan /
	// ROW_topology_vsan{id, TABLE_topology/ROW_topology{interface, peer_domain
	// "0xaa(170)", peer_interface, peer_ip_address, peer_switch_name}}),
	// MDS NX-API reference 9.4(x), topology,
	// https://developer.cisco.com/cisco-mds-9000-series-nx-api-reference/latest/topology/
	// and Cisco mdssdk (switch_utility.py, nxapikeys/topologykeys.py).
	// Read only from a parent row: a bare "id" on a peer row is not a VSAN.
	topoParentVSAN = append(append([]string{}, topoVSANKeys...), "id")
)

// ipName splits "10.1.1.1(mds-b01)" (the text layout's "Peer IP Address(Switch Name)").
var ipName = regexp.MustCompile(`^\s*([0-9a-fA-F:.]+)\s*\(([^)]*)\)\s*$`)

// domainNum reads "0xef(239)", "239" or "0xef".
func domainNum(v any) int {
	s := str(v)
	if s == "" {
		return 0
	}
	if i := strings.Index(s, "("); i >= 0 {
		if j := strings.Index(s[i:], ")"); j > 0 {
			if n, err := strconv.Atoi(strings.TrimSpace(s[i+1 : i+j])); err == nil {
				return n
			}
		}
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if strings.HasPrefix(strings.ToLower(s), "0x") {
		n, _ := strconv.ParseInt(s[2:], 16, 32)
		return int(n)
	}
	n, _ := strconv.Atoi(s)
	return n
}

// islPort normalises an interface name ("port-channel 10", "fc1/45", "San-port-channel 3").
func islPort(v any) string {
	s := str(v)
	if pc := pcName(s, false); pc != "" {
		return pc
	}
	n := strings.ToLower(strings.ReplaceAll(s, " ", ""))
	if strings.HasPrefix(n, "fc") && strings.Contains(n, "/") {
		return n
	}
	if strings.HasPrefix(n, "vfc") || strings.HasPrefix(n, "fcip") {
		return n
	}
	return ""
}

// ParseTopology reads "show topology". It does not bind to one layout: a row
// is any object naming a local interface and something about the far end
// (peer interface, domain, IP or name). The VSAN comes from the row or a
// parent (TABLE_vsan / ROW_vsan). A trunk listed once per VSAN gives one
// ISLPeer per port (the lowest VSAN kept). Sorted by port.
func ParseTopology(body any) []ISLPeer {
	byPort := map[string]ISLPeer{}
	walk(body, nil, func(o, ctx map[string]any) {
		port := ""
		if v, _ := byKey(o, topoPortKeys); v != nil {
			port = islPort(v)
		}
		if port == "" {
			return
		}
		p := ISLPeer{Port: port}
		if v, _ := byKey(o, topoPeerPort); v != nil {
			p.PeerPort = islPort(v)
			if p.PeerPort == "" {
				p.PeerPort = str(v)
			}
		}
		if v, _ := byKey(o, topoPeerDomain); v != nil {
			p.PeerDomain = domainNum(v)
		}
		if v, _ := byKey(o, topoPeerIP); v != nil {
			s := str(v)
			if m := ipName.FindStringSubmatch(s); m != nil {
				p.PeerIP, p.PeerName = m[1], strings.TrimSpace(m[2])
			} else {
				p.PeerIP = s
			}
		}
		if v, _ := byKey(o, topoPeerName); v != nil && str(v) != "" {
			p.PeerName = str(v)
		}
		if v, _ := byKey(o, topoPeerWWN); v != nil {
			p.PeerWWN = strings.ToLower(str(v))
		}
		if p.PeerPort == "" && p.PeerDomain == 0 && p.PeerIP == "" && p.PeerName == "" {
			return // not a topology row (an interface listed elsewhere)
		}
		if v, _ := byKey(o, topoVSANKeys); v != nil {
			p.VSAN = intOf(v)
		} else if v, _ := byKey(ctx, topoParentVSAN); v != nil {
			p.VSAN = intOf(v)
		}
		if old, ok := byPort[port]; ok {
			// A trunk is listed once per VSAN: keep the lowest VSAN's row,
			// filling what it lacked from the other.
			keep, other := old, p
			if p.VSAN != 0 && (old.VSAN == 0 || p.VSAN < old.VSAN) {
				keep, other = p, old
			}
			if keep.PeerName == "" {
				keep.PeerName = other.PeerName
			}
			if keep.PeerIP == "" {
				keep.PeerIP = other.PeerIP
			}
			if keep.PeerPort == "" {
				keep.PeerPort = other.PeerPort
			}
			if keep.PeerWWN == "" {
				keep.PeerWWN = other.PeerWWN
			}
			p = keep
		}
		byPort[port] = p
	})
	out := make([]ISLPeer, 0, len(byPort))
	for _, p := range byPort {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}

// ParseTopologyText reads the text layout of "show topology" (a release that
// answers it only as text):
//
//	FC Topology for VSAN 10 :
//	      Interface  Peer Domain Peer Interface     Peer IP Address(Switch Name)
//	 port-channel10 0xef(239)    port-channel10  10.1.1.1(mds-b01)
func ParseTopologyText(text string) []ISLPeer {
	var rows []any
	vsan := 0
	for _, line := range textLines(text) {
		// "port-channel 10" and "san-port-channel 10" print with a space.
		line = pcSpaceRe.ReplaceAllString(line, "${1}${2}")
		f := strings.Fields(line)
		if len(f) >= 5 && strings.EqualFold(f[0], "FC") && strings.EqualFold(f[1], "Topology") {
			vsan, _ = strconv.Atoi(strings.TrimSuffix(f[4], ":"))
			continue
		}
		if len(f) < 4 || islPort(f[0]) == "" {
			continue
		}
		rows = append(rows, map[string]any{"interface": f[0], "peer_domain": f[1], "peer_interface": f[2],
			"peer_ip_address": strings.Join(f[3:], ""), "vsan_id": float64(vsan)})
	}
	return ParseTopology(rows)
}

var pcSpaceRe = regexp.MustCompile(`(?i)\b((?:san-)?port-channel)\s+(\d+)`)
