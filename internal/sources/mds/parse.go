package mds

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// NX-OS JSON wraps tables as {"TABLE_x": {"ROW_x": [...]}} and sends a single
// row as an object instead of a one-element array. The layout of some outputs
// (zoneset, counters detailed) also differs between releases. So the parsers
// below walk the decoded tree and pick rows by the keys they carry, instead
// of binding to one exact nesting.

// walk calls fn for every JSON object in v, depth first, with the inherited
// scalar fields of its ancestors (nearest wins) in ctx.
func walk(v any, ctx map[string]any, fn func(obj map[string]any, ctx map[string]any)) {
	switch t := v.(type) {
	case map[string]any:
		fn(t, ctx)
		inner, copied := ctx, false
		for k, x := range t {
			switch x.(type) {
			case map[string]any, []any:
				continue
			}
			if !copied {
				inner, copied = make(map[string]any, len(ctx)+len(t)), true
				for kk, vv := range ctx {
					inner[kk] = vv
				}
			}
			inner[k] = x
		}
		for _, x := range t {
			walk(x, inner, fn)
		}
	case []any:
		for _, x := range t {
			walk(x, ctx, fn)
		}
	}
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return ""
}

// num reads a JSON number or a numeric string ("1234", "0x10" is not numeric).
func num(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	}
	return 0, false
}

func intOf(v any) int {
	f, _ := num(v)
	return int(f)
}

var wwnRe = regexp.MustCompile(`^[0-9a-fA-F]{2}(:[0-9a-fA-F]{2}){7}$`)

// Login is one FLOGI/FDISC entry: a WWPN logged in on a switch port.
// Through an NPV fabric interconnect, every server vHBA appears on the FI uplink port.
type Login struct {
	Port    string `json:"port"`
	VSAN    int    `json:"vsan"`
	FCID    string `json:"fcid"`
	WWPN    string `json:"wwpn"`
	NodeWWN string `json:"node_wwn,omitempty"`
}

// ParseFLOGI reads "show flogi database" (TABLE_flogi_entry/ROW_flogi_entry:
// interface, vsan, fcid, port_name, node_name).
func ParseFLOGI(body any) []Login {
	var out []Login
	walk(body, nil, func(o, _ map[string]any) {
		pn, ok := o["port_name"]
		if !ok {
			return
		}
		if _, ok := o["interface"]; !ok {
			return
		}
		out = append(out, Login{
			Port: str(o["interface"]), VSAN: intOf(o["vsan"]), FCID: fcid(str(o["fcid"])),
			WWPN: kuparashit.NormWWPN(str(pn)), NodeWWN: kuparashit.NormWWPN(str(o["node_name"])),
		})
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].WWPN < out[j].WWPN
	})
	return out
}

// Zone is one zone of the active zoneset, with its pWWN members.
type Zone struct {
	VSAN    int      `json:"vsan"`
	Zoneset string   `json:"zoneset"`
	Name    string   `json:"name"`
	Members []string `json:"members"`
	// Unresolved counts members SANset could not turn into a pWWN
	// (fcid, interface or device-alias without a WWN in the output).
	Unresolved int `json:"unresolved,omitempty"`
	// FCIDs are the FCIDs of those members, when the output gives one (a
	// member zoned by fcid, or a logged-in device-alias shown as
	// "fcid 0x... [device-alias x]"). The topology build turns them into
	// pWWNs from the fabric's FLOGI database.
	FCIDs []string `json:"fcids,omitempty"`
}

