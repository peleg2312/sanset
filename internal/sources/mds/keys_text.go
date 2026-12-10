package mds

import (
	"regexp"
	"strconv"
	"strings"
)

// Printed-text readers for the commands whose JSON layout differs between
// NX-OS releases (hunt round 3): when JSON answers but parses to nothing
// while the switch obviously has data, the printed table is read instead.
// Layouts follow Cisco's MDS 9000 command references (show port-channel
// database, show vsan, show license usage, show inventory, show environment)
// https://www.cisco.com/c/en/us/support/storage-networking/mds-9000-nx-os-san-os-software/products-command-reference-list.html
// (page not fetched from this sandbox: the layouts are from the command
// reference examples as remembered; each reader is covered by a fixture).

// hasRows: the JSON answer carries at least one nested object with a scalar
// field, i.e. a table row, not just {"number_of_entries": 0} or null.
// A parser that reads nothing from such an answer is a layout it does not
// know, not an empty switch.
func hasRows(body any) bool {
	var rec func(v any, depth int) bool
	rec = func(v any, depth int) bool {
		switch t := v.(type) {
		case map[string]any:
			for _, x := range t {
				switch x.(type) {
				case map[string]any, []any:
					if rec(x, depth+1) {
						return true
					}
				default:
					if depth > 0 {
						return true
					}
				}
			}
		case []any:
			for _, x := range t {
				if rec(x, depth+1) {
					return true
				}
			}
		}
		return false
	}
	return rec(body, 0)
}

var (
	pcHeadRe = regexp.MustCompile(`(?i)^\s*((?:san-)?port-channel)\s*(\d+)\b`)
	pcPortRe = regexp.MustCompile(`(?i)\b(fcip\d+|vfc\d+(?:/\d+)?|fc\d+/\d+(?:/\d+)?)\b\s*(?:\[([A-Za-z][\w-]*)\])?`)
)

// ParsePortChannelsText reads the printed "show port-channel database":
//
//	port-channel 5
//	    Administrative channel mode is active
//	    First operational port is fc1/1
//	    2 ports in total, 2 ports up
//	    Ports:   fc1/1     [up] *
//	             fc1/2     [up]
func ParsePortChannelsText(text string) []PortChannel {
	var rows []any
	var cur map[string]any
	var members []any
	flush := func() {
		if cur != nil {
			cur["TABLE_m"] = members
			rows = append(rows, cur)
		}
		cur, members = nil, nil
	}
	for _, ln := range textLines(text) {
		if m := pcHeadRe.FindStringSubmatch(ln); m != nil {
			flush()
			cur = map[string]any{"port_channel": strings.ToLower(m[1]) + m[2]}
			continue
		}
		if cur == nil || strings.Contains(strings.ToLower(ln), "first operational") {
			continue
		}
		for _, m := range pcPortRe.FindAllStringSubmatch(ln, -1) {
			members = append(members, map[string]any{"port": m[1], "port_status": m[2]})
		}
	}
	flush()
	return ParsePortChannels(rows)
}

var (
	invNameRe = regexp.MustCompile(`(?i)NAME:\s*"([^"]*)"\s*,\s*DESCR:\s*"([^"]*)"`)
	invPIDRe  = regexp.MustCompile(`(?i)PID:\s*([^,\s]*)\s*,\s*VID:\s*[^,]*,\s*SN:\s*(\S*)`)
)

// parseInventoryText reads the printed "show inventory":
//
//	NAME: "Chassis",  DESCR: "MDS 9710 (10 Slot) Chassis"
//	PID: DS-C9710 ,  VID: V03 ,  SN: JAE1234
func parseInventoryText(text string) []HWItem {
	var rows []any
	var name, desc string
	for _, ln := range textLines(text) {
		if m := invNameRe.FindStringSubmatch(ln); m != nil {
			name, desc = m[1], m[2]
			continue
		}
		if m := invPIDRe.FindStringSubmatch(ln); m != nil && name != "" {
			rows = append(rows, map[string]any{"name": name, "desc": desc, "productid": m[1], "serialnum": m[2]})
			name = ""
		}
	}
	return ParseInventory(rows)
}

var (
	vsanHeadRe = regexp.MustCompile(`(?i)^\s*vsan\s+(\d+)\s+information`)
	vsanKVRe   = regexp.MustCompile(`(?i)(name|state|interoperability mode|loadbalancing|operational state)\s*:\s*(\S+)`)
)

// parseVSANsText reads the printed "show vsan" ("vsan 1 information / name:VSAN0001 state:active / ...").
func parseVSANsText(text string) []VSAN {
	var rows []any
	var cur map[string]any
	for _, ln := range textLines(text) {
		if m := vsanHeadRe.FindStringSubmatch(ln); m != nil {
			cur = map[string]any{"vsan_id": m[1]}
			rows = append(rows, cur)
			continue
		}
		if cur == nil {
			continue
		}
		for _, m := range vsanKVRe.FindAllStringSubmatch(ln, -1) {
			switch strings.ToLower(m[1]) {
			case "name":
				cur["vsan_name"] = m[2]
			case "state":
				cur["state"] = m[2]
			case "interoperability mode":
				cur["interop_mode"] = m[2]
			case "loadbalancing":
				cur["loadbalancing"] = m[2]
			case "operational state":
				cur["oper_state"] = m[2]
			}
		}
	}
	return ParseVSANs(rows)
}

