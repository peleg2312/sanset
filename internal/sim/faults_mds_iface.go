package sim

import (
	"fmt"
	"strings"
)

// FaultMDSIfaceKeys: switch 1 (mds-a02 at small scale) answers "show
// interface" JSON with its rows' name under "interface_name" instead of
// "interface", printed upper case with leading zeros ("FC01/01") and the
// port-channels with a space ("port-channel 1"), as a release may.
// SANset must read the same ports and counters as without the fault.
const FaultMDSIfaceKeys = "mds-iface-keys"

// FaultMDSIfaceText: switch 2 (mds-b01 at small scale) refuses "show
// interface" as JSON (501 "Structured output unsupported"); its printed
// form answers. SANset must read the ports and counters from the text and
// keep doing so for a day (probe line "text mode").
const FaultMDSIfaceText = "mds-iface-text"

func init() { FaultModes = append(FaultModes, FaultMDSIfaceKeys, FaultMDSIfaceText) }

// mdsIfaceKeys rewrites switch i's "show interface" JSON for FaultMDSIfaceKeys.
func (e *Estate) mdsIfaceKeys(i int, cmd string, body any) any {
	if i != 1 || cmd != "show interface" || !e.Fault(FaultMDSIfaceKeys) {
		return body
	}
	rows, _ := dig(body, "TABLE_interface", "ROW_interface").([]any)
	for _, x := range rows {
		row, _ := x.(map[string]any)
		name, _ := row["interface"].(string)
		if name == "" {
			continue
		}
		delete(row, "interface")
		if n, ok := strings.CutPrefix(name, "port-channel"); ok {
			row["interface_name"] = "port-channel " + n
			continue
		}
		var slot, port int
		if _, err := fmt.Sscanf(name, "fc%d/%d", &slot, &port); err == nil {
			name = fmt.Sprintf("FC%02d/%02d", slot, port)
		}
		row["interface_name"] = name
	}
	return body
}

// mdsIfaceNoJSON: switch i's 501 answer to cmd under FaultMDSIfaceText, or nil.
func (e *Estate) mdsIfaceNoJSON(i int, cmd string) map[string]any {
	if i != 2 || cmd != "show interface" || !e.Fault(FaultMDSIfaceText) {
		return nil
	}
	return map[string]any{"code": "501", "msg": "Structured output unsupported", "input": cmd, "body": ""}
}

// mdsIfaceText prints "show interface" the way NX-OS does (cli_show_ascii),
// from its JSON rows. Every release prints it.
func mdsIfaceText(cmd string, body any) (string, bool) {
	if cmd != "show interface" {
		return "", false
	}
	rows, _ := dig(body, "TABLE_interface", "ROW_interface").([]any)
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	for _, x := range rows {
		r, _ := x.(map[string]any)
		name := sv(r, "interface")
		if n, ok := strings.CutPrefix(name, "port-channel"); ok {
			name = "port-channel " + n
		}
		p("%s is %s\r\n", name, sv(r, "state"))
		p("    Port WWN is %s\r\n", sv(r, "port_wwn"))
		p("    Port mode is %s, FCID is 0x%06x\r\n", sv(r, "oper_mode"), 0x010000)
		p("    Port vsan is %s\r\n", sv(r, "port_vsan"))
		p("    Admin Speed is auto max 32 Gbps\r\n")
		p("    Operating Speed is %s\r\n", sv(r, "oper_speed"))
		rx, tx := sv(r, "rx_rate_bytes_ps"), sv(r, "tx_rate_bytes_ps")
		p("    5 minutes input rate %s bits/sec,%s bytes/sec,0 frames/sec\r\n", bits(rx), rx)
		p("    5 minutes output rate %s bits/sec,%s bytes/sec,0 frames/sec\r\n", bits(tx), tx)
		p("      %s frames input,%s bytes\r\n", sv(r, "rx_frames"), sv(r, "rx_bytes"))
		p("        %s discards,%s errors\r\n", sv(r, "rx_discard_frames"), sv(r, "rx_error_frames"))
		p("        %s invalid CRC/FCS,0 unknown class\r\n", sv(r, "rx_invalid_crc"))
		p("        0 too long,0 too short\r\n")
		p("      %s frames output,%s bytes\r\n", sv(r, "tx_frames"), sv(r, "tx_bytes"))
		p("        %s discards,%s errors\r\n", sv(r, "tx_discard_frames"), sv(r, "tx_error_frames"))
		p("      0 input OLS,0 LRR,0 NOS,0 loop inits\r\n")
		p("      0 output OLS,0 LRR, 0 NOS, 0 loop inits\r\n\r\n")
	}
	return b.String(), true
}

func bits(bytes string) string {
	var n int64
	fmt.Sscan(bytes, &n)
	return fmt.Sprint(n * 8)
}
