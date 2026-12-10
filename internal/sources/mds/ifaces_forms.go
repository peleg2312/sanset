package mds

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Interface rows come in several spellings across NX-OS 8.2 / 8.4 / 9.2 / 9.4
// (TABLE_interface, TABLE_counters, TABLE_interface_brief_fc, ... at any
// depth, a single row as an object). ifName finds the interface a row is
// about; ParseInterfacesText reads the printed forms.

// ifKeys: spellings of the interface key. "interface" is the documented one
// (mdssdk, Harvest testdata); the others are accepted only when the value
// looks like an MDS interface name (ifRe), so a zone "name" never matches.
var ifKeys = []string{"interface", "interface_name", "if_name", "ifname", "intf", "name", "port"}

var (
	ifRe     = regexp.MustCompile(`^(?:fc\d+/\d+(?:/\d+)?|vfc\d+(?:/\d+)?|(?:san-)?port-channel\d+)$`)
	ifSpaced = regexp.MustCompile(`^(fc|vfc|san-port-channel|port-channel)\s+(\d)`)
)

// normIf makes "Fc1/1", "fc 1/1", "port-channel 10" and "San-Port-Channel10"
// one spelling: fc1/1, port-channel10, san-port-channel10.
func normIf(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return ifSpaced.ReplaceAllString(s, "$1$2")
}

// ifName: the normalized FC / port-channel / vfc name a row carries, or "".
func ifName(o map[string]any) string {
	for _, k := range ifKeys {
		v, ok := o[k].(string)
		if !ok {
			continue
		}
		n := normIf(v)
		if k == "interface" {
			if n != "" && FCPort(n) {
				return n
			}
			continue
		}
		if ifRe.MatchString(n) {
			if _, isLogin := o["port_name"]; isLogin {
				return ""
			}
			return n
		}
	}
	return ""
}

// merge adds g's fields and port facts to f (the same interface read from
// another command).
func (f *Iface) merge(g *Iface) {
	for k, v := range g.Fields {
		if _, ok := f.Fields[k]; !ok {
			f.Fields[k] = v
		}
	}
	p, q := &f.Port, g.Port
	if p.State == "" {
		p.State = q.State
	}
	if p.Mode == "" {
		p.Mode = q.Mode
	}
	if p.Speed == "" {
		p.Speed = q.Speed
	}
	if p.VSAN == 0 {
		p.VSAN = q.VSAN
	}
	if p.PortWWN == "" {
		p.PortWWN = q.PortWWN
	}
}

var (
	// "fc1/1 is up", "fc1/3 is down (Link failure or not-connected)",
	// "port-channel 10 is trunking"
	ifHeadIs = regexp.MustCompile(`(?i)^((?:fc|vfc)\d+/\d+(?:/\d+)?|(?:san-)?port-channel\s*\d+|vfc\d+)\s+is\s+([A-Za-z]+)(?:\s*\((.*)\))?`)
	// a bare "fc1/1" block header (show interface counters)
	ifHeadBare = regexp.MustCompile(`(?i)^((?:fc|vfc)\d+/\d+(?:/\d+)?|(?:san-)?port-channel\s*\d+|vfc\d+)\s*:?\s*$`)
	// brief table row: name vsan adminMode trunk status sfp operMode speed channel
	ifBriefRow = regexp.MustCompile(`(?i)^((?:fc|vfc)\d+/\d+(?:/\d+)?|(?:san-)?port-channel\s*\d+)\s+(.+)$`)

	reFramesIn  = regexp.MustCompile(`(?i)(\d+)\s+frames\s+input,\s*(\d+)\s+bytes`)
	reFramesOut = regexp.MustCompile(`(?i)(\d+)\s+frames\s+output,\s*(\d+)\s+bytes`)
	reRate      = regexp.MustCompile(`(?i)(\d+)\s+(minutes?|seconds?)\s+(input|output)\s+rate\s+(\d+)\s+bits/sec,\s*(\d+)\s+bytes/sec,\s*(\d+)\s+frames/sec`)
	reDiscCRC   = regexp.MustCompile(`(?i)^\s*(\d+)\s+discards?,\s*(\d+)\s+(crc(?:/fcs)?|errors?)\b`)
	reCRCUnk    = regexp.MustCompile(`(?i)^\s*(\d+)\s+crc\b`)
	rePortWWN   = regexp.MustCompile(`(?i)^\s*Port WWN is\s+(\S+)`)
	rePortMode  = regexp.MustCompile(`(?i)Port mode is\s+([A-Za-z]+)`)
	rePortVSAN  = regexp.MustCompile(`(?i)Port vsan is\s+(\d+)`)
	reSpeed     = regexp.MustCompile(`(?i)^\s*Speed is\s+(.+?)\s*$`)
	reCountLine = regexp.MustCompile(`^\s*(\d+)\s+([A-Za-z][A-Za-z0-9 /_()-]*?)\s*$`)
)

