package sim

import (
	"fmt"
	"sort"
	"strings"
)

// FaultMDSSite gives the switches the site's real shape (2026-12-10) where the
// default fake differs (docs/simulation.md):
//
//   - UCS FIs in NPV mode reach the MDS through F port-channels with TF
//     trunking (port-channel 101 + domain, members fc../.. in mode TF, VSANs
//     10,11 on fabric A and 20,21 on B allowed): the FI logs in once per VSAN on
//     the port-channel and its servers' vHBAs FDISC behind it; the members log
//     in on their own no more.
//   - No ISL on the second site's switches (odd switch of each fabric): one
//     director per fabric there; the first site keeps its core-edge ring.
//   - A second VSAN (11 / 21, "BACKUP_x") trunked to the FIs.
//   - Fabric A's VSAN in enhanced zoning with device-alias members only
//     (arrays and hosts); fabric B in basic mode (members by pWWN).
//   - SAN Analytics configured in the running config ("analytics type
//     fc-scsi" on the FI port-channel members and array ports) on the
//     analytics switches, while one of them (the third of fabric B) answers
//     fc-scsi.logical_port with no row (the site's "analytics off" bug).
//
// PowerMax FE ports stay on plain F ports, as before.
const FaultMDSSite = "mds-site"

func init() { FaultModes = append(FaultModes, FaultMDSSite) }

func (e *Estate) mdsSite() bool { return e.Fault(FaultMDSSite) }

// mdsNoISL: switch i has no ISL (mds-site: the odd switches of each fabric).
func (e *Estate) mdsNoISL(i int) bool {
	half := e.Scale.Switches / 2
	// The first site keeps its ring only with 2 switches or more per fabric.
	return e.mdsSite() && half > 0 && ((i%half)%2 == 1 || (half+1)/2 < 2)
}

// fiPCName is the MDS port-channel UCS domain d's FI uplinks form (mds-site).
func fiPCName(d int) string { return fmt.Sprintf("port-channel%d", 101+d) }

// FIPCWWPN is the pWWN the FI's F port-channel logs in with (mds-site).
func FIPCWWPN(d int, side string) string {
	return fmt.Sprintf("24:%02x:00:de:fb:%02x:00:%02x", 10*(1+map[string]int{"A": 0, "B": 1}[side]), d, map[string]int{"A": 1, "B": 2}[side])
}

// mdsSiteVirt moves a vHBA's login from the FI uplink's member port to the
// F port-channel (mds-site).
func (e *Estate) mdsSiteVirt(p swPort, d int) swPort {
	if e.mdsSite() {
		p.name = fiPCName(d)
	}
	return p
}

// mdsSiteZoneset rewrites the active zoneset once per switch (mds-site):
// fabric A (enhanced) by device-alias, fabric B (basic) by pWWN; an
// interface member (the old FI member port) becomes the HBA's alias/pWWN.
func (e *Estate) mdsSiteZoneset(fabric string, zs any) any {
	if !e.mdsSite() {
		return zs
	}
	f := 0
	if fabric == "B" {
		f = 1
	}
	byAlias, aliasOf := map[string]string{}, map[string]string{}
	for _, h := range e.Hosts {
		byAlias[hostAlias(h.Name, f)] = h.HBA[f]
		aliasOf[h.HBA[f]] = hostAlias(h.Name, f)
	}
	m, _ := zs.(map[string]any)
	z, _ := dig(m, "TABLE_zoneset", "ROW_zoneset").(map[string]any)
	if z == nil {
		return zs
	}
	zones, _ := dig(z, "TABLE_zone", "ROW_zone").([]any)
	out := make([]any, 0, len(zones))
	for _, x := range zones {
		zr, _ := x.(map[string]any)
		ms, _ := dig(zr, "TABLE_zone_member", "ROW_zone_member").([]any)
		// Zone names are z_<host>_hba<f>[_ntap]: the host's alias.
		hostAl := ""
		if zn := fmt.Sprint(zr["zone_name"]); strings.HasPrefix(zn, "z_") {
			if i := strings.Index(zn, fmt.Sprintf("_hba%d", f)); i > 2 {
				hostAl = zn[2:i] + fmt.Sprintf("_hba%d", f)
			}
		}
		nm := make([]any, 0, len(ms))
		for _, y := range ms {
			mm, _ := y.(map[string]any)
			alias, _ := mm["dev_alias"].(string)
			if w, _ := mm["wwn"].(string); alias == "" && mm["type"] == "pwwn" {
				alias = aliasOf[w]
			}
			if mm["type"] == "interface" && hostAl != "" {
				alias = hostAl
			}
			switch {
			case f == 0 && (byAlias[alias] != "" || strings.HasPrefix(alias, "pmax")): // in the alias database
				nm = append(nm, map[string]any{"type": "device-alias", "dev_alias": alias})
			case f == 1 && mm["type"] != "pwwn" && byAlias[alias] != "":
				nm = append(nm, map[string]any{"type": "pwwn", "wwn": byAlias[alias], "dev_alias": alias})
			default:
				nm = append(nm, mm)
			}
		}
		c := map[string]any{}
		for k, v := range zr {
			c[k] = v
		}
		c["TABLE_zone_member"] = map[string]any{"ROW_zone_member": nm}
		out = append(out, c)
	}
	nz := map[string]any{}
	for k, v := range z {
		nz[k] = v
	}
	nz["TABLE_zone"] = map[string]any{"ROW_zone": out}
	return map[string]any{"TABLE_zoneset": map[string]any{"ROW_zoneset": nz}}
}

