package mds

// Printed forms of the health commands (cli_show_ascii). Some releases
// between NX-OS 8.4 and 9.4 have no JSON for a command ("Structured output
// unsupported"), break a joined call on it, or answer JSON with keys the
// parsers do not know; the printed tables are the same across releases.
// Each parser sets the same values as its JSON twin.

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func textLines(text string) []string {
	return strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
}

var (
	cpuStatesRe = regexp.MustCompile(`(?i)cpu\s+states\s*:\s*([\d.]+)%\s*user,\s*([\d.]+)%\s*kernel,\s*([\d.]+)%\s*idle`)
	memUsageRe  = regexp.MustCompile(`(?i)memory\s+usage\s*:\s*(\d+)K?\s*total,\s*(\d+)K?\s*used,\s*(\d+)K?\s*free`)
	memStatusRe = regexp.MustCompile(`(?i)current\s+memory\s+status\s*:\s*(\S+)`)
)

// parseResourcesText: "CPU states  :   3.12% user,   2.04% kernel,   94.84% idle",
// "Memory usage:   24402716K total,   7740024K used,   16662692K free",
// "Current memory status: OK".
func parseResourcesText(text string, h *Health, k *keySet) {
	body := map[string]any{}
	if m := cpuStatesRe.FindStringSubmatch(text); m != nil {
		body["cpu_state_user"], body["cpu_state_kernel"], body["cpu_state_idle"] = m[1], m[2], m[3]
	}
	if m := memUsageRe.FindStringSubmatch(text); m != nil {
		body["memory_usage_total"], body["memory_usage_used"], body["memory_usage_free"] = m[1], m[2], m[3]
	}
	if m := memStatusRe.FindStringSubmatch(text); m != nil {
		body["current_memory_status"] = m[1]
	}
	if len(body) == 0 {
		return
	}
	k.add("text")
	parseResources(body, h, &keySet{})
}

// parseFlashText: the df table, "/bootflash  3546848  856132  2510540  26  /dev/sda3"
// under a header naming the columns (1K-blocks, Used, Available, Use%).
func parseFlashText(text string, h *Health, k *keySet) {
	var head []string
	for _, ln := range textLines(text) {
		f := strings.Fields(ln)
		if len(f) < 4 {
			continue
		}
		if strings.Contains(strings.ToLower(ln), "1k-blocks") || strings.Contains(strings.ToLower(ln), "available") {
			head = f
			continue
		}
		if head == nil || !(strings.TrimRight(f[0], "/") == "/bootflash" || strings.TrimRight(f[len(f)-1], "/") == "/bootflash") {
			continue
		}
		row := map[string]any{}
		for i, c := range head {
			if i < len(f) {
				row[c] = f[i]
			}
		}
		row["mount"] = "bootflash"
		parseFlash(row, h, &keySet{})
		if _, ok := h.Values["bootflash_free_pct"]; ok {
			k.add("text")
			return
		}
	}
}

// parseCoresText: "VDC Module Instance Process-name PID Date(Year-Month-Day Time)"
// then one row per core; no rows means no core files.
func parseCoresText(text string, h *Health, k *keySet, now time.Time) {
	var rows []any
	inTable := false
	nameAt := 3 // VDC Module Instance Process-name ...
	for _, ln := range textLines(text) {
		f := strings.Fields(ln)
		if len(f) == 0 {
			continue
		}
		if strings.HasPrefix(f[0], "---") {
			inTable = true
			continue
		}
		if !inTable {
			// The header names the columns; MDS prints no VDC column on
			// some releases, so find Process-name rather than assume it.
			for i, c := range f {
				if strings.HasPrefix(strings.ToLower(c), "process") {
					nameAt = i
				}
			}
			continue
		}
		if len(f) < nameAt+3 {
			continue
		}
		rows = append(rows, map[string]any{"process_name": f[nameAt], "pid": f[nameAt+1], "date": strings.Join(f[nameAt+2:], " ")})
	}
	k.add("text")
	parseCores(map[string]any{"rows": rows}, h, &keySet{}, now)
}

// parseModuleText: the first table ("Mod Ports Module-Type Model Status")
// gives each module's status, the "Mod Sw Hw ..." table its software.
func parseModuleText(text string, h *Health, k *keySet) {
	var rows []any
	table := ""
	for _, ln := range textLines(text) {
		f := strings.Fields(ln)
		if len(f) == 0 {
			table = ""
			continue
		}
		if f[0] == "Mod" && len(f) > 1 {
			switch {
			case f[1] == "Ports":
				table = "status"
			case f[1] == "Sw":
				table = "sw"
			default:
				table = ""
			}
			continue
		}
		if strings.HasPrefix(f[0], "---") || table == "" {
			continue
		}
		if _, err := strconv.Atoi(f[0]); err != nil || len(f) < 2 {
			continue
		}
		switch table {
		case "status":
			st := f[len(f)-1]
			if st == "*" && len(f) > 2 {
				st = f[len(f)-2]
			}
			rows = append(rows, map[string]any{"modinf": f[0], "status": st})
		case "sw":
			rows = append(rows, map[string]any{"modwwn": f[0], "sw": f[1]})
		}
	}
	if len(rows) == 0 {
		return
	}
	k.add("text")
	parseModules(map[string]any{"rows": rows}, h, &keySet{})
}

