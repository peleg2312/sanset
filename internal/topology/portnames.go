package topology

import (
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// portNameKey is the one way switch port names are compared in the topology:
// lower case, no spaces, no "san-" prefix, no leading zeros in numbers.
// "port-channel1", "san-port-channel 1", "Port-Channel1" and "san-port-channel1"
// are one port; "fc01/01" (a guess at an odd print) is fc1/1.
func portNameKey(p string) string {
	p = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), " ", ""))
	p = strings.TrimPrefix(p, "san-")
	var b strings.Builder
	b.Grow(len(p))
	for i := 0; i < len(p); i++ {
		c := p[i]
		// a leading zero of a number with more digits after it
		if c == '0' && (i == 0 || p[i-1] < '0' || p[i-1] > '9') && i+1 < len(p) && p[i+1] >= '0' && p[i+1] <= '9' {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// portNamer maps any spelling of a port of this switch to the name "show
// interface" gives it (the name switch_ports, the port metrics and the UI
// use), so FLOGI, port-channel, topology and zone rows written in another
// command's spelling still join. A port show interface did not list keeps
// its own name.
func portNamer(inv *mds.Inventory) func(string) string {
	byKey := make(map[string]string, len(inv.Ports))
	for _, p := range inv.Ports {
		byKey[portNameKey(p.Name)] = p.Name
	}
	return func(p string) string {
		if n, ok := byKey[portNameKey(p)]; ok {
			return n
		}
		return p
	}
}

// canonPorts returns copies of the inventories with every port name in the
// switch's own "show interface" spelling (the originals are not changed).
func canonPorts(fabric []*mds.Inventory) []*mds.Inventory {
	out := make([]*mds.Inventory, len(fabric))
	for i, inv := range fabric {
		name := portNamer(inv)
		c := *inv
		c.Logins = make([]mds.Login, len(inv.Logins))
		for j, l := range inv.Logins {
			l.Port = name(l.Port)
			c.Logins[j] = l
		}
		c.PortChannels = make([]mds.PortChannel, len(inv.PortChannels))
		for j, pc := range inv.PortChannels {
			n := mds.PortChannel{Name: name(pc.Name), Members: make([]mds.PCMember, len(pc.Members))}
			for k, m := range pc.Members {
				m.Port = name(m.Port)
				n.Members[k] = m
			}
			c.PortChannels[j] = n
		}
		c.ISLs = make([]mds.ISLPeer, len(inv.ISLs))
		for j, p := range inv.ISLs {
			p.Port = name(p.Port)
			c.ISLs[j] = p
		}
		if len(inv.PortChannels) == 0 {
			c.PortChannels = nil
		}
		if len(inv.ISLs) == 0 {
			c.ISLs = nil
		}
		out[i] = &c
	}
	return out
}
