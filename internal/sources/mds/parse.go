package mds

import (
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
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

// looseWWN reads a WWN in any form the switch may print it ("50:00:...",
// "5000097300000001", "0x50000973...", "50-00-...", upper case) and returns
// it as SANset keys it (lower case, colons). ok false: not a WWN.
func looseWWN(v any) (string, bool) {
	s := str(v)
	if s == "" {
		return "", false
	}
	w := kuparashit.NormWWPN(s)
	return w, wwnRe.MatchString(w)
}

// fcidAny reads an FCID sent as a string ("0x010203") or, by some
// releases, as a JSON number (66051).
func fcidAny(v any) string {
	if f, ok := v.(float64); ok && f >= 0 && f < 1<<24 {
		return fmt.Sprintf("0x%06x", int(f))
	}
	return fcid(str(v))
}

// FCIDDomain is the domain id in an FCID ("0x0a0100" -> 10); 0 when unreadable.
func FCIDDomain(f string) int {
	v, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(f)), "0x"), 16, 32)
	if err != nil || v > 0xffffff {
		return 0
	}
	return int(v >> 16)
}

// domainID reads a domain id given in decimal ("10") or hex ("0x0a"). 0 = none.
func domainID(v any) int {
	s := strings.ToLower(str(v))
	if h, ok := strings.CutPrefix(s, "0x"); ok {
		n, err := strconv.ParseUint(h, 16, 8)
		if err != nil {
			return 0
		}
		return int(n)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 239 {
		return 0
	}
	return n
}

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
	if txt, ok := body.(string); ok {
		lg := ParseFLOGIText(txt)
		if n, has := FLOGITotal(txt); has && n != len(lg) {
			// Rows lost to a layout SANset does not read, or a cut answer.
			slog.Warn("flogi text: footer total differs from rows read", "footer", n, "rows", len(lg))
		}
		return lg
	}
	var out []Login
	seenLogin := map[string]bool{} // a chunk-mode or retried read can repeat a row
	walk(body, nil, func(o, _ map[string]any) {
		// Row keys per release: port_name/node_name (8.x, 9.x), pwwn/nwwn,
		// port_wwn, wwpn; interface, intf, if_name; fcid, fc_id, port_id.
		pn := first(o, nil, "port_name", "pwwn", "port_wwn", "wwpn", "portname")
		if pn == nil {
			return
		}
		pi := first(o, nil, "interface", "intf", "if_name", "ifname", "interface_name", "port")
		if pi == nil {
			return
		}
		if _, ok := looseWWN(pn); !ok {
			return
		}
		l := Login{
			Port: NormIface(str(pi)), VSAN: intOf(first(o, nil, "vsan", "vsan_id", "vsanid")),
			FCID:    fcidAny(first(o, nil, "fcid", "fc_id", "port_id", "fcid_hex")),
			WWPN:    kuparashit.NormWWPN(str(pn)),
			NodeWWN: kuparashit.NormWWPN(str(first(o, nil, "node_name", "nwwn", "node_wwn", "wwnn", "nodename"))),
		}
		if k := l.Port + "|" + strconv.Itoa(l.VSAN) + "|" + l.WWPN + "|" + l.FCID; !seenLogin[k] {
			seenLogin[k] = true
			out = append(out, l)
		}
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
	// Refs say how to find each of those members (one ref per member):
	// the topology build resolves them from the fabric's FLOGI database,
	// the switch the interface belongs to, or the device-alias database.
	Refs []MemberRef `json:"refs,omitempty"`
	// FCIDs is what inventories saved before Refs carried (fcid members
	// only); still read, no longer written.
	FCIDs []string `json:"fcids,omitempty"`
	// Roles: the smart-zoning role of each pWWN member that has one
	// ("init", "target" or "both"; zones_smart.go). A member with no entry
	// was given no role. RolesRead: parsed by a release that keeps roles
	// (false in inventories saved before: roles not known).
	Roles     map[string]string `json:"roles,omitempty"`
	RolesRead bool              `json:"roles_read,omitempty"`
	// FCAliases: the fcalias members of the zone, name -> its pWWNs (from the
	// zoneset's own expansion, or "show fcalias"). An fcalias whose pWWNs
	// are not known has an empty list.
	FCAliases map[string][]string `json:"fcaliases,omitempty"`
}

// MemberRef is a zone member given by something other than its pWWN.
type MemberRef struct {
	// Port and SWWN: "interface fc1/5 swwn 20:00:..." (NX-API puts the switch
	// WWN in the member's "wwn" field, next to intf_fc or intf_port_ch).
	// Every pWWN logged in on that switch port is a member.
	Port string `json:"port,omitempty"`
	SWWN string `json:"swwn,omitempty"`
	// Alias: a device-alias member, resolved from "show device-alias database".
	Alias string `json:"alias,omitempty"`
	// FCID: a member zoned by fcid, or an online member's FCID (online_fcid).
	FCID string `json:"fcid,omitempty"`
	// Domain: "interface fc1/5 domain-id 10" (a port of the switch with that
	// domain id; no switch WWN given). Every login whose FCID starts with
	// that domain on that port is a member.
	Domain int `json:"domain,omitempty"`
	// FCAlias: an fcalias member whose own members the zoneset did not
	// list; the collector resolves it from "show fcalias" (ResolveFCAliases).
	FCAlias string `json:"fcalias,omitempty"`
	// Role: the member's smart-zoning role (init, target, both), "" when none.
	Role string `json:"role,omitempty"`
	// InFCAlias: the fcalias this member was listed under (a device-alias,
	// fcid or interface inside an fcalias).
	InFCAlias string `json:"in_fcalias,omitempty"`
}

// isZone: a zone row. Assumed layouts name it in zone_name; Cisco's MDS
// NX-API reference (8.5(1) and 9.4(x), "show zone active", "show zone")
// calls it "name", next to "vsan" and its member table TABLE_zone_member
// (https://developer.cisco.com/cisco-mds-9000-series-nx-api-reference/latest/zoning/).
// The member table of another release may carry another name, so any
// TABLE_*member* beside "name" counts, except a zoneset's list of zone names
// (TABLE_zoneset_member) and an fcalias's members (TABLE_fcalias_member).
func isZone(o map[string]any) bool {
	hasName := false
	for k := range o {
		switch squash(k) {
		case "zonename", "zonenm":
			return true
		case "name", "zname":
			hasName = true
		}
	}
	if !hasName {
		return false
	}
	for k := range o {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "table_") && strings.Contains(lk, "member") &&
			!strings.Contains(lk, "zoneset") && !strings.Contains(lk, "fcalias") {
			return true
		}
	}
	return false
}

// memberRow reads a zone member row as the plain member keys (type, wwn,
// intf_fc, dev_alias, ...). An fcalias member is given as a row naming the
// alias (fcalias_name, fcalias_vsan_id) with the alias's own members nested
// beneath it, keyed fcalias_member_type, fcalias_wwn, fcalias_intf_fc,
// fcalias_dev_alias (Cisco mdssdk nxapikeys/fcaliaskeys.py,
// https://github.com/Cisco-SAN/mdssdk/blob/master/mdssdk/nxapikeys/fcaliaskeys.py).
// Those keys are read without the prefix, so an interface member of an
// fcalias (whose fcalias_wwn is the SWITCH WWN) is not taken for a pWWN.
// nil: the alias row itself, whose members are read on their own rows;
// an alias row with no members beneath it is one unresolved member.
func memberRow(m map[string]any) map[string]any {
	m = lcKeys(m)
	_, named := m["fcalias_name"]
	if named || strings.EqualFold(str(m["type"]), "fcalias") {
		for _, v := range m {
			switch v.(type) {
			case map[string]any, []any:
				return nil
			}
		}
		return map[string]any{"type": "fcalias", "fcalias_name": m["fcalias_name"]}
	}
	plain := true
	for k := range m {
		if strings.HasPrefix(k, "fcalias_") {
			plain = false
			break
		}
	}
	if plain {
		return m
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		k = strings.TrimPrefix(k, "fcalias_")
		if k == "member_type" {
			k = "type"
		}
		out[k] = v
	}
	return out
}

// ParseZones reads "show zoneset active". It takes every object carrying a
// zone_name, its VSAN and zoneset from the nearest field that names them, and
// every WWN-looking value under it as a member. Layout (Cisco MDS NX-API
// reference, zoning): TABLE_zoneset/ROW_zoneset{zoneset_name, zoneset_vsan_id,
// TABLE_zone/ROW_zone{zone_name, zone_vsan_id, TABLE_zone_member/ROW_zone_member
// {type, wwn, fcid, online_fcid, dev_alias, intf_fc, intf_port_ch, ...}}}.
// A single row comes as an object, not a one-element array.
//
// "wwn" is the pWWN for a pwwn member, the fabric port WWN for an fwwn
// member (resolved later to the logins on that port) and the SWITCH WWN for
// an interface member: that one is not a member, the switch port is.
func ParseZones(body any) []Zone {
	if txt, ok := body.(string); ok {
		return ParseZonesText(txt)
	}
	var out []Zone
	walk(body, nil, func(o, ctx map[string]any) {
		if !isZone(o) {
			return
		}
		z := Zone{Name: str(first(o, nil, "zone_name", "zonename", "zone_nm", "name"))}
		// The zoneset row holding this zone names it in zoneset_name, or
		// (Cisco's "name"/"vsan" layout) in name: ctx carries only the
		// ancestors' fields, so "name" there is the zoneset's, not the zone's.
		z.Zoneset = str(first(nil, ctx, "zoneset_name", "zonesetname", "zoneset", "zs_name", "name"))
		z.VSAN = intOf(first(o, ctx, "zone_vsan_id", "zoneset_vsan_id", "vsan_id", "vsan"))
		seen := map[string]bool{}
		z.RolesRead = true
		walk(o, nil, func(m, ctx map[string]any) {
			if isZone(m) {
				return // the zone object itself: members are nested
			}
			// The fcalias a nested row belongs to, and the smart-zoning role
			// (the member's own, else its fcalias row's).
			fca, role := jsonFCAliasRole(m, ctx)
			if m = memberRow(m); m == nil {
				return // an fcalias row: its members are read on their own rows
			}
			typ := strings.ToLower(str(first(m, nil, "type", "member_type")))
			port := strings.ToLower(strings.ReplaceAll(str(first(m, nil, "intf_fc", "intf_vfc", "intf_san_port_ch", "intf_name", "interface", "intf")), " ", ""))
			if pc := str(m["intf_port_ch"]); port == "" && pc != "" {
				if port = pcName(pc, true); port == "" {
					port = strings.ToLower(strings.ReplaceAll(pc, " ", ""))
				}
			}
			if port != "" || typ == "interface" {
				ref := MemberRef{Port: port, FCID: fcidAny(first(m, nil, "online_fcid", "fcid"))}
				if w, ok := looseWWN(first(m, nil, "wwn", "swwn")); ok {
					ref.SWWN = w
				} else {
					ref.Domain = domainID(first(m, nil, "domain_id", "domain", "intf_domain_id", "domainid"))
				}
				ref.Role = role
				if typ != "fcalias" {
					ref.InFCAlias = fca
				}
				z.Unresolved++
				z.Refs = append(z.Refs, ref)
				return
			}
			found := false
			for k, v := range m {
				w, ok := looseWWN(v)
				lk := strings.ToLower(k)
				if ok && strings.Contains(lk, "wwn") {
					if strings.Contains(lk, "node") || lk == "swwn" || strings.Contains(lk, "nwwn") || strings.Contains(lk, "wwnn") {
						continue
					}
					if !seen[w] {
						seen[w] = true
						z.Members = append(z.Members, w)
					}
					z.addRole(w, role)
					z.addFCAlias(fca, w)
					found = true
				}
			}
			if !found && (m["type"] != nil || m["dev_alias"] != nil || m["fcid"] != nil) {
				ref := MemberRef{FCID: fcidAny(first(m, nil, "fcid", "online_fcid")), Role: role}
				if typ == "device-alias" || (typ == "" && m["dev_alias"] != nil) {
					ref.Alias = str(m["dev_alias"])
				}
				if typ == "fcalias" {
					ref.FCAlias = str(first(m, nil, "fcalias_name", "name", "alias"))
					z.addFCAlias(ref.FCAlias, "")
				} else {
					ref.InFCAlias = fca
					z.addFCAlias(fca, "")
				}
				z.Unresolved++
				z.Refs = append(z.Refs, ref)
			}
		})
		sort.Strings(z.Members)
		sort.Slice(z.Refs, func(i, j int) bool { return refKey(z.Refs[i]) < refKey(z.Refs[j]) })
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

func refKey(r MemberRef) string {
	k := r.SWWN + "|" + r.Port + "|" + r.Alias + "|" + r.FCID + "|" + strconv.Itoa(r.Domain)
	if r.FCAlias != "" {
		k += "|fcalias " + r.FCAlias
	}
	return k
}

// ParseDeviceAliases reads "show device-alias database"
// (TABLE_device_alias_database/ROW_device_alias_database{dev_alias_name, pwwn}):
// alias name -> pWWN.
func ParseDeviceAliases(body any) map[string]string {
	out := map[string]string{}
	if txt, ok := body.(string); ok {
		// A release or a refused "| json" prints the database as text:
		// "device-alias name host1 pwwn 21:00:00:24:ff:00:00:01".
		for _, ln := range textLines(txt) {
			if m := aliasDBLine.FindStringSubmatch(ln); m != nil {
				if w, ok := looseWWN(m[2]); ok {
					out[m[1]] = w
				}
			}
		}
		return out
	}
	walk(body, nil, func(o, _ map[string]any) {
		name := str(first(o, nil, "dev_alias_name", "device_alias", "dev_alias", "device_alias_name", "alias_name", "alias", "devalias"))
		if w, ok := looseWWN(first(o, nil, "pwwn", "port_wwn", "wwn", "device_alias_pwwn", "pwwn_value", "port_name", "wwpn")); name != "" && ok {
			out[name] = w
		}
	})
	return out
}

var switchWWNRe = regexp.MustCompile(`(?i)switch\s+wwn\s+is\s+([0-9a-f]{2}(?::[0-9a-f]{2}){7})`)

// ParseSwitchWWN reads the text of "show wwn switch" ("Switch WWN is 20:00:...").
func ParseSwitchWWN(text string) string {
	if m := switchWWNRe.FindStringSubmatch(text); m != nil {
		return kuparashit.NormWWPN(m[1])
	}
	return ""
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
	// Another release writes the same key in another case or with other
	// separators (zoneName, Zone-Name, ZONE_NAME): compared squashed.
	for _, m := range []map[string]any{o, ctx} {
		if len(m) == 0 {
			continue
		}
		var sq map[string]string
		for _, k := range keys {
			if sq == nil {
				sq = make(map[string]string, len(m))
				for mk := range m {
					sq[squash(mk)] = mk
				}
			}
			if mk, ok := sq[squash(k)]; ok {
				return m[mk]
			}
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
	// TrunkUp: the VSANs up on this trunk ("show interface" trunk_vsans_up,
	// trunkvsans.go); TrunkKnown false when the answer did not say.
	TrunkUp    []int `json:"trunk_up,omitempty"`
	TrunkKnown bool  `json:"trunk_known,omitempty"`
}

// FCPort reports whether an interface carries FC traffic (fc1/1, port-channel10,
// san-port-channel10, vfc5). mgmt, sup, Ethernet and IP storage are skipped.
func FCPort(name string) bool {
	n := NormIface(name)
	return strings.HasPrefix(n, "fc") || strings.HasPrefix(n, "port-channel") || strings.HasPrefix(n, "san-port-channel") || strings.HasPrefix(n, "vfc")
}

// Iface is one interface's fields from every counter command, merged.
type Iface struct {
	Port   Port
	Fields map[string]any
	depth  map[string]int // how deep in its row each field was read (flatten)
}

// ParseInterfaces merges the per-interface rows of any number of outputs
// ("show interface", "show interface counters detailed") by interface name.
// Releases name the interface key differently ("interface", "interface_name",
// "intf", "if_name", "ifName"...) and print names differently ("FC01/01",
// "port-channel 5"); a layout that keys each row by the port's name
// ({"fc1/1": {...}}) is read too. Names are normalised (NormIface).
func ParseInterfaces(bodies ...any) map[string]*Iface {
	out := map[string]*Iface{}
	row := func(o map[string]any, name string) {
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
		// Nested counter groups (TABLE_counters ...) are flattened into
		// Fields; a shallower value wins (counters_meaning.go).
		f.flatten(o, name)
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
		if up, ok := trunkVSANs(f.Fields); ok {
			p.TrunkUp, p.TrunkKnown = up, true
		}
	}
	for _, b := range bodies {
		walk(b, nil, func(o, _ map[string]any) {
			if name := ifaceName(o); name != "" {
				row(o, name)
				return
			}
			// {"fc1/1": {...}, "fc1/2": {...}}: the row's key is its name.
			for k, v := range o {
				if m, ok := v.(map[string]any); ok && ifaceKeyRe.MatchString(NormIface(k)) && ifaceName(m) == "" {
					row(m, NormIface(k))
				}
			}
		})
	}
	return out
}

// ifaceNameKeys: the squashed key names a release may give a row's interface name.
var ifaceNameKeys = map[string]bool{"interface": true, "interfacename": true, "intf": true, "intfname": true,
	"ifname": true, "iface": true, "ifacename": true, "interfaceid": true, "intfid": true}

// ifaceKeyRe: a whole key that is an FC interface name (row-keyed layout).
var ifaceKeyRe = regexp.MustCompile(`^(?:fc\d+/\d+(?:/\d+)?|vfc\d+(?:/\d+)?|(?:san-)?port-channel\d+)$`)

// ifaceName: the normalised interface name a row carries, "" if none.
// "interface" first; then any key a release names it by, case ignored.
func ifaceName(o map[string]any) string {
	if n := str(o["interface"]); n != "" {
		return NormIface(n)
	}
	keys := make([]string, 0, 4)
	for k := range o {
		if ifaceNameKeys[squash(k)] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if n := str(o[k]); n != "" {
			return NormIface(n)
		}
	}
	return ""
}

var ifaceNormRe = regexp.MustCompile(`^([a-z][a-z-]*?)\s*(\d[\d/\s]*)$`)

// NormIface writes an interface name one way: lower case, no space between
// kind and number ("port-channel 5", "san-port-channel 5"), no leading
// zeros ("FC01/01" -> "fc1/1"). Other names are only trimmed and lowered.
func NormIface(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	m := ifaceNormRe.FindStringSubmatch(n)
	if m == nil {
		return n
	}
	parts := strings.Split(strings.ReplaceAll(m[2], " ", ""), "/")
	for i, p := range parts {
		if t := strings.TrimLeft(p, "0"); t != "" {
			parts[i] = t
		} else if p != "" {
			parts[i] = "0"
		}
	}
	return m[1] + strings.Join(parts, "/")
}

// KeysSeen lists the keys of an answer, top level first, then each level
// down (at most n), so an error can name a layout the parser does not know.
func KeysSeen(n int, bodies ...any) []string {
	var out []string
	seen := map[string]bool{}
	level := bodies
	for len(level) > 0 && len(out) < n {
		var next []any
		for _, v := range level {
			switch t := v.(type) {
			case map[string]any:
				ks := make([]string, 0, len(t))
				for k := range t {
					ks = append(ks, k)
				}
				sort.Strings(ks)
				for _, k := range ks {
					if !seen[k] && len(out) < n {
						seen[k] = true
						out = append(out, k)
					}
					next = append(next, t[k])
				}
			case []any:
				if len(t) > 0 {
					next = append(next, t[0]) // one row tells the layout
				}
			}
		}
		level = next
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
	case "m":
		return v * 1e6
	}
	// A bare number: NX-OS prints Mbps ("8000"); a release that sends the
	// speed as a JSON number in Gbps (32) would otherwise read as 32 Mbps and
	// show a busy port at 100000%. No FC or FCoE port runs under 1000 Mbps.
	if v < 1000 {
		return v * 1e9
	}
	return v * 1e6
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
	{"rxwait", "sanset_mds_port_rxwait_total"},          // 2.5 µs ticks with zero Rx credits given (NX-OS 9.3(2)+ on 64G ports per Cisco RxWait white paper; congestion victim on an F port)
	{"creditloss", "sanset_mds_port_credit_loss_total"}, // credit loss recoveries
	{"timeoutdiscard", "sanset_mds_port_timeout_discards_total"},
	// "transmit B2B credit transitions to zero": the attached device withheld
	// R_RDY until the port ran out of credits (the slow-drain signal).
	// Any spelling txCreditZeroKey accepts (tx_b2b_credit_to_zero, ...).
	{"txcredittozero", "sanset_mds_port_tx_credit_zero_total"},
}

// windowKey: a key that ends in a time window ("_1s", "_1m", "_1hr",
// "_72hr", "_24h", "_7d", "_5min"): a figure over that window, not a running total.
var windowKey = regexp.MustCompile(`\d+(s|sec|m|min|h|hr|hrs|d|day|days)$`)

// notCounter: a key next to a running total that is not one: history,
// last-event times, percentages ("Percentage TxWait not available for last
// 1s/1m/1h/72h" prints as tx_wait_unavailable_1s ...), windowed figures,
// averages and peaks. Added into a _total, they make it go down and up again,
// which a rate() reads as a counter reset: a false burst of TxWait.
func notCounter(sk string) bool {
	for _, w := range []string{"hist", "percent", "pct", "last", "unavail", "notavail", "avg", "average", "max", "min", "peak", "rate", "ratio", "threshold"} {
		if strings.Contains(sk, w) {
			return true
		}
	}
	return windowKey.MatchString(sk)
}

// fallbackCounters are read only when no other key fed their metric, so a
// release that names the counter twice (show interface and counters
// detailed) is not counted twice.
var fallbackCounters = map[string]bool{"txb2bcredittozero": true}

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
		if v, ok := num(f.Fields[c.key]); ok && finite(v) && (v >= 0 || !c.cumulative) {
			vals[c.metric] = v
		}
	}
	rateFromBits(f.Fields, vals) // counters_meaning.go
	// Link resets, link failures, FEC (linkcounters.go).
	linkValues(f.Fields, vals, matched)
	keys := make([]string, 0, len(f.Fields))
	for k := range f.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, fc := range fuzzyCounters {
		if fallbackCounters[fc.contains] && matched[fc.metric] != "" {
			continue // the same counter already read under its other name
		}
		for _, k := range keys {
			sk := squash(k)
			if !strings.Contains(sk, fc.contains) && !(fc.contains == "txcredittozero" && txCreditZeroKey(sk)) || notCounter(sk) || windowField(k) {
				continue // percentages and 1s/1m/1h/72h windows are not the count (counters_meaning.go)
			}
			if fc.contains != "txcredittozero" && txCreditZeroKey(sk) {
				continue
			}
			if v, ok := num(f.Fields[k]); ok && finite(v) && v >= 0 {
				if fc.contains == "txcredittozero" {
					// one counter under several spellings (show interface and
					// counters detailed both name it on 9.4): never summed
					vals[fc.metric] = math.Max(vals[fc.metric], v)
				} else {
					vals[fc.metric] += v // e.g. tx and rx credit loss both count
				}
				if matched[fc.metric] != "" {
					matched[fc.metric] += ","
				}
				matched[fc.metric] += k
			}
		}
	}
	return vals, matched
}

var (
	zsetLine   = regexp.MustCompile(`(?i)^\s*zoneset\s+name\s+(\S+)\s+vsan\s+(\d+)`)
	zoneLine   = regexp.MustCompile(`(?i)^\s*zone\s+name\s+(\S+)\s+vsan\s+(\d+)`)
	pwwnInLine = regexp.MustCompile(`(?i)\b(?:pwwn|fwwn)\s+((?:0x)?[0-9a-f]{2}(?:[:-]?[0-9a-f]{2}){7})\b`)
	intfInLine = regexp.MustCompile(`(?i)\binterface\s+(fc\d+/\d+(?:/\d+)?|vfc\d+(?:/\d+)?|(?:san-)?port-channel\s*\d+)(?:\s+swwn\s+((?:0x)?[0-9a-f]{2}(?:[:-]?[0-9a-f]{2}){7})|\s+domain-id\s+(0x[0-9a-f]+|\d+))?`)
	// otherMember: member kinds SANset cannot turn into a pWWN from the
	// zoneset alone; counted as unresolved, not dropped.
	otherMember = regexp.MustCompile(`(?i)^(?:symbolic-nodename|ip-address|ipv6-address|domain-id|interface)\s`)
	// A trailing smart-zoning role (init, target, both) may follow the alias.
	aliasLine   = regexp.MustCompile(`(?i)\bdevice-alias\s+([^\s\]]+)\]?(?:\s+(?:init|initiator|target|both))?\s*$`)
	aliasDBLine = regexp.MustCompile(`(?i)\bdevice-alias\s+name\s+(\S+)\s+pwwn\s+((?:0x)?[0-9a-f]{2}(?:[:-]?[0-9a-f]{2}){7})\b`)
	fcidInLine  = regexp.MustCompile(`(?i)\bfcid\s+(0x[0-9a-f]+)`)
	fcaliasLine = regexp.MustCompile(`(?i)^\s*fcalias\s+name\s+(\S+)\s+vsan\s+(\d+)`)
)

// ParseZonesText reads the printed "show zoneset active" (cli_show_ascii),
// for releases with no JSON for it:
//
//	zoneset name ZS_A vsan 10
//	  zone name esx01_hba0 vsan 10
//	  * fcid 0x010000 [pwwn 20:00:00:25:b5:a0:00:01]
//	    pwwn 50:00:09:73:00:00:00:01 [pmax1_fa1]
//	    device-alias unknown_host
//	  * fcid 0x010100 [interface fc1/2 swwn 20:00:00:2a:6a:fd:04:a0]
//
// "*" marks an online member and its FCID; a bracketed name after a pWWN is
// only how the switch shows its alias. The result matches ParseZones.
func ParseZonesText(text string) []Zone {
	var out []Zone
	var z *Zone
	zoneset := ""
	done := func() {
		if z == nil {
			return
		}
		sort.Strings(z.Members)
		sort.Slice(z.Refs, func(i, j int) bool { return refKey(z.Refs[i]) < refKey(z.Refs[j]) })
		out = append(out, *z)
		z = nil
	}
	seen := map[string]bool{}
	pending := -1 // index in z.Refs of an fcalias line not followed by its members yet
	fca, fcaRole, fcaIndent := "", "", 0
	for _, ln := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if m := zsetLine.FindStringSubmatch(ln); m != nil {
			pending, fca = -1, ""
			done()
			zoneset = m[1]
			continue
		}
		if m := zoneLine.FindStringSubmatch(ln); m != nil {
			pending, fca = -1, ""
			done()
			vs, _ := strconv.Atoi(m[2])
			z = &Zone{Name: m[1], Zoneset: zoneset, VSAN: vs, RolesRead: true}
			seen = map[string]bool{}
			continue
		}
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "*"))
		if z == nil || t == "" {
			continue
		}
		indent := len(ln) - len(strings.TrimLeft(ln, " *\t"))
		role := lineRole(t)
		if m := fcaliasLine.FindStringSubmatch(t); m != nil {
			// An fcalias member: its members follow, indented deeper, when
			// the switch expands it; if none follows it is resolved from
			// "show fcalias". A role on the fcalias line is its members'.
			z.Unresolved++
			z.Refs = append(z.Refs, MemberRef{FCAlias: m[1], Role: role})
			z.addFCAlias(m[1], "")
			pending, fca, fcaRole, fcaIndent = len(z.Refs)-1, m[1], role, indent
			continue
		}
		inAlias := fca != "" && indent > fcaIndent
		if !inAlias {
			fca, pending = "", -1
		}
		if pending >= 0 { // the fcalias above is expanded here: its members count, not the alias
			z.Refs = append(z.Refs[:pending], z.Refs[pending+1:]...)
			z.Unresolved--
			pending = -1
		}
		if role == "" && inAlias {
			role = fcaRole
		}
		in := ""
		if inAlias {
			in = fca
		}
		online := ""
		if m := fcidInLine.FindStringSubmatch(t); m != nil {
			online = fcid(m[1])
		}
		switch {
		case pwwnInLine.MatchString(t):
			w, ok := looseWWN(pwwnInLine.FindStringSubmatch(t)[1])
			if !ok {
				z.Unresolved++
				z.Refs = append(z.Refs, MemberRef{FCID: online, Role: role, InFCAlias: in})
				continue
			}
			if !seen[w] {
				seen[w] = true
				z.Members = append(z.Members, w)
			}
			z.addRole(w, role)
			z.addFCAlias(in, w)
		case intfInLine.MatchString(t):
			m := intfInLine.FindStringSubmatch(t)
			port := strings.ToLower(strings.ReplaceAll(m[1], " ", ""))
			ref := MemberRef{Port: port, FCID: online, Role: role, InFCAlias: in}
			if w, ok := looseWWN(m[2]); ok {
				ref.SWWN = w
			}
			ref.Domain = domainID(m[3])
			z.Unresolved++
			z.Refs = append(z.Refs, ref)
		case aliasLine.MatchString(t):
			z.Unresolved++
			z.Refs = append(z.Refs, MemberRef{Alias: aliasLine.FindStringSubmatch(t)[1], FCID: online, Role: role, InFCAlias: in})
		case online != "" && strings.HasPrefix(strings.ToLower(t), "fcid"):
			z.Unresolved++
			z.Refs = append(z.Refs, MemberRef{FCID: online, Role: role, InFCAlias: in})
		case otherMember.MatchString(t):
			z.Unresolved++
			z.Refs = append(z.Refs, MemberRef{FCID: online, Role: role, InFCAlias: in})
		}
	}
	done()
	sort.Slice(out, func(i, j int) bool {
		if out[i].VSAN != out[j].VSAN {
			return out[i].VSAN < out[j].VSAN
		}
		return out[i].Name < out[j].Name
	})
	return out
}

var flogiTotalLine = regexp.MustCompile(`(?i)total\s+number\s+of\s+(?:flogi|entries)\s*=\s*(\d+)`)

// FLOGITotal is the switch's own count of FLOGI/FDISC logins in an answer of
// "show flogi database": total_no_of_flogi in JSON (Cisco MDS NX-API
// reference, flogi, https://developer.cisco.com/docs/mds-9000-nx-api-reference/flogi;
// real 9.4(5) answer in NetApp Harvest's test data), "Total number of flogi
// = 6." in text. ok false: the answer does not say. A parsed answer with
// fewer logins than this is incomplete (a cut answer, rows in a layout the
// parser does not know).
func FLOGITotal(body any) (int, bool) {
	if txt, ok := body.(string); ok {
		m := flogiTotalLine.FindStringSubmatch(txt)
		if m == nil {
			return 0, false
		}
		n, err := strconv.Atoi(m[1])
		return n, err == nil
	}
	o, ok := body.(map[string]any)
	if !ok {
		return 0, false
	}
	v, ok := o["total_no_of_flogi"]
	if !ok {
		return 0, false
	}
	n, ok := num(v)
	if !ok || n < 0 {
		return 0, false
	}
	return int(n), true
}

// ZonesWithoutMembers reports whether a zoneset read found zones but not one
// member in any of them: the zone rows were read, their member rows were in
// a layout the parser does not know. Treated like no zones at all (the
// printed zoneset is asked instead), not as a fabric where nothing is zoned.
func ZonesWithoutMembers(zs []Zone) bool {
	if len(zs) == 0 {
		return false
	}
	for _, z := range zs {
		if len(z.Members) > 0 || z.Unresolved > 0 {
			return false
		}
	}
	return true
}

var flogiLine = regexp.MustCompile(`(?i)^\s*((?:sup-fc|fc|vfc-port-channel|vfc|san-port-channel|port-channel|fcip)\s*\d+(?:/\d+)*)\s+(\d+)\s+(0x[0-9a-f]+)\s+([0-9a-f]{2}(?::[0-9a-f]{2}){7})\s+([0-9a-f]{2}(?::[0-9a-f]{2}){7})`)

// ParseFLOGIText reads the printed "show flogi database":
//
//	INTERFACE        VSAN    FCID           PORT NAME               NODE NAME
//	fc1/1            10    0x010000  20:00:00:25:b5:a0:00:01 20:00:00:25:b5:00:00:01
//	                          [esx01_hba0]
//
// (the bracketed line is the device-alias). Same result as ParseFLOGI.
func ParseFLOGIText(text string) []Login {
	var out []Login
	seen := map[string]bool{}
	for _, ln := range textLines(text) {
		m := flogiLine.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		vs, _ := strconv.Atoi(m[2])
		l := Login{Port: strings.ToLower(strings.ReplaceAll(m[1], " ", "")), VSAN: vs, FCID: fcid(m[3]),
			WWPN: kuparashit.NormWWPN(m[4]), NodeWWN: kuparashit.NormWWPN(m[5])}
		// A chunk-mode or retried read can repeat a row.
		if k := l.Port + "|" + strconv.Itoa(vs) + "|" + l.WWPN + "|" + l.FCID; !seen[k] {
			seen[k] = true
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].WWPN < out[j].WWPN
	})
	return out
}