var (
	uptimeRe   = regexp.MustCompile(`(?i)(?:kernel|system)\s+uptime\s+is\s+(\d+)\s+day\S*,\s*(\d+)\s+hour\S*,\s*(\d+)\s+minute\S*,\s*(\d+)\s+second`)
	resetAtRe  = regexp.MustCompile(`(?i)last\s+reset(?:\s+at\s+\d+\s+usecs\s+after)?\s+(.+?)\s*$`)
	resetWhyRe = regexp.MustCompile(`(?i)^\s*reason\s*:\s*(.+?)\s*$`)
)

// parseVersionText: "Kernel uptime is 392 day(s), 4 hour(s), 10 minute(s), 3 second(s)",
// "Last reset at 123456 usecs after Mon Nov  4 10:11:12 2025", "  Reason: Reset Requested by CLI command reload".
func parseVersionText(text string, h *Health, k *keySet, now time.Time) {
	body := map[string]any{}
	if m := uptimeRe.FindStringSubmatch(text); m != nil {
		body["kern_uptm_days"], body["kern_uptm_hrs"], body["kern_uptm_mins"], body["kern_uptm_secs"] = m[1], m[2], m[3], m[4]
	}
	afterReset := false
	for _, ln := range textLines(text) {
		if m := resetAtRe.FindStringSubmatch(ln); m != nil {
			body["rr_ctime"], afterReset = m[1], true
			continue
		}
		if m := resetWhyRe.FindStringSubmatch(ln); m != nil && afterReset {
			body["rr_reason"] = m[1]
			break
		}
	}
	if len(body) == 0 {
		return
	}
	k.add("text")
	parseUptime(body, h, &keySet{}, now)
}

var (
	creditPortRe = regexp.MustCompile(`\b(fc\d+/\d+(?:/\d+)?)\b`)
	creditTimeRe = regexp.MustCompile(`\d+\.\s+((?:Mon|Tue|Wed|Thu|Fri|Sat|Sun)\s+\w{3}\s+\d+\s+[\d:.]+\s+\d{4})`)
)

// parseCreditLossText: "Credit Loss Events: NO" (none), or a table of
// interface, event count and numbered timestamps ("1. Thu Dec  3 10:11:12 2026"),
// one per line under the interface. Events older than 7 days do not count.
func parseCreditLossText(text string, h *Health, k *keySet, now time.Time) {
	per := map[string]int{}
	n := 0
	port := ""
	for _, ln := range textLines(text) {
		if m := creditPortRe.FindStringSubmatch(ln); m != nil {
			port = m[1]
		}
		for _, t := range creditTimeRe.FindAllStringSubmatch(ln, -1) {
			if port == "" {
				continue
			}
			if at, ok := parseSwitchTime(t[1]); ok && now.Sub(at) > 7*24*time.Hour {
				continue
			}
			n++
			per[port]++
		}
	}
	k.add("text")
	h.Values["credit_loss_7d"] = float64(n)
	if n > 0 {
		ports := sortedKeys(per)
		sort.SliceStable(ports, func(i, j int) bool { return per[ports[i]] > per[ports[j]] })
		var parts []string
		for i, p := range ports {
			if i == 4 {
				parts = append(parts, fmt.Sprintf("+%d more", len(ports)-4))
				break
			}
			parts = append(parts, fmt.Sprintf("%s (%d)", p, per[p]))
		}
		h.Details["creditloss"] = strings.Join(parts, ", ")
	}
}

var (
	fcnsVSANLine = regexp.MustCompile(`(?i)^\s*VSAN\s+(\d+)\s*:`)
	fcnsRowLine  = regexp.MustCompile(`(?i)^\s*(0x[0-9a-f]+)\s+\S+\s+[0-9a-f]{2}(?::[0-9a-f]{2}){7}`)
)

// parseFCNSText reads the printed "show fcns database local": a "VSAN 10:"
// line, then one row per entry (FCID, type, pWWN, vendor, FC4 type).
func parseFCNSText(text string, k *keySet) map[int]int {
	out := map[int]int{}
	seen := map[string]bool{}
	vs := 0
	for _, ln := range textLines(text) {
		if m := fcnsVSANLine.FindStringSubmatch(ln); m != nil {
			vs, _ = strconv.Atoi(m[1])
			continue
		}
		m := fcnsRowLine.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		k.add("text")
		id := strconv.Itoa(vs) + "/" + strings.ToLower(m[1])
		if !seen[id] {
			seen[id] = true
			out[vs]++
		}
	}
	return out
}