// fiDomainsOn: the UCS domains whose FI uplinks land on switch i, with their
// member port names (in port order).
func fiDomainsOn(ports []swPort) (doms []int, members map[int][]swPort) {
	members = map[int][]swPort{}
	for _, p := range ports {
		if p.fi > 0 && !p.virt {
			if _, ok := members[p.fi-1]; !ok {
				doms = append(doms, p.fi-1)
			}
			members[p.fi-1] = append(members[p.fi-1], p)
		}
	}
	sort.Ints(doms)
	return doms, members
}

// mdsSiteBody reshapes switch i's JSON answers (mds-site). Bodies are fresh
// per call except the zoneset (mdsSiteZoneset).
func (e *Estate) mdsSiteBody(i int, cmd string, body any, ports []swPort, vsan int, now int64) any {
	if !e.mdsSite() {
		return body
	}
	_, fabric := e.SwitchName(i)
	doms, members := fiDomainsOn(ports)
	isMember := map[string]int{}
	fiWWPN := map[string]bool{}
	for d, ms := range members {
		for _, m := range ms {
			isMember[m.name] = d + 1
			fiWWPN[m.wwpn] = true
		}
	}
	switch cmd {
	case "show interface":
		m, _ := body.(map[string]any)
		rs, _ := dig(m, "TABLE_interface", "ROW_interface").([]any)
		sum := map[int][2]float64{}
		up := map[int]int{}
		for _, x := range rs {
			r, _ := x.(map[string]any)
			n, _ := r["interface"].(string)
			if d := isMember[n]; d > 0 {
				r["oper_mode"], r["port_mode"], r["admin_mode"], r["trunk_mode"], r["port_vsan"] = "TF", "TF", "F", "on", 1
				s := sum[d-1]
				s[0] += toF(r["rx_rate_bytes_ps"])
				s[1] += toF(r["tx_rate_bytes_ps"])
				sum[d-1] = s
				if r["state"] == "up" {
					up[d-1]++
				}
			}
		}
		for _, d := range doms {
			st := "down"
			if up[d] > 0 {
				st = "up"
			}
			c := float64(now) * (1 + noise(fiPCName(d), int64(i)))
			rs = append(rs, map[string]any{"interface": fiPCName(d), "state": st, "port_vsan": 1, "admin_mode": "F", "oper_mode": "TF",
				"oper_speed": fmt.Sprintf("%d Gbps", 32*up[d]), "port_wwn": fmt.Sprintf("24:%02x:00:3a:9c:%02x:00:01", 101+d, i),
				"rx_rate_bytes_ps": int64(sum[d][0]), "tx_rate_bytes_ps": int64(sum[d][1]),
				"rx_frames": int64(c * 40), "tx_frames": int64(c * 36), "rx_bytes": int64(c * 80000), "tx_bytes": int64(c * 76000),
				"rx_invalid_crc": 0, "rx_error_frames": 0, "tx_error_frames": 0, "rx_discard_frames": 0, "tx_discard_frames": 0,
				"port_mode": "TF", "trunk_mode": "on", "description": fmt.Sprintf("UCS ucs-%02d FI-%s", d+1, fabric)})
		}
		m["TABLE_interface"] = map[string]any{"ROW_interface": rs}
	case "show port-channel database":
		m, _ := body.(map[string]any)
		var rs []any
		if !e.mdsNoISL(i) {
			rs, _ = dig(m, "TABLE_port_channel", "ROW_port_channel").([]any)
		}
		for _, d := range doms {
			var ms []any
			nUp := 0
			for k, p := range members[d] {
				st := "down"
				if p.up {
					st, nUp = "up", nUp+1
					if k == 0 {
						st = "up *"
					}
				}
				ms = append(ms, map[string]any{"port": p.name, "port_status": st})
			}
			rs = append(rs, map[string]any{"port_channel": fiPCName(d), "admin_channel_mode": "active", "oper_channel_mode": "active",
				"first_oper_port": members[d][0].name, "total_ports": fmt.Sprint(len(ms)), "up_ports": fmt.Sprint(nUp),
				"TABLE_member": map[string]any{"ROW_member": ms}})
		}
		return map[string]any{"TABLE_port_channel": map[string]any{"ROW_port_channel": rs}}
	case "show flogi database":
		m, _ := body.(map[string]any)
		rs, _ := dig(m, "TABLE_flogi_entry", "ROW_flogi_entry").([]any)
		out := make([]any, 0, len(rs)+2*len(doms))
		for _, x := range rs {
			r, _ := x.(map[string]any)
			if !fiWWPN[fmt.Sprint(r["port_name"])] {
				out = append(out, r)
			}
		}
		side := fabric
		for n, d := range doms {
			for k, v := range []int{vsan, vsan + 1} {
				w := FIPCWWPN(d, side)
				out = append(out, map[string]any{"interface": fiPCName(d), "vsan": v, "fcid": fmt.Sprintf("0x%02x%02x%02x", i+1, 0xe0+n, k),
					"port_name": w, "node_name": strings.Replace(w, "24:", "20:", 1)})
			}
		}
		m["TABLE_flogi_entry"] = map[string]any{"ROW_flogi_entry": out}
	case "show fcns database local":
		m, _ := body.(map[string]any)
		v, _ := dig(m, "TABLE_fcns_vsan", "ROW_fcns_vsan").(map[string]any)
		if v == nil {
			break
		}
		rs, _ := dig(v, "TABLE_fcns_database", "ROW_fcns_database").([]any)
		out := make([]any, 0, len(rs))
		for _, x := range rs {
			r, _ := x.(map[string]any)
			if !fiWWPN[fmt.Sprint(r["pwwn"])] {
				out = append(out, r)
			}
		}
		var trunk []any // the FI logs in on its trunk in each VSAN: listed under both
		for n, d := range doms {
			out = append(out, map[string]any{"fcid": fmt.Sprintf("0x%02x%02x00", i+1, 0xe0+n), "type": "N", "pwwn": FIPCWWPN(d, fabric)})
			trunk = append(trunk, map[string]any{"fcid": fmt.Sprintf("0x%02x%02x01", i+1, 0xe0+n), "type": "N", "pwwn": FIPCWWPN(d, fabric)})
		}
		v["TABLE_fcns_database"] = map[string]any{"ROW_fcns_database": out}
		if len(trunk) > 0 {
			m["TABLE_fcns_vsan"] = map[string]any{"ROW_fcns_vsan": []any{v, map[string]any{"vsan_id": fmt.Sprint(vsan + 1),
				"TABLE_fcns_database": map[string]any{"ROW_fcns_database": trunk}}}}
		}
	case "show vsan":
		m, _ := body.(map[string]any)
		rs, _ := dig(m, "TABLE_vsan", "ROW_vsan").([]any)
		rs = append(rs, map[string]any{"vsan_id": fmt.Sprint(vsan + 1), "vsan_name": "BACKUP_" + fabric, "state": "active",
			"interop_mode": "default", "loadbalancing": "src-id/dst-id/oxid", "operational_state": "up"})
		m["TABLE_vsan"] = map[string]any{"ROW_vsan": rs}
	case "show zone status":
		mode := "enhanced"
		if fabric == "B" {
			mode = "basic"
		}
		var rs []any
		for _, v := range []int{vsan, vsan + 1} {
			rs = append(rs, map[string]any{"vsan_id": fmt.Sprint(v), "default_zone": "deny", "distribute": "full", "mode": mode, "merge_control": "allow", "session": "none"})
			mode = "basic"
		}
		return map[string]any{"TABLE_zone_status": map[string]any{"ROW_zone_status": rs}}
	}
	return body
}

