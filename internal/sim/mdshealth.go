package sim

import (
	"fmt"
	"time"
)

// mdsHealth answers the switch health commands (docs/switch-health.md) in
// the layouts the parsers assume. Switch 0 has a recent fcdomain core file,
// switch 1 a zone change session left open in its VSAN; the rest are clean.
func mdsHealth(i int, cmd string, vsan int, ports []swPort, now int64) (any, bool) {
	t := time.Unix(now, 0).UTC()
	switch cmd {
	case "show system resources":
		idle := 78 + 15*noise(fmt.Sprint(i, "cpu"), now/3600)
		return map[string]any{"load_avg_1min": "0.40", "cpu_state_user": fmt.Sprintf("%.2f", (100-idle)*0.7),
			"cpu_state_kernel": fmt.Sprintf("%.2f", (100-idle)*0.3), "cpu_state_idle": fmt.Sprintf("%.2f", idle),
			"memory_usage_total": "16331300", "memory_usage_used": fmt.Sprint(8000000 + int(2e6*noise(fmt.Sprint(i, "mem"), 0))),
			"memory_usage_free": "6000000", "current_memory_status": "OK"}, true
	case "show system internal flash":
		used := 1200000 + int(1.5e6*noise(fmt.Sprint(i, "flash"), 0))
		return map[string]any{"TABLE_flash": map[string]any{"ROW_flash": []any{
			map[string]any{"Filesystem": "none", "1K-blocks": "409600", "Used": "50000", "Available": "359600", "Use%": "13%", "Mounted-on": "/dev/shm"},
			map[string]any{"Filesystem": "/dev/sda4", "1K-blocks": "3905600", "Used": fmt.Sprint(used), "Available": fmt.Sprint(3905600 - used),
				"Use%": fmt.Sprintf("%d%%", used*100/3905600), "Mounted-on": "/bootflash"},
		}}}, true
	case "show cores":
		if i != 0 {
			return nil, true // no core files: an empty body
		}
		return map[string]any{"TABLE_cores": map[string]any{"ROW_cores": map[string]any{"module": "1", "instance": "1",
			"process_name": "fcdomain", "pid": "4521", "date": t.Add(-50 * time.Hour).Format("2006-01-02 15:04:05")}}}, true
	case "show cfs lock":
		return nil, true
	case "show zone status":
		session := "none"
		if i == 1 {
			session = "cli [netops1]"
		}
		return map[string]any{"TABLE_zone_status": map[string]any{"ROW_zone_status": map[string]any{"vsan_id": fmt.Sprint(vsan),
			"default_zone": "deny", "distribute": "full", "mode": "enhanced", "merge_control": "allow", "session": session,
			"smart_zoning": "enabled"}}}, true // smart zoning on, as at the site (docs/simulation.md)
	case "show fcns database local":
		var rows []any
		for n, p := range ports {
			if p.wwpn != "" && p.up {
				rows = append(rows, map[string]any{"fcid": fmt.Sprintf("0x%02x%04x", i+1, n), "type": "N", "pwwn": p.wwpn})
			}
		}
		return map[string]any{"TABLE_fcns_vsan": map[string]any{"ROW_fcns_vsan": map[string]any{"vsan_id": fmt.Sprint(vsan),
			"TABLE_fcns_database": map[string]any{"ROW_fcns_database": rows}}}}, true
	case "show module":
		return map[string]any{
			"TABLE_modinfo": map[string]any{"ROW_modinfo": []any{
				map[string]any{"modinf": "1", "ports": "48", "model": "DS-X9648-1536K9", "status": "ok"},
				map[string]any{"modinf": "5", "ports": "0", "model": "DS-X97-SF4-K9", "status": "active *"},
				map[string]any{"modinf": "6", "ports": "0", "model": "DS-X97-SF4-K9", "status": "ha-standby"}}},
			"TABLE_modwwninfo": map[string]any{"ROW_modwwninfo": []any{
				map[string]any{"modwwn": "1", "sw": "9.4(1)", "hw": "1.1"},
				map[string]any{"modwwn": "5", "sw": "9.4(1)", "hw": "1.0"},
				map[string]any{"modwwn": "6", "sw": "9.4(1)", "hw": "1.0"}}},
		}, true
	case "show process creditmon credit-loss-events":
		return nil, true
	}
	return nil, false
}