// ParseZones reads "show zoneset active". It takes every object carrying a
// zone_name, its VSAN and zoneset from the nearest field that names them, and
// every WWN-looking value under it as a member. Assumed layout (not yet seen
// from the site's NX-OS): TABLE_zoneset/ROW_zoneset{zoneset_name,
// zoneset_vsan_id, TABLE_zone/ROW_zone{zone_name, zone_vsan_id,
// TABLE_zone_member/ROW_zone_member{type, wwn, dev_alias, ...}}}.
func ParseZones(body any) []Zone {
	var out []Zone
	walk(body, nil, func(o, ctx map[string]any) {
		name, ok := o["zone_name"]
		if !ok {
			return
		}
		z := Zone{Name: str(name)}
		z.Zoneset = str(first(o, ctx, "zoneset_name"))
		z.VSAN = intOf(first(o, ctx, "zone_vsan_id", "zoneset_vsan_id", "vsan_id", "vsan"))
		seen := map[string]bool{}
		walk(o, nil, func(m, _ map[string]any) {
			if _, isZone := m["zone_name"]; isZone {
				return // the zone object itself: members are nested
			}
			found := false
			for k, v := range m {
				s := str(v)
				if wwnRe.MatchString(s) && (k == "wwn" || k == "pwwn" || k == "port_wwn" || strings.Contains(k, "wwn")) {
					if strings.Contains(k, "node") {
						continue
					}
					w := kuparashit.NormWWPN(s)
					if !seen[w] {
						seen[w] = true
						z.Members = append(z.Members, w)
					}
					found = true
				}
			}
			if !found && (m["type"] != nil || m["dev_alias"] != nil || m["fcid"] != nil) {
				z.Unresolved++
				if f := fcid(str(m["fcid"])); f != "" {
					z.FCIDs = append(z.FCIDs, f)
				}
			}
		})
		sort.Strings(z.Members)
		sort.Strings(z.FCIDs)
		out = append(out, z)
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].VSAN != out[j].VSAN {
			return out[i].VSAN < out[j].VSAN
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func first(o, ctx map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := o[k]; ok {
			return v
		}
	}
	for _, k := range keys {
		if v, ok := ctx[k]; ok {
			return v
		}
	}
	return nil
}

// Port is one FC or port-channel interface as inventory.
type Port struct {
	Name    string `json:"name"`
	VSAN    int    `json:"vsan,omitempty"`
	State   string `json:"state"`
	Mode    string `json:"mode,omitempty"`
	Speed   string `json:"speed,omitempty"`
	PortWWN string `json:"port_wwn,omitempty"`
}

// FCPort reports whether an interface carries FC traffic (fc1/1, port-channel10,
// san-port-channel10, vfc5). mgmt, sup, Ethernet and IP storage are skipped.
func FCPort(name string) bool {
	n := strings.ToLower(name)
	return strings.HasPrefix(n, "fc") || strings.HasPrefix(n, "port-channel") || strings.HasPrefix(n, "san-port-channel") || strings.HasPrefix(n, "vfc")
}

// Iface is one interface's fields from every counter command, merged.
type Iface struct {
	Port   Port
	Fields map[string]any
}

// ParseInterfaces merges the per-interface rows of any number of outputs
// ("show interface", "show interface counters detailed") by interface name.
func ParseInterfaces(bodies ...any) map[string]*Iface {
	out := map[string]*Iface{}
	for _, b := range bodies {
		walk(b, nil, func(o, _ map[string]any) {
			name := str(o["interface"])
			if name == "" || !FCPort(name) || len(o) < 2 {
				return // len 1: a bare member reference such as {"interface": "fc1/4"}
			}
			if _, isLogin := o["port_name"]; isLogin {
				return
			}
			f := out[name]
			if f == nil {
				f = &Iface{Port: Port{Name: name}, Fields: map[string]any{}}
				out[name] = f
			}
			// Nested counter groups (TABLE_counters ...) are flattened into Fields.
			walk(o, nil, func(m, _ map[string]any) {
				if n := str(m["interface"]); n != "" && n != name {
					return // a nested member row (port-channel member), not this port's counters
				}
				for k, v := range m {
					switch v.(type) {
					case map[string]any, []any:
					default:
						f.Fields[k] = v
					}
				}
			})
			p := &f.Port
			if v := str(first(f.Fields, nil, "oper_port_state", "state", "status")); v != "" {
				p.State = v
			}
			if v := str(first(f.Fields, nil, "oper_mode", "mode")); v != "" {
				p.Mode = v
			}
			if v := str(first(f.Fields, nil, "oper_speed", "speed")); v != "" {
				p.Speed = v
			}
			if v := intOf(first(f.Fields, nil, "port_vsan", "vsan")); v != 0 {
				p.VSAN = v
			}
			if v := str(f.Fields["port_wwn"]); v != "" {
				p.PortWWN = kuparashit.NormWWPN(v)
			}
		})
	}
	return out
}

// Up reports whether a port state means it passes traffic.
func (p Port) Up() bool {
	s := strings.ToLower(p.State)
	return s == "up" || s == "trunking"
}

var speedRe = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*([gm])?`)

// SpeedBits parses "16 Gbps", "32G", "8000" (Mbps) into bits per second. 0 = unknown (auto, down).
func (p Port) SpeedBits() float64 {
	m := speedRe.FindStringSubmatch(p.Speed)
	if m == nil {
		return 0
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	switch strings.ToLower(m[2]) {
	case "g":
		return v * 1e9
	default: // NX-OS reports bare numbers in Mbps
		return v * 1e6
	}
}

// counter maps NX-OS counter keys onto SANset metric names. Exact keys come
// from the documented "show interface" output; the fuzzy rules cover TxWait
// and credit-loss keys whose spelling is not documented for every release
// (sanset probe lists the keys it matched so they can be checked on site).
type counter struct {
	key, metric string
	cumulative  bool
}

var exactCounters = []counter{
	{"rx_bytes", "sanset_mds_port_rx_bytes_total", true},
	{"tx_bytes", "sanset_mds_port_tx_bytes_total", true},
	{"rx_frames", "sanset_mds_port_rx_frames_total", true},
	{"tx_frames", "sanset_mds_port_tx_frames_total", true},
	{"rx_invalid_crc", "sanset_mds_port_crc_errors_total", true},
	{"rx_error_frames", "sanset_mds_port_rx_errors_total", true},
	{"tx_error_frames", "sanset_mds_port_tx_errors_total", true},
	{"rx_discard_frames", "sanset_mds_port_rx_discards_total", true},
	{"tx_discard_frames", "sanset_mds_port_tx_discards_total", true},
	{"rx_rate_bytes_ps", "sanset_mds_port_rx_bytes_per_second", false},
	{"tx_rate_bytes_ps", "sanset_mds_port_tx_bytes_per_second", false},
}

var fuzzyCounters = []struct{ contains, metric string }{
	{"txwait", "sanset_mds_port_txwait_total"},          // 2.5 µs ticks with zero Tx credits
	{"rxwait", "sanset_mds_port_rxwait_total"},          // 2.5 µs ticks with zero Rx credits given (NX-OS 8.5+/9.x; congestion victim on an F port)
	{"creditloss", "sanset_mds_port_credit_loss_total"}, // credit loss recoveries
	{"timeoutdiscard", "sanset_mds_port_timeout_discards_total"},
	// "transmit B2B credit transitions to zero": the attached device withheld
	// R_RDY until the port ran out of credits (the slow-drain signal).
	{"txb2bcredittransitionstozero", "sanset_mds_port_tx_credit_zero_total"},
	{"txbbcredittransitionstozero", "sanset_mds_port_tx_credit_zero_total"},
	{"txcredittransitionstozero", "sanset_mds_port_tx_credit_zero_total"},
}

func squash(k string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return -1
	}, k)
}

// Counters picks the known counters out of an interface's fields: metric name -> value.
// matched lists which NX-OS key fed each fuzzy metric.
func (f *Iface) Counters() (vals map[string]float64, matched map[string]string) {
	vals, matched = map[string]float64{}, map[string]string{}
	for _, c := range exactCounters {
		if v, ok := num(f.Fields[c.key]); ok {
			vals[c.metric] = v
		}
	}
	keys := make([]string, 0, len(f.Fields))
	for k := range f.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, fc := range fuzzyCounters {
		for _, k := range keys {
			sk := squash(k)
			if !strings.Contains(sk, fc.contains) || strings.Contains(sk, "hist") || strings.Contains(sk, "percent") || strings.Contains(sk, "last") {
				continue
			}
			if v, ok := num(f.Fields[k]); ok {
				vals[fc.metric] += v // e.g. tx and rx credit loss both count
				if matched[fc.metric] != "" {
					matched[fc.metric] += ","
				}
				matched[fc.metric] += k
			}
		}
	}
	return vals, matched
}