// ParseInterfacesText reads the printed "show interface", "show interface
// counters" / "counters detailed" and "show interface brief" (cli_show_ascii),
// for releases whose JSON the parser cannot read or that have none:
//
//	fc1/1 is up
//	    Port WWN is 20:01:00:3a:9c:00:00:01
//	    Port mode is F, FCID is 0x010000
//	    Port vsan is 10
//	    Speed is 32 Gbps
//	    5 minutes input rate 8000 bits/sec, 1000 bytes/sec, 5 frames/sec
//	      1000 frames input, 2000000 bytes
//	        1 discard, 3 CRC/FCS
//	      900 frames output, 1800000 bytes
//	        2 discard, 0 error
//
// The result uses the same field names as the JSON, so Counters() and Port
// work unchanged.
func ParseInterfacesText(text string) map[string]*Iface {
	out := map[string]*Iface{}
	var cur *Iface
	section := "" // "rx" / "tx": which side the discard/error lines belong to
	get := func(name string) *Iface {
		n := normIf(name)
		f := out[n]
		if f == nil {
			f = &Iface{Port: Port{Name: n}, Fields: map[string]any{}}
			out[n] = f
		}
		return f
	}
	set := func(k string, v any) {
		if cur != nil {
			cur.Fields[k] = v
		}
	}
	inBrief := false
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		low := strings.ToLower(trim)
		if strings.HasPrefix(low, "interface") && strings.Contains(low, "vsan") && strings.Contains(low, "status") {
			inBrief, cur = true, nil // brief table header
			continue
		}
		if inBrief {
			if m := ifBriefRow.FindStringSubmatch(trim); m != nil {
				fs := strings.Fields(m[2])
				if len(fs) < 4 {
					continue
				}
				f := get(m[1])
				f.Fields["port_vsan"] = fs[0]
				f.Fields["admin_mode"] = fs[1]
				f.Fields["oper_port_state"] = fs[3]
				if len(fs) >= 6 {
					f.Fields["oper_mode"] = fs[5]
				}
				if len(fs) >= 7 && fs[6] != "--" {
					f.Fields["oper_speed"] = fs[6]
				}
				fillPort(f)
				continue
			}
			if strings.HasPrefix(trim, "-") || !strings.HasPrefix(low, "fc") && !strings.Contains(low, "channel") {
				continue
			}
		}
		if m := ifHeadIs.FindStringSubmatch(trim); m != nil && line[0] != ' ' && line[0] != '\t' {
			inBrief = false
			cur, section = get(m[1]), ""
			set("oper_port_state", m[2])
			if m[3] != "" {
				set("port_down_reason", m[3])
			}
			continue
		}
		if m := ifHeadBare.FindStringSubmatch(trim); m != nil && line[0] != ' ' && line[0] != '\t' {
			inBrief = false
			cur, section = get(m[1]), ""
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case rePortWWN.MatchString(trim):
			set("port_wwn", rePortWWN.FindStringSubmatch(trim)[1])
		case reRate.MatchString(trim):
			m := reRate.FindStringSubmatch(trim)
			dir := "rx"
			if strings.EqualFold(m[3], "output") {
				dir = "tx"
			}
			// the 5-minute figure wins over a 30-second one
			if _, have := cur.Fields[dir+"_rate_bytes_ps"]; !have || strings.HasPrefix(strings.ToLower(m[2]), "minute") {
				cur.Fields[dir+"_rate_bits_ps"], cur.Fields[dir+"_rate_bytes_ps"], cur.Fields[dir+"_rate_frames_ps"] = atoi(m[4]), atoi(m[5]), atoi(m[6])
			}
		case reFramesIn.MatchString(trim):
			m := reFramesIn.FindStringSubmatch(trim)
			section = "rx"
			set("rx_frames", atoi(m[1]))
			set("rx_bytes", atoi(m[2]))
		case reFramesOut.MatchString(trim):
			m := reFramesOut.FindStringSubmatch(trim)
			section = "tx"
			set("tx_frames", atoi(m[1]))
			set("tx_bytes", atoi(m[2]))
		case reDiscCRC.MatchString(trim) && section != "":
			m := reDiscCRC.FindStringSubmatch(trim)
			set(section+"_discard_frames", atoi(m[1]))
			if strings.HasPrefix(strings.ToLower(m[3]), "crc") {
				set("rx_invalid_crc", atoi(m[2]))
			} else {
				set(section+"_error_frames", atoi(m[2]))
			}
		case reCRCUnk.MatchString(trim) && section == "rx":
			set("rx_invalid_crc", atoi(reCRCUnk.FindStringSubmatch(trim)[1]))
		case rePortMode.MatchString(trim) || rePortVSAN.MatchString(trim):
			if m := rePortMode.FindStringSubmatch(trim); m != nil {
				set("oper_mode", m[1])
			}
			if m := rePortVSAN.FindStringSubmatch(trim); m != nil {
				set("port_vsan", m[1])
			}
		case reSpeed.MatchString(trim):
			if v := reSpeed.FindStringSubmatch(trim)[1]; !strings.EqualFold(v, "auto") {
				set("oper_speed", v)
			}
		default:
			// "1234 transmit B2B credit transitions to zero", "5 credit loss
			// recoveries", "9 TxWait ...": the fuzzy counters read them by name.
			if m := reCountLine.FindStringSubmatch(trim); m != nil {
				l := strings.ToLower(m[2])
				if strings.Contains(l, "credit") || strings.Contains(l, "txwait") || strings.Contains(l, "rxwait") || strings.Contains(l, "timeout") {
					set(strings.Join(strings.Fields(strings.NewReplacer("/", " ", "(", " ", ")", " ").Replace(l)), "_"), atoi(m[1]))
				}
			}
		}
	}
	for _, f := range out {
		fillPort(f)
	}
	return out
}

