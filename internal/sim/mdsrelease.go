package sim

// How the NX-OS releases at the site (8.4 to 9.4) differ in NX-API, as far
// as SANset's reads go. Estate.MDSReleases turns it on:
//
//	9.2  JSON in the layouts the parsers were written for (the default).
//	9.4  zoneset, transceiver details and cfs lock answer JSON whose keys the
//	     parsers do not know (site probe 2026-12-09: 0 zones, no optics);
//	     zone status adds "single-session": "unsupported"; creditmon has no
//	     JSON and ends a joined call.
//	     flogi database and fcns database local are too large for one
//	     JSON reply (501), and chunk mode fails on them (site 2026-12-09:
//	     "show flogi database" chunk 50).
//	8.2  as 8.4, and no JSON for "show interface counters detailed" and
//	     "show flogi database"; analytics answers print a line before
//	     their JSON (site 2026-12-09: "invalid character 'T'").
//	8.4  no JSON ("Structured output unsupported", code 501) for transceiver
//	     details, zone status, cfs lock, cores, module and creditmon;
//	     creditmon ends a joined call.
//
// Every release prints every command as text (cli_show_ascii): mdsText.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

func (e *Estate) mdsRelease(i int) string {
	switch e.MDSReleases {
	case "":
		return "9.2"
	case "mixed":
		return []string{"9.4", "8.4", "9.2", "8.2"}[i%4]
	}
	return e.MDSReleases
}

const creditmonCmd = "show process creditmon credit-loss-events"

// mdsReleaseAnswer: how switch i's release answers a JSON (cli_show) ask for
// cmd, when it differs from the default. handled false: answer body as is.
// A nil out with handled true ends the joined call here.
func (e *Estate) mdsReleaseAnswer(i int, cmd string, body any, joined, chunked bool) (out map[string]any, handled bool) {
	cmd = strings.TrimSpace(cmd)
	rel := e.mdsRelease(i)
	noJSON := func() map[string]any {
		return map[string]any{"code": "501", "msg": "Structured output unsupported", "input": cmd, "body": ""}
	}
	ok := func(b any) map[string]any {
		if b == nil {
			b = ""
		}
		return map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": b}
	}
	if cmd == "show version" && (rel == "8.2" || rel == "8.4") {
		return ok(sysVerKeys(body)), true
	}
	switch rel {
	case "9.4":
		switch cmd {
		case creditmonCmd:
			if joined {
				return nil, true
			}
			return noJSON(), true
		case "show zoneset active", "show interface transceiver details", "show cfs lock":
			return ok(rekey(body)), true
		case "show zone status":
			return ok(addKey(body, "single-session", "unsupported")), true
		case "show flogi database", "show fcns database local":
			if !chunked {
				return map[string]any{"code": "501", "msg": "JSON not supported due to large amount of output", "input": cmd, "body": ""}, true
			}
		}
	case "8.2", "8.4":
		if rel == "8.2" && (cmd == "show interface counters detailed" || cmd == "show flogi database") {
			return noJSON(), true
		}
		switch cmd {
		case creditmonCmd:
			if joined {
				return nil, true
			}
			return noJSON(), true
		case "show interface transceiver details", "show zone status", "show cfs lock", "show cores", "show module":
			return noJSON(), true
		}
	}
	return nil, false
}

// rekey renames every key, so the parsers find none of theirs.
func rekey(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			r := []rune(k)
			for a, b := 0, len(r)-1; a < b; a, b = a+1, b-1 {
				r[a], r[b] = r[b], r[a]
			}
			out["nx_"+string(r)] = rekey(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for n, x := range t {
			out[n] = rekey(x)
		}
		return out
	}
	return v
}

// addKey sets key on every row that carries a VSAN.
func addKey(v any, key, val string) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t)+1)
		for k, x := range t {
			out[k] = addKey(x, key, val)
		}
		if _, ok := t["vsan_id"]; ok {
			out[key] = val
		}
		return out
	case []any:
		out := make([]any, len(t))
		for n, x := range t {
			out[n] = addKey(x, key, val)
		}
		return out
	}
	return v
}

// rows collects the objects of a NX-API body that carry key, in order.
func rows(v any, key string) []map[string]any {
	var out []map[string]any
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if _, ok := t[key]; ok {
				out = append(out, t)
			}
			ks := make([]string, 0, len(t))
			for k := range t {
				ks = append(ks, k)
			}
			sort.Strings(ks)
			for _, k := range ks {
				walk(t[k])
			}
		case []any:
			for _, x := range t {
				walk(x)
			}
		}
	}
	walk(v)
	return out
}