func toF(v any) float64 {
	switch t := v.(type) {
	case int64:
		return float64(t)
	case int:
		return float64(t)
	case float64:
		return t
	}
	return 0
}

// mdsSiteEmptyLP: the analytics switch whose fc-scsi.logical_port query
// answers no row although analytics is configured (mds-site): the third
// analytics switch of fabric B (mds-b03 at full scale).
func (e *Estate) mdsSiteEmptyLP(i int) bool {
	half := e.Scale.Switches / 2
	return e.mdsSite() && half > 0 && i == half+min(2, AnalyticsSwitches-1, half-1)
}

// mdsSiteAnalytics empties the logical_port answer on that switch.
func (e *Estate) mdsSiteAnalytics(i int, cmd, text string) string {
	if e.mdsSiteEmptyLP(i) && strings.Contains(cmd, "fc-scsi.logical_port") && text != "" {
		return "{ \"values\": {} }"
	}
	return text
}

// mdsSiteConfig adds the "analytics type fc-scsi" lines to an analytics
// switch's running config (mds-site): on its FI port-channel members and
// array (F) ports, as configured on site.
func (e *Estate) mdsSiteConfig(i int, cfg string) string {
	half := e.Scale.Switches / 2
	if !e.mdsSite() || half == 0 || i%half >= AnalyticsSwitches {
		return cfg
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(cfg, "\n"))
	b.WriteString("\n")
	for _, p := range e.switchPorts(i) {
		if p.virt || p.wwpn == "" || (p.fi == 0 && p.array < 0) {
			continue
		}
		fmt.Fprintf(&b, "interface %s\n  analytics type fc-scsi\n", p.name)
	}
	return b.String()
}

// mdsISLRing drops the switches with no ISL from switch i's ring (mds-site);
// none at all for such a switch.
func (e *Estate) mdsISLRing(i int, ring []int) []int {
	if !e.mdsSite() {
		return ring
	}
	if e.mdsNoISL(i) {
		return nil
	}
	var out []int
	for _, x := range ring {
		if !e.mdsNoISL(x) {
			out = append(out, x)
		}
	}
	return out
}
