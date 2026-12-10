package mds

import (
	"sort"
	"strings"
)

// Port-channel membership (docs/portchannel.md): which fc ports make up each
// port-channel, from "show port-channel database". "show interface" lists a
// port-channel and its member ports as separate interfaces and does not say
// which belongs to which; this does. Read with the hourly inventory call (no
// extra NX-API call), kept when a release refuses it.

// cmdPortChannel is the read-only membership command.
const cmdPortChannel = "show port-channel database"

// PortChannel is one port-channel and its member ports.
type PortChannel struct {
	Name    string     `json:"name"` // port-channel10 (as "show interface" names it)
	Members []PCMember `json:"members"`
}

// PCMember is one member port of a port-channel.
type PCMember struct {
	Port  string `json:"port"`            // fc1/45
	State string `json:"state,omitempty"` // up | down | ... as the switch says it
}

// Key names, checked on a real switch by `sanset probe` (docs/portchannel.md
// "Assumptions to check on site"). Squashed: lower case, letters and digits.
var (
	// pcNameKeys name the port-channel on its row.
	pcNameKeys = []string{"portchannel", "portchannelname", "pcname", "interface", "ifname", "channel", "channelid", "pcid"}
	// pcMemberKeys name a member port on a member row.
	pcMemberKeys = []string{"port", "member", "memberport", "interface", "ifname", "portname", "memberif"}
	// pcStateKeys give a member's state.
	pcStateKeys = []string{"portstatus", "status", "state", "portstate", "operstatus", "portflag", "memberstatus"}
)

// pcName normalises a port-channel name: "port-channel 10", "Port-Channel10"
// and a bare "10" under a port-channel key all become "port-channel10";
// "san-port-channel 10" stays a san-port-channel. "" when v is not one.
func pcName(v string, bareNumber bool) string {
	n := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(v), " ", ""))
	switch {
	case strings.HasPrefix(n, "san-port-channel"), strings.HasPrefix(n, "port-channel"):
		if num := strings.TrimLeft(n, "san-portchanel"); num != "" && isDigits(num) {
			return n
		}
	case strings.HasPrefix(n, "po") && isDigits(n[2:]) && len(n) > 2:
		return "port-channel" + n[2:]
	case bareNumber && isDigits(n):
		return "port-channel" + n
	}
	return ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// memberPort: an fc, vfc or fcip interface name ("fc1/45", "vfc12",
// "fcip1"), else "". FCIP tunnels are port-channel members too: Cisco's
// "show port-channel database" example lists {"port": "fcip1"} (MDS NX-API
// reference, port-channel, https://developer.cisco.com/docs/mds-9000-nx-api-reference/port-channel/).
func memberPort(v any) string {
	s := strings.TrimSpace(str(v))
	n := strings.ToLower(s)
	if (strings.HasPrefix(n, "fc") && strings.Contains(n, "/")) || strings.HasPrefix(n, "vfc") ||
		(strings.HasPrefix(n, "fcip") && isDigits(strings.TrimSpace(n[4:]))) {
		return strings.ReplaceAll(n, " ", "")
	}
	return ""
}

// byKey returns the first value of o whose squashed key is in keys.
func byKey(o map[string]any, keys []string) (any, string) {
	sq := make(map[string]string, len(o))
	for k := range o {
		sq[squash(k)] = k
	}
	for _, want := range keys {
		if k, ok := sq[want]; ok {
			return o[k], k
		}
	}
	return nil, ""
}

// channelOf returns the port-channel an object names, if any.
func channelOf(o map[string]any) string {
	for k, v := range o {
		switch v.(type) {
		case map[string]any, []any:
			continue
		}
		sk := squash(k)
		for _, want := range pcNameKeys {
			if sk == want {
				// A bare number only counts under a key that says port-channel.
				if n := pcName(str(v), strings.Contains(sk, "channel") || strings.HasPrefix(sk, "pc")); n != "" {
					return n
				}
			}
		}
	}
	return ""
}

// ParsePortChannels reads "show port-channel database". It does not bind to
// one layout: a port-channel is any row naming one (port_channel,
// interface, ...), its members are the rows below it naming an fc port
// (port, member, interface, ...), or a list of port names in one string.
// Single rows sent as objects and numbers sent as strings are accepted.
// Sorted by port-channel, members by port.
func ParsePortChannels(body any) []PortChannel {
	if txt, ok := body.(string); ok {
		return ParsePortChannelsText(txt)
	}
	byName := map[string]map[string]string{}
	var visit func(v any, cur string)
	visit = func(v any, cur string) {
		switch t := v.(type) {
		case []any:
			for _, x := range t {
				visit(x, cur)
			}
		case map[string]any:
			if pc := channelOf(t); pc != "" {
				cur = pc
				if byName[cur] == nil {
					byName[cur] = map[string]string{}
				}
				// Members as one string ("fc1/1 fc1/2" or "fc1/1,fc1/2").
				if v, _ := byKey(t, []string{"members", "memberports", "ports"}); v != nil {
					if s, ok := v.(string); ok {
						for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' || r == ';' }) {
							if p := memberPort(f); p != "" {
								if _, seen := byName[cur][p]; !seen {
									byName[cur][p] = ""
								}
							}
						}
					}
				}
			} else if cur != "" {
				if v, _ := byKey(t, pcMemberKeys); v != nil {
					if p := memberPort(v); p != "" {
						st, _ := byKey(t, pcStateKeys)
						byName[cur][p] = memberState(str(st))
					}
				}
			}
			for _, x := range t {
				switch x.(type) {
				case map[string]any, []any:
					visit(x, cur)
				}
			}
		}
	}
	visit(body, "")
	out := make([]PortChannel, 0, len(byName))
	for name, ms := range byName {
		pc := PortChannel{Name: name}
		for p, st := range ms {
			pc.Members = append(pc.Members, PCMember{Port: p, State: st})
		}
		sort.Slice(pc.Members, func(i, j int) bool { return portLess(pc.Members[i].Port, pc.Members[j].Port) })
		out = append(out, pc)
	}
	sort.Slice(out, func(i, j int) bool { return portLess(out[i].Name, out[j].Name) })
	return out
}

// memberState reads "up", "[up]", "up *" (first operational port) as up.
func memberState(s string) string {
	s = strings.ToLower(strings.Trim(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(s), "*")), "[]"))
	return strings.TrimSpace(s)
}

// portLess sorts fc1/2 before fc1/10 and port-channel2 before port-channel10.
func portLess(a, b string) bool {
	pa, na := splitNum(a)
	pb, nb := splitNum(b)
	if pa != pb {
		return pa < pb
	}
	for i := 0; i < len(na) && i < len(nb); i++ {
		if na[i] != nb[i] {
			return na[i] < nb[i]
		}
	}
	return len(na) < len(nb)
}

// splitNum: "fc1/10" -> ("fc", [1 10]).
func splitNum(s string) (string, []int) {
	i := strings.IndexAny(s, "0123456789")
	if i < 0 {
		return s, nil
	}
	var nums []int
	n, in := 0, false
	for _, r := range s[i:] {
		if r >= '0' && r <= '9' {
			n, in = n*10+int(r-'0'), true
			continue
		}
		if in {
			nums = append(nums, n)
		}
		n, in = 0, false
	}
	if in {
		nums = append(nums, n)
	}
	return s[:i], nums
}
