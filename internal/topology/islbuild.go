package topology

import (
	"encoding/json"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// buildISLs stores each switch's ISL peers with the far end matched to a
// polled switch, and the switch's hardware read (docs/fabric-map.md). The far
// end is matched by switch WWN, then by name (the switch's own hostname or
// its source name), then by management IP when only one switch has it.
func buildISLs(w *writer, fabric []*mds.Inventory) {
	byName := map[string]string{}
	byIP := map[string][]string{}
	byWWN := map[string]string{}
	for _, inv := range fabric {
		byName[strings.ToLower(inv.Switch)] = inv.Switch
		if inv.Hostname != "" {
			h := strings.ToLower(inv.Hostname)
			byName[h] = inv.Switch
			if i := strings.IndexByte(h, '.'); i > 0 { // "mds-a01.corp.local" also as "mds-a01"
				if _, taken := byName[h[:i]]; !taken {
					byName[h[:i]] = inv.Switch
				}
			}
		}
		if inv.MgmtIP != "" {
			byIP[inv.MgmtIP] = append(byIP[inv.MgmtIP], inv.Switch)
		}
		if inv.SwitchWWN != "" {
			byWWN[strings.ToLower(inv.SwitchWWN)] = inv.Switch
		}
	}
	match := func(p mds.ISLPeer) string {
		if sw := byWWN[p.PeerWWN]; p.PeerWWN != "" && sw != "" {
			return sw
		}
		if n := strings.ToLower(p.PeerName); n != "" {
			if sw := byName[n]; sw != "" {
				return sw
			}
			if i := strings.IndexByte(n, '.'); i > 0 {
				if sw := byName[n[:i]]; sw != "" {
					return sw
				}
			}
		}
		if ss := byIP[p.PeerIP]; len(ss) == 1 {
			return ss[0]
		}
		return ""
	}
	namer := map[string]func(string) string{}
	for _, inv := range fabric {
		namer[inv.Switch] = portNamer(inv)
	}
	for _, inv := range fabric {
		var hw []byte
		if inv.Hardware != nil {
			hw, _ = json.Marshal(inv.Hardware)
		}
		w.exec("INSERT OR IGNORE INTO switch_hw(switch,hostname,mgmt_ip,version,isls_read,hw) VALUES(?,?,?,?,?,?)",
			inv.Switch, inv.Hostname, inv.MgmtIP, inv.Version, boolInt(inv.ISLsRead), nullable(string(hw)))
		for _, p := range inv.ISLs {
			peer, peerPort := match(p), p.PeerPort
			if nm := namer[peer]; nm != nil && peerPort != "" {
				peerPort = nm(peerPort) // the far switch's own spelling
			}
			w.exec("INSERT OR IGNORE INTO isl_peers(switch,port,vsan,peer_switch,peer_port,peer_name,peer_ip,peer_domain) VALUES(?,?,?,?,?,?,?,?)",
				inv.Switch, p.Port, p.VSAN, peer, peerPort, p.PeerName, p.PeerIP, p.PeerDomain)
		}
	}
}