// lcKeys returns m with its keys lower case (m itself when they are).
func lcKeys(m map[string]any) map[string]any {
	lower := true
	for k := range m {
		if k != strings.ToLower(k) {
			lower = false
			break
		}
	}
	if lower {
		return m
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[strings.ToLower(k)] = v
	}
	return out
}

// ParseFCAliases reads "show fcalias" as printed text (the same on every
// release): "fcalias name X vsan N" followed by its members, "pwwn ..." (a
// device-alias member is kept by name in aliases). Key "vsan/name".
func ParseFCAliases(text string) (pwwns map[string][]string, aliases map[string][]string) {
	pwwns, aliases = map[string][]string{}, map[string][]string{}
	cur := ""
	for _, ln := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if m := fcaliasLine.FindStringSubmatch(ln); m != nil {
			cur = m[2] + "/" + m[1]
			if _, ok := pwwns[cur]; !ok {
				pwwns[cur] = nil
			}
			continue
		}
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "*"))
		if t != "" && ln[0] != ' ' && ln[0] != '\t' {
			cur = "" // a new top-level block (a running-config copy holds zones and the rest too)
		}
		if cur == "" || t == "" {
			continue
		}
		if m := pwwnInLine.FindStringSubmatch(t); m != nil {
			if w, ok := looseWWN(m[1]); ok && !slices.Contains(pwwns[cur], w) {
				pwwns[cur] = append(pwwns[cur], w)
			}
		} else if m := aliasLine.FindStringSubmatch(t); m != nil {
			aliases[cur] = append(aliases[cur], m[1])
		} else if !strings.HasPrefix(strings.ToLower(t), "fcalias") {
			continue
		}
	}
	return pwwns, aliases
}

