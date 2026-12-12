package mds

import (
	"regexp"
	"strings"
)

// ParseInterfacesText reads the printed "show interface" (cli_show_ascii),
// for a release whose JSON for it is refused or in a layout ParseInterfaces
// does not know. Per port, on every NX-OS release from 8.2 to 9.4:
//
//	fc1/1 is up
//	    Port WWN is 20:01:00:3a:9c:00:00:01
//	    Port mode is F, FCID is 0x010000
//	    Port vsan is 10
//	    Operating Speed is 16 Gbps
//	    5 minutes input rate 8000 bits/sec,1000 bytes/sec, 5 frames/sec
//	    5 minutes output rate ...
//	      1000 frames input,2000000 bytes
//	        1 discards,3 errors
//	        3 invalid CRC/FCS,0 unknown class
//	        0 too long,0 too short
//	      900 frames output,1800000 bytes
//	        2 discards,0 errors
//	      0 input OLS,0 LRR,0 NOS,0 loop inits
//	      0 output OLS,...
//	      32 receive B2B credit remaining
//
// The fields get the names the JSON path reads (rx_bytes, rx_rate_bytes_ps,
// oper_mode, port_vsan, port_wwn ...), so Counters and Port work the same.
func ParseInterfacesText(text string) map[string]*Iface {
	return ParseInterfaces(ifaceTextRows(text))
}

var (
	ifHeadRe  = regexp.MustCompile(`(?i)^(\S+(?:\s\d[\d/]*)?)\s+is\s+(\S+?)(?:\s*\((.*)\))?\s*$`)
	ifRateRe  = regexp.MustCompile(`(?i)^(\d+\s*\w+)\s+(input|output)\s+rate\s+(\d+)\s*bits/sec\s*,\s*(\d+)\s*bytes/sec(?:\s*,\s*(\d+)\s*frames/sec)?`)
	ifCountRe = regexp.MustCompile(`^(\d+)\s+(.+)$`)
	ifWWNRe   = regexp.MustCompile(`(?i)^port\s+wwn\s+is\s+(\S+)`)
	ifModeRe  = regexp.MustCompile(`(?i)^port\s+mode\s+is\s+([^,\s]+)`)
	ifFCIDRe  = regexp.MustCompile(`(?i)\bfcid\s+is\s+(0x[0-9a-f]+)`)
	ifVSANRe  = regexp.MustCompile(`(?i)^port\s+vsan\s+is\s+(\d+)`)
	ifSpeedRe = regexp.MustCompile(`(?i)^(operating\s+)?speed\s+is\s+(.+?)\s*$`)
)

// ifaceTextRow: the counter labels of "show interface" and their JSON key;
// dir is "rx_" or "tx_" from the block the line is in ("" when the label
// says it).
func ifaceTextKey(label, dir string) string {
	l := strings.ToLower(strings.Join(strings.Fields(label), " "))
	switch {
	case l == "frames input":
		return "rx_frames"
	case l == "frames output":
		return "tx_frames"
	case l == "bytes":
		return dir + "bytes"
	case l == "discards":
		return dir + "discard_frames"
	case l == "errors":
		return dir + "error_frames"
	case l == "invalid crc/fcs" || l == "invalid crc":
		return "rx_invalid_crc"
	case l == "unknown class":
		return "rx_unknown_class"
	case l == "too long":
		return "rx_too_long"
	case l == "too short":
		return "rx_too_short"
	case strings.HasPrefix(l, "input "):
		return "rx_" + snake(strings.TrimPrefix(l, "input "))
	case strings.HasPrefix(l, "output "):
		return "tx_" + snake(strings.TrimPrefix(l, "output "))
	case strings.Contains(l, "percent"):
		return "" // "Percentage Tx credits not available for last 1s/1m/1h/72h"
	case strings.Contains(l, "txwait"):
		return "tx_wait_cnt" // 9.x: "N 2.5us TxWait due to lack of transmit credits"
	case strings.Contains(l, "rxwait"):
		return "rx_wait_cnt"
	case strings.HasPrefix(l, "transmit b2b credit"):
		return "tx_b2b_credit_" + snake(strings.TrimPrefix(l, "transmit b2b credit"))
	case strings.HasPrefix(l, "receive b2b credit"):
		return "rx_b2b_credit_" + snake(strings.TrimPrefix(l, "receive b2b credit"))
	case dir != "" && (l == "ols" || l == "lrr" || l == "nos" || l == "loop inits"):
		return dir + snake(l)
	}
	return snake(l)
}

