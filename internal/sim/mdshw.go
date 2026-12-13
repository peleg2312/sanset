package sim

import (
	"fmt"
	"time"
)

// ISL peers and switch hardware (docs/fabric-map.md) in the layouts the
// parsers assume.
//
// ISLs: the switches of one fabric and site form a ring; port-channel1
// goes to the next switch (arriving on its port-channel2) and port-channel2
// to the previous one. A fabric with one switch per site rings across sites.
// Planted: switch 2 has a failed fan, switch 3 a power supply that is off,
// and switch 4's SAN Analytics licence ends in 20 days.

// islRing is the ring switch i sits in (switch indexes, in order).
func (e *Estate) islRing(i int) []int {
	half := e.Scale.Switches / 2
	f, k := i/half, i%half
	var ring []int
	for j := 0; j < half; j++ {
		if j%2 == k%2 {
			ring = append(ring, f*half+j)
		}
	}
	if len(ring) < 2 { // one switch per site: ring the whole fabric
		ring = ring[:0]
		for j := 0; j < half; j++ {
			ring = append(ring, f*half+j)
		}
	}
	return ring
}

// islPeer: switch and port-channel at the far end of port-channel pc of switch i; ok false when none.
func (e *Estate) islPeer(i, pc int) (sw, farPC int, ok bool) {
	ring := e.islRing(i)
	ring = e.mdsISLRing(i, ring) // faults_mds_site.go
	if len(ring) < 2 {
		return 0, 0, false
	}
	at := 0
	for n, x := range ring {
		if x == i {
			at = n
		}
	}
	if pc == 1 {
		return ring[(at+1)%len(ring)], 2, true
	}
	return ring[(at+len(ring)-1)%len(ring)], 1, true
}

// SwitchIP is the management address the topology answer names for switch i.
func (e *Estate) SwitchIP(i int) string {
	_, f := e.SwitchName(i)
	b := 1
	if f == "B" {
		b = 2
	}
	return fmt.Sprintf("10.%d.%d.10", b, i+1)
}

// ISLPeerOf is exported for tests: the far switch name and port of switch i's port-channel pc.
func (e *Estate) ISLPeerOf(i, pc int) (string, string, bool) {
	sw, far, ok := e.islPeer(i, pc)
	if !ok {
		return "", "", false
	}
	n, _ := e.SwitchName(sw)
	return n, fmt.Sprintf("port-channel%d", far), true
}

// mdsTopology answers "show topology" (TABLE_topology_vsan/ROW_topology_vsan with
// vsan_id and TABLE_topology/ROW_topology rows). The ISLs trunk VSAN 1 and the fabric VSAN.
func (e *Estate) mdsTopology(i, vsan int) any {
	var vs []any
	for _, v := range []int{1, vsan} {
		var rows []any
		for pc := 1; pc <= islPortChannels; pc++ {
			sw, far, ok := e.islPeer(i, pc)
			if !ok {
				continue
			}
			name, _ := e.SwitchName(sw)
			rows = append(rows, map[string]any{"interface": fmt.Sprintf("port-channel%d", pc),
				"peer_domain": fmt.Sprintf("0x%02x(%d)", sw+1, sw+1), "peer_interface": fmt.Sprintf("port-channel%d", far),
				"peer_ip_address": e.SwitchIP(sw), "peer_switch_name": name})
		}
		if len(rows) > 0 {
			vs = append(vs, map[string]any{"vsan_id": fmt.Sprint(v), "TABLE_topology": map[string]any{"ROW_topology": rows}})
		}
	}
	return map[string]any{"TABLE_topology_vsan": map[string]any{"ROW_topology_vsan": vs}}
}