func sv(m map[string]any, k string) string {
	if v, ok := m[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

// mdsText prints a command the way NX-OS does (cli_show_ascii), from the
// JSON body this simulator answers for it. ok false: no printed form here.
func (e *Estate) mdsText(i int, cmd string, body any) (string, bool) {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	switch cmd {
	case "show zoneset active":
		for _, zs := range rows(body, "zoneset_name") {
			p("zoneset name %s vsan %s\n", sv(zs, "zoneset_name"), sv(zs, "zoneset_vsan_id"))
			for _, z := range rows(zs, "zone_name") {
				p("  zone name %s vsan %s\n", sv(z, "zone_name"), sv(z, "zone_vsan_id"))
				for _, m := range rows(z, "type") {
					switch sv(m, "type") {
					case "pwwn":
						if a := sv(m, "dev_alias"); a != "" {
							p("    pwwn %s [%s]\n", sv(m, "wwn"), a)
						} else {
							p("    pwwn %s\n", sv(m, "wwn"))
						}
					case "device-alias":
						p("    device-alias %s\n", sv(m, "dev_alias"))
					case "interface":
						if pc := sv(m, "intf_port_ch"); pc != "" {
							p("    interface %s swwn %s\n", pc, sv(m, "wwn"))
							continue
						}
						if d := sv(m, "domain_id"); d != "" {
							p("    interface %s domain-id %s\n", sv(m, "intf_fc"), d)
							continue
						}
						p("    interface %s swwn %s\n", sv(m, "intf_fc"), sv(m, "wwn"))
					}
				}
				p("\n")
			}
		}
	case "show interface transceiver details":
		for _, r := range rows(body, "interface") {
			name := sv(r, "interface")
			if !strings.Contains(sv(r, "sfp"), "is present") {
				p("%s sfp is not present\n\n", name)
				continue
			}
			d := map[string]any{}
			if ds := rows(r, "rx_pwr"); len(ds) > 0 {
				d = ds[0]
			}
			p("%s sfp is present\n    Name is CISCO-FINISAR\n    Manufacturer's part number is %s\n", name, sv(r, "partnum"))
			p("  ----------------------------------------------------------------------------\n")
			p("                Current              Alarms                  Warnings\n")
			p("                Measurement     High        Low         High          Low\n")
			p("  ----------------------------------------------------------------------------\n")
			p("  Temperature   %s C        75.00 C     -5.00 C     70.00 C        0.00 C\n", sv(d, "temperature"))
			p("  Voltage        %s V         3.63 V      2.97 V      3.46 V        3.13 V\n", sv(d, "voltage"))
			p("  Current        %s mA       11.80 mA     4.00 mA    10.80 mA       5.00 mA\n", sv(d, "current"))
			p("  Tx Power      %s dBm       1.70 dBm  %s dBm   %s dBm     %s dBm\n", sv(d, "tx_pwr"), sv(d, "tx_pwr_alrm_lo"), sv(d, "tx_pwr_warn_hi"), sv(d, "tx_pwr_warn_lo"))
			p("  Rx Power      %s dBm       3.00 dBm  %s dBm    %s dBm    %s dBm\n", sv(d, "rx_pwr"), sv(d, "rx_pwr_alrm_lo"), sv(d, "rx_pwr_warn_hi"), sv(d, "rx_pwr_warn_lo"))
			p("  ----------------------------------------------------------------------------\n\n")
		}
	case "show zone status":
		for _, r := range rows(body, "vsan_id") {
			p("VSAN: %s default-zone: %s distribute: %s Interop: default\n", sv(r, "vsan_id"), sv(r, "default_zone"), sv(r, "distribute"))
			p("    mode: %s merge-control: %s\n    session: %s\n", sv(r, "mode"), sv(r, "merge_control"), sv(r, "session"))
			p("    hard-zoning: enabled broadcast: unsupported\n    smart-zoning: disabled\n")
			p("Pending (Session) DB size:\n    Full DB Copy size: 0 bytes\n    Active DB Copy size: n/a\n\n")
		}
	case "show flogi database":
		p("--------------------------------------------------------------------------------\n")
		p("INTERFACE        VSAN    FCID           PORT NAME               NODE NAME\n")
		p("--------------------------------------------------------------------------------\n")
		for _, r := range rows(body, "port_name") {
			p("%-16s %-7s %-14s %s %s\n", sv(r, "interface"), sv(r, "vsan"), sv(r, "fcid"), sv(r, "port_name"), sv(r, "node_name"))
		}
		p("\nTotal number of flogi = %d.\n", len(rows(body, "port_name")))
	case "show fcns database local":
		for _, v := range rows(body, "vsan_id") {
			p("\nVSAN %s:\n", sv(v, "vsan_id"))
			p("--------------------------------------------------------------------------\n")
			p("FCID        TYPE  PWWN                    (VENDOR)        FC4-TYPE:FEATURE\n")
			p("--------------------------------------------------------------------------\n")
			for _, r := range rows(v, "fcid") {
				p("%-11s %-5s %s              scsi-fcp:init\n", sv(r, "fcid"), sv(r, "type"), sv(r, "pwwn"))
			}
		}
	case "show cfs lock":
		// No lock held: NX-OS prints nothing.
	case creditmonCmd:
		p("        Credit Loss Events: NO\n")
	case "show cores":
		p("VDC  Module  Instance  Process-name     PID       Date(Year-Month-Day Time)\n")
		p("---  ------  --------  ---------------  --------  -------------------------\n")
		for _, r := range rows(body, "process_name") {
			p("1    %-6s  %-8s  %-15s  %-8s  %s\n", sv(r, "module"), sv(r, "instance"), sv(r, "process_name"), sv(r, "pid"), sv(r, "date"))
		}
	case "show module":
		p("Mod  Ports  Module-Type                         Model              Status\n")
		p("---  -----  ----------------------------------- ------------------ ----------\n")
		for _, r := range rows(body, "modinf") {
			p("%-4s %-6s %-35s %-18s %s\n", sv(r, "modinf"), sv(r, "ports"), "Module", sv(r, "model"), sv(r, "status"))
		}
		p("\nMod  Sw           Hw     World-Wide-Name(s) (WWN)\n")
		p("---  -----------  ------ --------------------------------------------------\n")
		for _, r := range rows(body, "modwwn") {
			p("%-4s %-12s %-6s --\n", sv(r, "modwwn"), sv(r, "sw"), sv(r, "hw"))
		}
	case "show version":
		m, _ := body.(map[string]any)
		p("Cisco Nexus Operating System (NX-OS) Software\n  NXOS: version %s\n\n", sv(m, "nxos_ver_str"))
		p("Kernel uptime is %s day(s), %s hour(s), %s minute(s), %s second(s)\n\n", sv(m, "kern_uptm_days"), sv(m, "kern_uptm_hrs"), sv(m, "kern_uptm_mins"), sv(m, "kern_uptm_secs"))
		p("Last reset at 562017 usecs after Tue Jun  2 10:11:12 2026\n\n  Reason: %s\n", sv(m, "rr_reason"))
	case "show system resources":
		m, _ := body.(map[string]any)
		p("Load average:   1 minute: %s\n", sv(m, "load_avg_1min"))
		p("CPU states  :   %s%% user,   %s%% kernel,   %s%% idle\n", sv(m, "cpu_state_user"), sv(m, "cpu_state_kernel"), sv(m, "cpu_state_idle"))
		p("Memory usage:   %sK total,   %sK used,   %sK free\n", sv(m, "memory_usage_total"), sv(m, "memory_usage_used"), sv(m, "memory_usage_free"))
		p("Current memory status: %s\n", sv(m, "current_memory_status"))
	case "show system internal flash":
		p("Mount-on                  1K-blocks      Used   Available   Use%%  Filesystem\n")
		for _, r := range rows(body, "Mounted-on") {
			p("%-24s %10s %9s %11s %5s  %s\n", sv(r, "Mounted-on"), sv(r, "1K-blocks"), sv(r, "Used"), sv(r, "Available"), strings.TrimSuffix(sv(r, "Use%"), "%"), sv(r, "Filesystem"))
		}
	case mds.DIRLCommand:
		b.WriteString(dirlText(body)) // faults_mds_link.go
	default:
		return "", false
	}
	return b.String(), true
}

// mdsChunkBreaks: chunk mode fails for this command on switch i.
func (e *Estate) mdsChunkBreaks(i int, cmd string) bool {
	return e.mdsRelease(i) == "9.4" && (cmd == "show flogi database" || cmd == "show fcns database local")
}

// mdsSlowJoined is how long a slow switch takes over a joined call.
var mdsSlowJoined = 3 * time.Second

// mdsSlow: switch i is slow (MDSSlow): every call of more than one command
// takes mdsSlowJoined before it answers.
func (e *Estate) mdsSlow(i int) bool {
	switch e.MDSSlow {
	case "all":
		return true
	case "some":
		return i%4 == 2
	}
	return false
}

// mdsAnalyticsText: how switch i's release prints an analytics answer.
func (e *Estate) mdsAnalyticsText(i int, text string) string {
	if e.mdsRelease(i) == "8.2" {
		return "Total number of rows returned by the query\n" + text
	}
	return text
}