func atoi(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

// fillPort copies the port facts from a text row's fields (the JSON path
// does the same in ParseInterfaces).
func fillPort(f *Iface) {
	p := &f.Port
	if v := str(first(f.Fields, nil, "oper_port_state", "state", "status")); v != "" {
		p.State = v
	}
	if v := str(first(f.Fields, nil, "oper_mode", "mode")); v != "" && v != "--" {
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
}

// ShapeOf lists the keys of a decoded answer to a few levels, for the "no
// port read" message: enough to see which layout a release sends without a
// capture. e.g. "output.body.TABLE_x.ROW_x[foo]".
func ShapeOf(v any) string {
	var paths []string
	var rec func(v any, path string, d int)
	rec = func(v any, path string, d int) {
		if len(paths) >= 12 {
			return
		}
		switch t := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if d >= 4 || len(keys) == 0 {
				paths = append(paths, path+"{"+strings.Join(trunc(keys, 8), ",")+"}")
				return
			}
			leaf := true
			for _, k := range keys {
				switch t[k].(type) {
				case map[string]any, []any:
					leaf = false
				}
			}
			if leaf {
				paths = append(paths, path+"{"+strings.Join(trunc(keys, 8), ",")+"}")
				return
			}
			for _, k := range keys {
				rec(t[k], path+"."+k, d+1)
			}
		case []any:
			if len(t) == 0 {
				paths = append(paths, path+"[]")
				return
			}
			rec(t[0], path+"[]", d+1)
		case string:
			s := strings.Join(strings.Fields(t), " ")
			if len(s) > 60 {
				s = s[:60]
			}
			paths = append(paths, fmt.Sprintf("%s=text %q", path, s))
		default:
			paths = append(paths, path+"=scalar")
		}
	}
	rec(v, "", 0)
	return strings.Join(paths, "; ")
}

func trunc(s []string, n int) []string {
	if len(s) > n {
		return append(s[:n:n], "...")
	}
	return s
}