// HasFCAliasRefs: some zone has an fcalias member whose pWWNs are not known.
func HasFCAliasRefs(zs []Zone) bool {
	for _, z := range zs {
		for _, r := range z.Refs {
			if r.FCAlias != "" {
				return true
			}
		}
	}
	return false
}

// ResolveFCAliases puts the pWWNs of each fcalias member (pwwns, by
// "vsan/name", from ParseFCAliases) in its zone; an fcalias holding
// device-aliases leaves those as alias refs (the topology resolves them).
// An fcalias not in the database stays unresolved.
func ResolveFCAliases(zs []Zone, pwwns, aliases map[string][]string) {
	for i := range zs {
		z := &zs[i]
		var keep []MemberRef
		for _, r := range z.Refs {
			k := strconv.Itoa(z.VSAN) + "/" + r.FCAlias
			ws, ok := pwwns[k]
			if r.FCAlias == "" || !ok {
				keep = append(keep, r)
				continue
			}
			z.Unresolved--
			for _, w := range ws {
				if !slices.Contains(z.Members, w) {
					z.Members = append(z.Members, w)
				}
				z.addRole(w, r.Role)
				z.addFCAlias(r.FCAlias, w)
			}
			for _, a := range aliases[k] {
				z.Unresolved++
				keep = append(keep, MemberRef{Alias: a, Role: r.Role, InFCAlias: r.FCAlias})
			}
		}
		z.Refs = keep
		sort.Strings(z.Members)
	}
}