// mdsHardware answers show inventory, show environment, show license usage and show vsan.
func (e *Estate) mdsHardware(i int, cmd string, vsan int, now int64) (any, bool) {
	name, fabric := e.SwitchName(i)
	serial := fmt.Sprintf("JAE%02d%05X", 20+i%5, 0x1A2B3+i*977)
	switch cmd {
	case "show inventory":
		rows := []any{
			map[string]any{"name": "Chassis", "desc": "MDS 9706 (6 Slot) Chassis", "productid": "DS-C9706", "vendorid": "V02", "serialnum": serial},
			map[string]any{"name": "Slot 1", "desc": "4/8/16/32 Gbps Advanced FC Module", "productid": "DS-X9748-3072K9", "vendorid": "V01", "serialnum": fmt.Sprintf("JAE%02dL%04X", 21, i*31+1)},
			map[string]any{"name": "Slot 2", "desc": "4/8/16/32 Gbps Advanced FC Module", "productid": "DS-X9748-3072K9", "vendorid": "V01", "serialnum": fmt.Sprintf("JAE%02dL%04X", 21, i*31+2)},
			map[string]any{"name": "Slot 5", "desc": "Supervisor Module-4", "productid": "DS-X97-SF4-K9", "vendorid": "V01", "serialnum": fmt.Sprintf("JAE%02dS%04X", 22, i*31+5)},
			map[string]any{"name": "Slot 6", "desc": "Supervisor Module-4", "productid": "DS-X97-SF4-K9", "vendorid": "V01", "serialnum": fmt.Sprintf("JAE%02dS%04X", 22, i*31+6)},
		}
		for p := 1; p <= 4; p++ {
			rows = append(rows, map[string]any{"name": fmt.Sprintf("Power supply %d", p), "desc": "MDS 9700 3000W AC power supply", "productid": "DS-CAC97-3KW", "vendorid": "V01", "serialnum": fmt.Sprintf("DTM%02d%05X", 19, i*7+p)})
		}
		for f := 1; f <= 3; f++ {
			rows = append(rows, map[string]any{"name": fmt.Sprintf("Fan Module-%d", f), "desc": "MDS 9706 Fan Module", "productid": "DS-C9706-FAN", "vendorid": "V01", "serialnum": fmt.Sprintf("DCH%02d%05X", 18, i*5+f)})
		}
		rows = append(rows, map[string]any{"name": "fc1/1", "desc": "Fibre Channel SFP", "productid": "DS-SFP-FC32G-SW", "serialnum": "AVD1234"}) // SFPs are left out by the parser
		return map[string]any{"TABLE_inv": map[string]any{"ROW_inv": rows}}, true
	case "show environment":
		var fans, ps, temps []any
		for f := 1; f <= 3; f++ {
			st := "Ok"
			if i == 2 && f == 2 {
				st = "Failure"
			}
			fans = append(fans, map[string]any{"fanname": fmt.Sprintf("Fan Module-%d", f), "fanmodel": "DS-C9706-FAN", "fanhwver": "1.0", "fanstatus": st})
		}
		for p := 1; p <= 4; p++ {
			st := "Ok"
			if i == 3 && p == 4 {
				st = "Shutdown"
			}
			ps = append(ps, map[string]any{"psnum": fmt.Sprint(p), "psmodel": "DS-CAC97-3KW", "watts": "3000.00", "amps": "15.00", "ps_status": st})
		}
		for _, s := range []struct {
			mod, sensor string
			base        float64
		}{{"1", "Inlet", 26}, {"1", "Outlet", 38}, {"1", "ASIC-1", 52}, {"2", "Inlet", 26}, {"2", "Outlet", 39}, {"5", "Inlet", 25}, {"5", "CPU", 44}} {
			c := s.base + 4*noise(fmt.Sprint(name, s.mod, s.sensor), now/1800)
			temps = append(temps, map[string]any{"tempmod": s.mod, "sensor": s.sensor, "majthres": "85", "minthres": "75",
				"curtemp": fmt.Sprintf("%.0f", c), "alarmstatus": "Ok"})
		}
		return map[string]any{"fandetails": map[string]any{"TABLE_faninfo": map[string]any{"ROW_faninfo": fans}},
			"powersup":       map[string]any{"TABLE_psinfo": map[string]any{"ROW_psinfo": ps}},
			"TABLE_tempinfo": map[string]any{"ROW_tempinfo": temps}}, true
	case "show license usage":
		exp := "Never"
		an := "Never"
		if i == 4 {
			an = time.Unix(now, 0).UTC().Add(20 * 24 * time.Hour).Format("2006-Jan-02")
		}
		return map[string]any{"TABLE_lic_usage": map[string]any{"ROW_lic_usage": []any{
			map[string]any{"feature_name": "ENTERPRISE_PKG", "ins": "Yes", "lic_count": "-", "status": "In use", "expiry_date": exp},
			map[string]any{"feature_name": "PORT_ACTIVATION_PKG", "ins": "Yes", "lic_count": fmt.Sprint(e.Scale.PortsPerSwitch), "status": "In use", "expiry_date": exp},
			map[string]any{"feature_name": "SAN_ANALYTICS_PKG", "ins": "Yes", "lic_count": "-", "status": "In use", "expiry_date": an},
			map[string]any{"feature_name": "DMM_FOR_SSM_PKG", "ins": "No", "lic_count": "-", "status": "Unused", "expiry_date": "-"},
		}}}, true
	case "show vsan":
		if e.DualSwitch(i) { // both fabrics; names that do not say which (mdsdual.go)
			return map[string]any{"TABLE_vsan": map[string]any{"ROW_vsan": []any{
				map[string]any{"vsan_id": "1", "vsan_name": "VSAN0001", "state": "active", "interop_mode": "default", "loadbalancing": "src-id/dst-id/oxid", "operational_state": "down"},
				map[string]any{"vsan_id": "10", "vsan_name": "PROD_10", "state": "active", "interop_mode": "default", "loadbalancing": "src-id/dst-id/oxid", "operational_state": "up"},
				map[string]any{"vsan_id": "20", "vsan_name": "PROD_20", "state": "active", "interop_mode": "default", "loadbalancing": "src-id/dst-id/oxid", "operational_state": "up"},
				map[string]any{"vsan_id": "4079", "vsan_name": "evfp_isolated_vsan", "state": "active"},
				map[string]any{"vsan_id": "4094", "vsan_name": "isolated_vsan", "state": "active"},
			}}}, true
		}
		return map[string]any{"TABLE_vsan": map[string]any{"ROW_vsan": []any{
			map[string]any{"vsan_id": "1", "vsan_name": "VSAN0001", "state": "active", "interop_mode": "default", "loadbalancing": "src-id/dst-id/oxid", "operational_state": "down"},
			map[string]any{"vsan_id": fmt.Sprint(vsan), "vsan_name": "PROD_" + fabric, "state": "active", "interop_mode": "default", "loadbalancing": "src-id/dst-id/oxid", "operational_state": "up"},
			map[string]any{"vsan_id": "4079", "vsan_name": "evfp_isolated_vsan", "state": "active"},
			map[string]any{"vsan_id": "4094", "vsan_name": "isolated_vsan", "state": "active"},
		}}}, true
	case "show topology":
		return e.mdsTopology(i, vsan), true
	}
	return nil, false
}