func snake(s string) string {
	var b strings.Builder
	us := false
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			us = false
		} else if !us && b.Len() > 0 {
			b.WriteByte('_')
			us = true
		}
	}
	return strings.TrimSuffix(b.String(), "_")
}

// ifaceTextRows turns the printed table into one JSON-like row per FC port.
func ifaceTextRows(text string) []any {
	var rows []any
	var row map[string]any
	dir := ""                      // "rx_" / "tx_": the counter block the line is in
	rateWin := map[string]string{} // per direction: the window the kept rate is for
	operSpeed := false             // "Operating Speed" read: a plain "Speed is" does not replace it
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			row = nil
			m := ifHeadRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			name := NormIface(m[1])
			if !ifaceKeyRe.MatchString(name) {
				continue // mgmt0, sup-fc0, Ethernet ...: not an FC port
			}
			row = map[string]any{"interface": name, "state": strings.ToLower(m[2])}
			if m[3] != "" {
				row["port_down_reason"] = m[3]
			}
			rows = append(rows, row)
			dir, rateWin, operSpeed = "", map[string]string{}, false
			continue
		}
		if row == nil {
			continue
		}
		t := strings.TrimSpace(line)
		if m := ifWWNRe.FindStringSubmatch(t); m != nil {
			row["port_wwn"] = m[1]
			continue
		}
		if m := ifModeRe.FindStringSubmatch(t); m != nil {
			row["oper_mode"] = m[1]
			if f := ifFCIDRe.FindStringSubmatch(t); f != nil {
				row["fcid"] = f[1]
			}
			continue
		}
		if m := ifVSANRe.FindStringSubmatch(t); m != nil {
			row["port_vsan"] = m[1]
			continue
		}
		if m := trunkTextRe.FindStringSubmatch(t); m != nil {
			if k := trunkTextKey(m[1]); k != "" {
				row[k] = m[2]
			}
			continue
		}
		if m := ifSpeedRe.FindStringSubmatch(t); m != nil {
			if m[1] != "" || !operSpeed {
				row["oper_speed"] = m[2]
				operSpeed = operSpeed || m[1] != ""
			}
			continue
		}
		if m := ifRateRe.FindStringSubmatch(t); m != nil {
			// Several windows when load-interval counters are set: the
			// 5-minute one (the collector's interval), else the first.
			win := strings.ToLower(strings.Join(strings.Fields(m[1]), " "))
			d := "rx_"
			if strings.EqualFold(m[2], "output") {
				d = "tx_"
			}
			if old, had := rateWin[d]; had && (strings.HasPrefix(old, "5 min") || !strings.HasPrefix(win, "5 min")) {
				continue
			}
			rateWin[d] = win
			row[d+"rate_bits_ps"], row[d+"rate_bytes_ps"] = m[3], m[4]
			if m[5] != "" {
				row[d+"rate_frames_ps"] = m[5]
			}
			continue
		}
		low := strings.ToLower(t)
		switch {
		case strings.Contains(low, "frames input") || strings.Contains(low, "input ols"):
			dir = "rx_"
		case strings.Contains(low, "frames output") || strings.Contains(low, "output ols"):
			dir = "tx_"
		}
		for _, part := range strings.Split(t, ",") {
			m := ifCountRe.FindStringSubmatch(strings.TrimSpace(part))
			if m == nil {
				continue
			}
			if k := ifaceTextKey(m[2], dir); k != "" {
				if _, had := row[k]; !had {
					row[k] = m[1]
				}
			}
		}
	}
	return rows
}