var licRe = regexp.MustCompile(`(?i)^\s*([A-Z][A-Z0-9_]+)\s+(Yes|No)\s+(\S+)\s+(Unused|In use|Grace\S*|Eval\S*|Warning\S*)\s*(\S*)`)

// smartHeadRe is an entitlement heading of the Smart Licensing "show license
// usage" text: "MDS 9700 48-port 32G (MDS_32G_PORT_ACTIVATION_PKG):".
var smartHeadRe = regexp.MustCompile(`^\S.*\(([A-Za-z0-9_.-]+)\):\s*$`)

// smartLineRe is one "  Key: value" line under such a heading.
var smartLineRe = regexp.MustCompile(`^\s+([A-Za-z][A-Za-z ]*?):\s*(.*?)\s*$`)

// parseSmartLicensesText reads the Smart Licensing layout: one heading per
// entitlement, then indented Count:, Status:, Feature Name: lines. The
// "License Authorization:" block has no (TAG) heading and is skipped.
func parseSmartLicensesText(text string) []any {
	var rows []any
	var cur map[string]any
	for _, ln := range textLines(text) {
		if m := smartHeadRe.FindStringSubmatch(ln); m != nil {
			cur = map[string]any{"entitlement_tag": m[1]}
			rows = append(rows, cur)
			continue
		}
		if strings.TrimSpace(ln) != "" && !strings.HasPrefix(ln, " ") && !strings.HasPrefix(ln, "\t") {
			cur = nil // another top-level block (License Authorization:)
			continue
		}
		if m := smartLineRe.FindStringSubmatch(ln); m != nil && cur != nil {
			switch strings.ToLower(m[1]) {
			case "count":
				cur["count"] = m[2]
			case "status":
				cur["status"] = m[2]
			case "feature name":
				cur["feature_name"] = m[2]
			}
		}
	}
	return rows
}

// parseLicensesText reads the printed "show license usage" table
// (Feature, Ins, Lic Count, Status, Expiry Date, Comments), or the Smart
// Licensing layout (parseSmartLicensesText).
func parseLicensesText(text string) []License {
	rows := parseSmartLicensesText(text)
	for _, ln := range textLines(text) {
		if m := licRe.FindStringSubmatch(ln); m != nil {
			cnt := m[3]
			if _, err := strconv.Atoi(cnt); err != nil {
				cnt = "0"
			}
			rows = append(rows, map[string]any{"feature_name": m[1], "install_status": m[2], "lic_count": cnt, "status": m[4], "expiry": m[5]})
		}
	}
	return ParseLicenses(rows)
}

// parseEnvironmentText reads the printed "show environment": Fan, Temperature
// and Power Supply tables, told apart by their section heading.
func parseEnvironmentText(text string) (fans, power []EnvItem, temps []Temp) {
	var rows []any
	sec := ""
	for _, ln := range textLines(text) {
		t := strings.TrimSpace(ln)
		lt := strings.ToLower(t)
		switch {
		case t == "":
			continue
		case strings.HasPrefix(lt, "fan") && strings.HasSuffix(lt, ":"):
			sec = "fan"
			continue
		case strings.HasPrefix(lt, "temperature") && strings.HasSuffix(lt, ":"):
			sec = "temp"
			continue
		case strings.HasPrefix(lt, "power supply") && strings.HasSuffix(lt, ":") || lt == "power supply:":
			sec = "ps"
			continue
		case strings.HasSuffix(lt, ":") && !strings.Contains(lt, " "):
			sec = ""
			continue
		case strings.HasPrefix(t, "---") || strings.HasPrefix(t, "(") || strings.HasPrefix(lt, "voltage"):
			continue
		}
		f := strings.Fields(t)
		if len(f) < 2 {
			continue
		}
		last := f[len(f)-1]
		switch sec {
		case "fan":
			if strings.EqualFold(f[0], "fan") && strings.EqualFold(last, "status") {
				continue
			}
			model := ""
			if len(f) > 2 && f[1] != "--" {
				model = f[1]
			}
			rows = append(rows, map[string]any{"fanname": f[0], "fanmodel": model, "fanstatus": last})
		case "ps":
			if _, err := strconv.Atoi(f[0]); err != nil {
				continue
			}
			model := ""
			if len(f) > 2 {
				model = f[1]
			}
			rows = append(rows, map[string]any{"psnum": f[0], "model": model, "status": last})
		case "temp":
			if len(f) < 6 {
				continue
			}
			if _, err := strconv.Atoi(f[0]); err != nil {
				continue
			}
			n := len(f)
			rows = append(rows, map[string]any{"mod": f[0], "sensor": strings.Join(f[1:n-4], " "),
				"major_thres": f[n-4], "minor_thres": f[n-3], "cur_temp": f[n-2], "alarm_status": last})
		}
	}
	return ParseEnvironment(rows)
}

var verTextRe = regexp.MustCompile(`(?i)(?:system|nxos|nx-os)\s*:?\s*version\s*:?\s*(\d+\.\d+\([\w.]+\)\S*)`)

// nxosVersionText reads "System version: 9.4(2a)" / "NXOS: version 8.4(2c)".
func nxosVersionText(text string) string {
	if m := verTextRe.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}
