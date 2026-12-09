package sim

import "strings"

// FaultMDSCiscoJSON: every switch answers JSON in the layouts Cisco and real
// NX-OS 9.4 answers use, where they differ from SANset's first assumptions
// (docs/mds.md "JSON keys per release"):
//
//   - show zoneset active: the zoneset and its zones are named "name" with
//     their VSAN in "vsan" (MDS NX-API reference, zoning: "show zone active"
//     rows are {name, vsan, TABLE_zone_member}); the first zone gets an
//     fcalias member whose alias holds the zone's first pWWN and an
//     interface member (fcalias_member_type / fcalias_wwn / fcalias_intf_fc,
//     Cisco mdssdk nxapikeys/fcaliaskeys.py): its fcalias_wwn is the switch WWN.
//   - show topology: the VSAN of each ROW_topology_vsan is "id" (reference, topology).
//   - show interface transceiver details: the port is "interface_sfp"
//     (real 9.4(3)/9.4(5) answers in NetApp Harvest's test data).
//   - show port-channel database: TABLE_port_channel_database /
//     ROW_port_channel_database{interface, TABLE_port_channel_member /
//     ROW_port_channel_member{port, state}} (reference, port-channel).
//   - show flogi database: carries total_no_of_flogi; switch 2's JSON loses
//     its last third of rows while the count stays right (a cut answer); its
//     printed table is whole.
//   - show environment: temperatures as 9.4 sends them (TABLE_temp_info /
//     ROW_temp_info{mod, sensor, major_thres, minor_thres, cur_temp,
//     alarm_status}), one sensor reading "--".
const FaultMDSCiscoJSON = "mds-cisco-json"

func init() { FaultModes = append(FaultModes, FaultMDSCiscoJSON) }

// MDSFLOGICutSwitch is the switch whose FLOGI JSON FaultMDSCiscoJSON cuts.
const MDSFLOGICutSwitch = 2

// mdsFaultCiscoJSON rewrites switch i's JSON answer to cmd for FaultMDSCiscoJSON.
func (e *Estate) mdsFaultCiscoJSON(i int, cmd string, body any) any {
	if !e.Fault(FaultMDSCiscoJSON) {
		return body
	}
	switch strings.TrimSpace(cmd) {
	case "show zoneset active":
		return e.ciscoZoneset(i, body)
	case "show topology":
		return renameKeys(body, map[string]string{"vsan_id": "id"})
	case "show interface transceiver details":
		return renameKeys(body, map[string]string{"interface": "interface_sfp"})
	case "show port-channel database":
		return renameKeys(body, map[string]string{"TABLE_port_channel": "TABLE_port_channel_database",
			"ROW_port_channel": "ROW_port_channel_database", "port_channel": "interface",
			"TABLE_member": "TABLE_port_channel_member", "ROW_member": "ROW_port_channel_member", "port_status": "state"})
	case "show flogi database":
		m, ok := body.(map[string]any)
		if !ok {
			return body
		}
		t, _ := m["TABLE_flogi_entry"].(map[string]any)
		rows, _ := t["ROW_flogi_entry"].([]any)
		out := map[string]any{"total_no_of_flogi": len(rows)}
		if i == MDSFLOGICutSwitch && len(rows) > 2 {
			rows = rows[:len(rows)*2/3]
		}
		out["TABLE_flogi_entry"] = map[string]any{"ROW_flogi_entry": rows}
		return out
	case "show environment":
		return ciscoEnvironment(body)
	}
	return body
}

// ciscoZoneset renames the zoneset keys to Cisco's and adds the fcalias member.
func (e *Estate) ciscoZoneset(i int, body any) any {
	out := renameKeys(body, map[string]string{"zoneset_name": "name", "zoneset_vsan_id": "vsan", "zone_name": "name", "zone_vsan_id": "vsan"})
	m, ok := out.(map[string]any)
	if !ok {
		return out
	}
	zs, _ := m["TABLE_zoneset"].(map[string]any)
	row, _ := zs["ROW_zoneset"].(map[string]any)
	zt, _ := row["TABLE_zone"].(map[string]any)
	zones, _ := zt["ROW_zone"].([]any)
	if len(zones) == 0 {
		return out
	}
	z, _ := zones[0].(map[string]any)
	mt, _ := z["TABLE_zone_member"].(map[string]any)
	members, _ := mt["ROW_zone_member"].([]any)
	if len(members) == 0 {
		return out
	}
	first, _ := members[0].(map[string]any)
	wwn, _ := first["wwn"].(string)
	alias := map[string]any{"type": "fcalias", "fcalias_name": "FA_SIM_ALIAS", "fcalias_vsan_id": row["vsan"],
		"TABLE_fcalias_member": map[string]any{"ROW_fcalias_member": []any{
			map[string]any{"fcalias_member_type": "pwwn", "fcalias_wwn": wwn},
			map[string]any{"fcalias_member_type": "interface", "fcalias_intf_fc": "fc1/1", "fcalias_wwn": e.SwitchWWN(i)},
		}}}
	mt["ROW_zone_member"] = append(append([]any{}, members...), alias)
	return out
}

// ciscoEnvironment answers temperatures in 9.4's keys, one sensor unreadable.
func ciscoEnvironment(body any) any {
	m, ok := body.(map[string]any)
	if !ok {
		return body
	}
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	out["TABLE_temp_info"] = map[string]any{"ROW_temp_info": []any{
		map[string]any{"mod": "1", "sensor": "Intake1  (s1)", "major_thres": "60", "minor_thres": "45", "cur_temp": "24", "alarm_status": "Ok"},
		map[string]any{"mod": "1", "sensor": "CPU      (s7)", "major_thres": "85", "minor_thres": "80", "cur_temp": "--", "alarm_status": "Ok"},
	}}
	for k := range m {
		if strings.Contains(strings.ToLower(k), "temp") && k != "TABLE_temp_info" {
			delete(out, k)
		}
	}
	return out
}

// renameKeys copies v with every map key in names renamed, at any depth.
func renameKeys(v any, names map[string]string) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			if n, ok := names[k]; ok {
				k = n
			}
			out[k] = renameKeys(x, names)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for n, x := range t {
			out[n] = renameKeys(x, names)
		}
		return out
	}
	return v
}
