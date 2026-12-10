package sim

import "strings"

// FaultMDSOddKeys: switch 3 answers the inventory commands' JSON with row keys
// another release could use: FLOGI rows with pwwn/nwwn/intf/fc_id, the
// zoneset, device-alias, port-channel, topology, vsan, inventory, licence,
// environment and version rows with their keys in upper case (ZONE_NAME,
// DEV_ALIAS_NAME, VSAN_ID ...). The tables' own TABLE_/ROW_ names stay.
// SANset must read the same logins, zones, aliases, port-channels, ISLs,
// VSANs and hardware as without the fault (the printed form is unchanged,
// so a read that fell back to text would also pass: look for "read as
// printed text" in the log of a run).
const FaultMDSOddKeys = "mds-odd-keys"

func init() { FaultModes = append(FaultModes, FaultMDSOddKeys) }

var oddKeyCmds = map[string]bool{
	"show flogi database": true, "show zoneset active": true, "show device-alias database": true,
	"show port-channel database": true, "show topology": true, "show vsan": true, "show inventory": true,
	"show license usage": true, "show environment": true, "show version": true,
}

var oddFLOGIKeys = map[string]string{"port_name": "pwwn", "node_name": "nwwn", "interface": "intf", "fcid": "fc_id", "vsan": "vsan_id"}

// mdsOddKeys renames the row keys of switch i's answer to cmd under FaultMDSOddKeys.
func (e *Estate) mdsOddKeys(i int, cmd string, body any) any {
	cmd = strings.TrimSpace(cmd)
	if i != 3 || !oddKeyCmds[cmd] || !e.Fault(FaultMDSOddKeys) {
		return body
	}
	return oddRename(body, cmd == "show flogi database")
}

func oddRename(v any, flogi bool) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			nk := k
			switch {
			case strings.HasPrefix(k, "TABLE_") || strings.HasPrefix(k, "ROW_"):
			case flogi && oddFLOGIKeys[k] != "":
				nk = oddFLOGIKeys[k]
			case !flogi:
				nk = strings.ToUpper(k)
			}
			out[nk] = oddRename(x, flogi)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for j, x := range t {
			out[j] = oddRename(x, flogi)
		}
		return out
	}
	return v
}
