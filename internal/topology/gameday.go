package topology

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// ZoneSet is the active zoneset a zone was read from ("" when not known),
// for the game day commands (docs/gamedays.md).
func (s *Snapshot) ZoneSet(ctx context.Context, fabric string, vsan int, zone string) string {
	var zs string
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(zoneset,'') FROM zones WHERE name = ? AND vsan = ? AND (fabric = ? OR ? = '') ORDER BY zoneset DESC LIMIT 1`,
		zone, vsan, fabric, fabric).Scan(&zs)
	return zs
}

// ShareVM is a VM that uses a root candidate.
type ShareVM struct{ VC, Name string }

// ShareRow is one root candidate of a game day (docs/gamedays.md "Root
// kinds"): another VM on its host, another LUN in its NetApp volume,
// another device in its PowerMax storage group, an FC target port, a LIF,
// a port-channel member, a zone, an SDS... Obj is what the player names.
// VM (and VC) is a VM that uses it other than the game's VM, the first by
// name; Users the first 3 such VMs and VMCount how many use it. Extra holds
// more root_* vars for the Sim rules (root_node, root_port, root_member...).
// NotRoot: offered as a choice but never picked as the root (the partner
// node's ports, the other fabric's zones).
type ShareRow struct {
	Obj, VC, VM, NAA, Datastore, Container string
	Users                                  []ShareVM
	VMCount                                int
	Extra                                  map[string]string
	NotRoot                                bool
}

// ShareKinds are the root kinds GameShares answers (gameday.RootKinds is
// the documented list; aggr-disk is answered by the API from metrics).
var ShareKinds = []string{"host-vm", "volume-lun", "aggr-volume", "sg-device", "pool-volume", "own-disk", "device-vm", "arrayport-vm",
	"array-sg", "node-port", "path-lif", "node-volume-efficiency", "pc-member", "zone-member", "vmdk-limit", "sds"}

// shareNeedsVM: kinds whose candidates must have a VM using them (a LUN no
// VM uses cannot slow anyone); the others are ports, settings, disks.
var shareNeedsVM = map[string]bool{"host-vm": true, "volume-lun": true, "aggr-volume": true, "sg-device": true, "pool-volume": true,
	"device-vm": true, "arrayport-vm": true, "array-sg": true}

// usersOf: the VMs that use the LUN with id expr, "vc\x1fvm" joined by \x1e, by name.
func usersOf(expr string) string {
	return `(SELECT group_concat(x, char(30)) FROM (SELECT DISTINCT c2.name || char(31) || v2.name AS x
  FROM vm_paths p2 JOIN vms v2 ON v2.id = p2.vm_id JOIN vcenters c2 ON c2.id = v2.vc_id WHERE p2.lun_id = ` + expr + ` ORDER BY v2.name))`
}

// dsOf: a datastore on the device naa expr, empty when none (an RDM).
func dsOf(expr string) string {
	return `COALESCE((SELECT d.name FROM datastores d JOIN ds_devices dd ON dd.ds_id = d.id WHERE dd.naa = ` + expr + ` LIMIT 1), '')`
}

// GameShares lists the root candidates of kind for a game on the VM
// v["vc"]/v["vm"] and its device v["naa"]; other kinds read more of the
// game's vars (na_cluster, na_svm, na_node, na_volume, pmax_array,
// pmax_sg, pc_switch, pc_member, hba_wwpn, target_wwpn, host). Rows with
// the game's own VM or object are left out (except own-disk and
// vmdk-limit, which list the VM's own disks).
func (s *Snapshot) GameShares(ctx context.Context, kind string, v map[string]string, limit int) ([]ShareRow, error) {
	if limit <= 0 {
		limit = 60
	}
	vc, name, naa := v["vc"], v["vm"], v["naa"]
	// node-port, path-lif: only the LIFs (and their ports) zoned to the game
	// host's HBAs are choices, when the host has any: the cluster's other
	// ports carry other hosts' I/O and would be choices nobody weighs.
	zonedOnly := 0
	if (kind == "node-port" || kind == "path-lif") && v["host"] != "" {
		var n int
		_ = s.db.QueryRowContext(ctx, `SELECT count(*) FROM ontap_lifs WHERE cluster = ? AND lower(wwpn) IN `+hostZonedTargets, v["na_cluster"], vc, v["host"]).Scan(&n)
		if n >= 3 {
			zonedOnly = 1
		}
	}
	// columns: obj, users, datastore, naa, container, x1, x2
	var q string
	args := []any{}
	switch kind {
	case "host-vm":
		q = `SELECT v.name, c.name || char(31) || v.name, v.ds_name, '', h.name, '', '' FROM vms v JOIN vcenters c ON c.id = v.vc_id JOIN hosts h ON h.id = v.host_id
WHERE v.host_id = (SELECT v0.host_id FROM vms v0 JOIN vcenters c0 ON c0.id = v0.vc_id WHERE c0.name = ? AND v0.name = ?) AND NOT (c.name = ? AND v.name = ?)
ORDER BY v.name LIMIT ?`
		args = append(args, vc, name, vc, name, limit)
	case "device-vm": // the other VMs on the game's device
		q = `SELECT DISTINCT v.name, c.name || char(31) || v.name, v.ds_name, l.naa, v.host_name, '', '' FROM vm_paths p JOIN luns l ON l.id = p.lun_id
JOIN vms v ON v.id = p.vm_id JOIN vcenters c ON c.id = v.vc_id WHERE l.naa = ? AND NOT (c.name = ? AND v.name = ?) ORDER BY v.name LIMIT ?`
		args = append(args, naa, vc, name, limit)
	case "arrayport-vm": // VMs on any host zoned to the game's array port
		// By host first (hbas, vms by host_id), then one path through a
		// zoned HBA per VM: joining every path of every VM on a busy array
		// port took seconds at full scale.
		q = `SELECT v.name, c.name || char(31) || v.name, v.ds_name, '', v.host_name, '', '' FROM vms v JOIN vcenters c ON c.id = v.vc_id
WHERE v.host_id IN (SELECT h.host_id FROM zone_members zt JOIN zone_members zi ON zi.zone_id = zt.zone_id AND zi.wwpn != zt.wwpn JOIN hbas h ON h.wwpn = zi.wwpn WHERE zt.wwpn = ?)
AND EXISTS (SELECT 1 FROM vm_paths p WHERE p.vm_id = v.id AND p.wwpn IN (SELECT zi.wwpn FROM zone_members zt JOIN zone_members zi ON zi.zone_id = zt.zone_id AND zi.wwpn != zt.wwpn WHERE zt.wwpn = ?1))
AND NOT (c.name = ? AND v.name = ?) ORDER BY v.name LIMIT ?`
		args = append(args, strings.ToLower(v["target_wwpn"]), vc, name, limit)
	case "volume-lun":
		q = `SELECT o.name, ` + usersOf("l.id") + `, ` + dsOf("l.naa") + `, l.naa, o.svm || '/' || o.volume, '', '' FROM ontap_luns o0 JOIN luns l0 ON l0.id = o0.lun_id
JOIN ontap_luns o ON o.cluster = o0.cluster AND o.svm = o0.svm AND o.volume = o0.volume AND o.id != o0.id JOIN luns l ON l.id = o.lun_id
WHERE l0.naa = ? ORDER BY o.name LIMIT ?`
		args = append(args, naa, limit*2)
	case "aggr-volume": // other volumes on the aggregate under the VM's volume, each with a LUN a VM uses
		q = `SELECT ov.name, ` + usersOf("l.id") + `, ` + dsOf("l.naa") + `, l.naa, ov.svm || '/' || ov.name, '', '' FROM ontap_luns o0 JOIN luns l0 ON l0.id = o0.lun_id
JOIN ontap_volumes v0 ON v0.cluster = o0.cluster AND v0.svm = o0.svm AND v0.name = o0.volume
JOIN ontap_volumes ov ON ov.cluster = v0.cluster AND ov.aggr = v0.aggr AND NOT (ov.svm = v0.svm AND ov.name = v0.name)
JOIN ontap_luns o ON o.cluster = ov.cluster AND o.svm = ov.svm AND o.volume = ov.name JOIN luns l ON l.id = o.lun_id
WHERE l0.naa = ? AND v0.aggr != '' AND ov.name NOT IN (SELECT o1.volume FROM ontap_luns o1 JOIN luns l1 ON l1.id = o1.lun_id JOIN vm_paths p1 ON p1.lun_id = l1.id
  JOIN vms v1 ON v1.id = p1.vm_id JOIN vcenters c1 ON c1.id = v1.vc_id WHERE c1.name = ? AND v1.name = ?)
ORDER BY ov.name, o.name LIMIT ?`
		args = append(args, naa, vc, name, limit*8)
	case "sg-device":
		q = `SELECT pv.dev_id, ` + usersOf("l.id") + `, ` + dsOf("l.naa") + `, l.naa, g0.sg, pv.array, '' FROM pmax_volumes p0 JOIN pmax_vol_sgs g0 ON g0.volume = p0.id
JOIN pmax_vol_sgs g ON g.sg = g0.sg JOIN pmax_volumes pv ON pv.id = g.volume AND pv.array = p0.array AND pv.id != p0.id JOIN luns l ON l.id = pv.lun_id
WHERE p0.naa = ? AND g0.sg = (SELECT min(sg) FROM pmax_vol_sgs WHERE volume = p0.id) ORDER BY pv.dev_id LIMIT ?`
		args = append(args, naa, limit*2)
	case "array-sg": // the other storage groups on the game's PowerMax array
		q = `SELECT g.sg, (SELECT group_concat(x, char(30)) FROM (SELECT DISTINCT c2.name || char(31) || v2.name AS x FROM pmax_vol_sgs g2
  JOIN pmax_volumes p2 ON p2.id = g2.volume JOIN vm_paths vp ON vp.lun_id = p2.lun_id JOIN vms v2 ON v2.id = vp.vm_id JOIN vcenters c2 ON c2.id = v2.vc_id
  WHERE g2.sg = g.sg AND p2.array = ? ORDER BY v2.name)), '', '', ?, '', '' FROM (SELECT DISTINCT g.sg FROM pmax_vol_sgs g JOIN pmax_volumes p ON p.id = g.volume
WHERE p.array = ? AND g.sg != ?) g ORDER BY g.sg LIMIT ?`
		args = append(args, v["pmax_array"], v["pmax_array"], v["pmax_array"], v["pmax_sg"], limit*4)
	case "pool-volume":
		q = `SELECT f.name, ` + usersOf("l.id") + `, ` + dsOf("l.naa") + `, l.naa, f.system || '/' || COALESCE(f.pool,''), '', '' FROM pflex_volumes f0 JOIN luns l0 ON l0.id = f0.lun_id
JOIN pflex_volumes f ON f.system = f0.system AND f.pool = f0.pool AND f.id != f0.id JOIN luns l ON l.id = f.lun_id
WHERE l0.naa = ? ORDER BY f.name LIMIT ?`
		args = append(args, naa, limit*2)
	case "own-disk", "vmdk-limit":
		q = `SELECT ` + dsOf("l.naa") + `, c.name || char(31) || v.name, ` + dsOf("l.naa") + `, l.naa, p.via, CASE WHEN l.naa = ? THEN 0 ELSE 1 END, ''
FROM vms v JOIN vcenters c ON c.id = v.vc_id JOIN vm_paths p ON p.vm_id = v.id JOIN luns l ON l.id = p.lun_id
WHERE c.name = ? AND v.name = ? GROUP BY l.naa ORDER BY 6, 1, l.naa LIMIT ?`
		args = append(args, naa, vc, name, limit)
	case "node-port": // the FC target ports of the cluster's nodes (from where its LIFs sit)
		q = `SELECT n || ' ' || pt, '', '', '', n, n, pt FROM (SELECT DISTINCT COALESCE(NULLIF(node,''), home_node) AS n, COALESCE(NULLIF(port,''), home_port) AS pt
FROM ontap_lifs WHERE cluster = ? AND (? = 0 OR lower(wwpn) IN ` + hostZonedTargets + `)) WHERE n != '' AND pt != '' ORDER BY n, pt LIMIT ?`
		args = append(args, v["na_cluster"], zonedOnly, vc, v["host"], limit)
	case "path-lif": // the FC LIFs of the game's SVM
		q = `SELECT name, '', '', '', COALESCE(NULLIF(node,''), home_node, ''), COALESCE(NULLIF(port,''), home_port, ''), wwpn FROM ontap_lifs
WHERE cluster = ? AND svm = ? AND (? = 0 OR lower(wwpn) IN ` + hostZonedTargets + `) ORDER BY name LIMIT ?`
		args = append(args, v["na_cluster"], v["na_svm"], zonedOnly, vc, v["host"], limit)
	case "node-volume-efficiency": // the other volumes on the node that owns the game's LUN
		q = `SELECT ov.name, (SELECT group_concat(x, char(30)) FROM (SELECT DISTINCT c2.name || char(31) || v2.name AS x FROM ontap_luns o2 JOIN vm_paths p2 ON p2.lun_id = o2.lun_id
  JOIN vms v2 ON v2.id = p2.vm_id JOIN vcenters c2 ON c2.id = v2.vc_id WHERE o2.cluster = ov.cluster AND o2.svm = ov.svm AND o2.volume = ov.name ORDER BY v2.name)),
  '', '', ov.svm, COALESCE(ov.aggr,''), '' FROM ontap_volumes ov WHERE ov.cluster = ? AND ov.node = ? AND ov.name != ? ORDER BY ov.name LIMIT ?`
		args = append(args, v["na_cluster"], v["na_node"], v["na_volume"], limit)
	case "pc-member": // the members of the port-channels on the switch the FI uplinks land on
		if !s.hasTable(ctx, "port_channel_members") {
			return nil, nil
		}
		q = `SELECT member, '', '', '', channel, switch, COALESCE(state,'') FROM port_channel_members WHERE switch = ? ORDER BY channel, member LIMIT ?`
		args = append(args, v["pc_switch"], limit)
	case "zone-member": // the zones that hold one of the game host's HBAs
		// then the zones of other hosts' HBAs to the same array ports (a host
		// has one zone per HBA and array, often only two): they are offered,
		// never the root (NotRoot: their member is not {{hba_wwpn}})
		q = `SELECT name, '', '', '', fabric, wwpn, vsan FROM (
SELECT DISTINCT z.name, z.fabric, zm.wwpn, COALESCE(z.vsan, 0) AS vsan, 0 AS o FROM zones z JOIN zone_members zm ON zm.zone_id = z.id
JOIN hbas hb ON hb.wwpn = zm.wwpn JOIN hosts h ON h.id = hb.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE c.name = ? AND h.name = ?
UNION ALL
SELECT * FROM (SELECT DISTINCT z.name, z.fabric, zm.wwpn, COALESCE(z.vsan, 0), 1 FROM zones z JOIN zone_members zm ON zm.zone_id = z.id
JOIN hbas hb ON hb.wwpn = zm.wwpn JOIN hosts h ON h.id = hb.host_id
JOIN zone_members zt ON zt.zone_id = z.id AND lower(zt.wwpn) = lower(?)
WHERE h.name != ? ORDER BY z.name LIMIT 6)) ORDER BY o, fabric, name LIMIT ?`
		args = append(args, vc, v["host"], v["target_wwpn"], v["host"], limit)
	case "sds": // the SDSs of the protection domain under the game's pool
		q = `SELECT DISTINCT s.name, '', '', '', COALESCE(s.pd_id,''), COALESCE(s.state,''), COALESCE(s.fault_set,'') FROM pflex_volumes f JOIN luns l ON l.id = f.lun_id
JOIN pflex_pools p ON p.system = f.system AND p.pool_id = f.pool_id JOIN pflex_sds s ON s.system = p.system AND s.pd_id = p.pd_id
WHERE l.naa = ? ORDER BY s.name LIMIT ?`
		args = append(args, naa, limit)
	default:
		return nil, nil
	}
	// node-port, path-lif: only the owner node's LIFs on the game VM's own
	// paths (lif_owner_a/b, ALUA optimized) and their ports can be the root;
	// the owner node's other LIFs and ports carry other hosts' I/O.
	onPath := map[string]bool{}
	if kind == "node-port" || kind == "path-lif" {
		for _, k := range []string{"lif_owner_a", "lif_owner_b"} {
			if v[k] == "" {
				continue
			}
			onPath[v[k]] = true
			var pt string
			_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(port,''), home_port, '') FROM ontap_lifs WHERE cluster = ? AND svm = ? AND name = ?`,
				v["na_cluster"], v["na_svm"], v[k]).Scan(&pt)
			if pt != "" {
				onPath[pt] = true
			}
		}
	}
	var out []ShareRow
	seen := map[string]bool{}
	hd := 0
	err := s.each(ctx, q, func(r *sql.Rows) error {
		var obj, cont, x1, x2 string
		var users, ds, lunNAA sql.NullString
		if err := r.Scan(&obj, &users, &ds, &lunNAA, &cont, &x1, &x2); err != nil {
			return err
		}
		if obj == "" || seen[obj] || len(out) >= limit {
			return nil
		}
		row := ShareRow{Obj: obj, NAA: lunNAA.String, Datastore: ds.String, Container: cont}
		own := false
		for _, u := range strings.Split(users.String, "\x1e") {
			uvc, uvm, ok := strings.Cut(u, "\x1f")
			if !ok || uvm == "" {
				continue
			}
			row.VMCount++
			if uvc == vc && uvm == name {
				own = true
				continue
			}
			if len(row.Users) < 3 {
				row.Users = append(row.Users, ShareVM{VC: uvc, Name: uvm})
			}
		}
		if len(row.Users) > 0 {
			row.VC, row.VM = row.Users[0].VC, row.Users[0].Name
		}
		switch kind {
		case "own-disk", "vmdk-limit":
			row.VC, row.VM, own = vc, name, false
			if row.Obj == "" || kind == "own-disk" && row.Datastore == "" {
				row.Obj = "RDM " + row.NAA
			}
			if kind == "vmdk-limit" {
				hd++
				row.Obj = fmt.Sprintf("scsi0:%d", hd-1) // the disk label of sanset_vm_disk_iops_limit
				row.Extra = map[string]string{"root_disk_naa": row.NAA}
			}
		case "volume-lun", "sg-device", "pool-volume", "aggr-volume":
			if own { // the game VM uses it too: that is its own object, not a neighbour's
				return nil
			}
		case "node-port":
			row.Extra = map[string]string{"root_node": x1, "root_port": x2}
			row.NotRoot = v["na_node"] != "" && x1 != v["na_node"] || len(onPath) > 0 && !onPath[x2]
		case "path-lif":
			row.Extra = map[string]string{"root_node": cont, "root_port": x1, "root_lif_wwpn": x2}
			row.NotRoot = v["na_node"] != "" && cont != v["na_node"] || len(onPath) > 0 && !onPath[obj]
		case "node-volume-efficiency":
			row.Extra = map[string]string{"root_svm": cont, "root_aggr": x1}
		case "pc-member":
			row.Extra = map[string]string{"root_switch": x1, "root_channel": cont, "root_member": obj}
			row.NotRoot = v["pc_member"] != "" && cont != s.pcChannel(ctx, x1, v["pc_member"])
			row.Obj = x1 + " " + obj
		case "zone-member":
			row.Extra = map[string]string{"root_fabric": cont, "root_member": x1, "root_vsan": x2}
			row.NotRoot = v["hba_wwpn"] != "" && !strings.EqualFold(x1, v["hba_wwpn"])
		case "sds":
			row.Extra = map[string]string{"root_pd": cont}
		case "array-sg":
			if own {
				return nil
			}
			row.Extra = map[string]string{"root_array": cont}
		}
		if shareNeedsVM[kind] && row.VM == "" {
			return nil // nobody it could slow, or only the game's own VM
		}
		seen[obj] = true
		out = append(out, row)
		return nil
	}, args...)
	// A VM's virtual disks are not in the inventory yet: one per device,
	// and up to 3 on its first device (an OS disk and data disks on one
	// datastore is the usual VM). Drop the padding once the per-VMDK
	// inventory (review package D) lists the real ones.
	if kind == "vmdk-limit" && len(out) > 0 && err == nil {
		for first := out[0]; len(out) < 3; {
			hd++
			first.Obj = fmt.Sprintf("scsi0:%d", hd-1)
			out = append(out, first)
		}
	}
	return out, err
}

// hostZonedTargets: the WWPNs zoned with one of a host's HBAs (args vc, host).
const hostZonedTargets = `(SELECT lower(zt.wwpn) FROM zone_members zi JOIN zone_members zt ON zt.zone_id = zi.zone_id AND zt.wwpn != zi.wwpn
  JOIN hbas hb ON lower(hb.wwpn) = lower(zi.wwpn) JOIN hosts h ON h.id = hb.host_id JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ?)`

// pcChannel is the port-channel member belongs to on sw ("" when not known).
func (s *Snapshot) pcChannel(ctx context.Context, sw, member string) string {
	var ch string
	_ = s.db.QueryRowContext(ctx, `SELECT channel FROM port_channel_members WHERE switch = ? AND member = ?`, sw, member).Scan(&ch)
	return ch
}

// GameRootVars are the objects under a game's root, as root_* vars for the
// Sim rules (gameday rootLoad): the root's device (naa, or the datastore
// device of the root VM vc/vm when naa is ""), its NetApp LUN, volume,
// aggregate and node, PowerMax array, device and group, PowerFlex system,
// pool and volume, and the root VM's host. Keys with no value are left out.
func (s *Snapshot) GameRootVars(ctx context.Context, naa, vc, vm string) map[string]string {
	out := map[string]string{}
	set := func(k, x string) {
		if x != "" {
			out[k] = x
		}
	}
	if vm != "" {
		var host, dsNAA string
		_ = s.db.QueryRowContext(ctx, `SELECT v.host_name, COALESCE((SELECT dd.naa FROM ds_devices dd WHERE dd.ds_id = v.datastore_id ORDER BY dd.naa LIMIT 1), '')
FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE c.name = ? AND v.name = ?`, vc, vm).Scan(&host, &dsNAA)
		set("root_host", host)
		if naa == "" {
			naa = dsNAA
			set("root_naa", naa)
		}
	}
	if naa == "" {
		return out
	}
	var cl, svm, vol, lun, node, aggr string
	if s.db.QueryRowContext(ctx, `SELECT o.cluster, o.svm, o.volume, o.name, COALESCE(NULLIF(o.node,''), ov.node, ''), COALESCE(ov.aggr, '')
FROM ontap_luns o JOIN luns l ON l.id = o.lun_id LEFT JOIN ontap_volumes ov ON ov.cluster = o.cluster AND ov.svm = o.svm AND ov.name = o.volume
WHERE l.naa = ? LIMIT 1`, naa).Scan(&cl, &svm, &vol, &lun, &node, &aggr) == nil {
		set("root_na_cluster", cl)
		set("root_na_svm", svm)
		set("root_na_volume", vol)
		set("root_na_lun", lun)
		set("root_na_node", node)
		set("root_na_aggr", aggr)
	}
	var arr, dev, sg string
	if s.db.QueryRowContext(ctx, `SELECT p.array, p.dev_id, COALESCE((SELECT min(sg) FROM pmax_vol_sgs WHERE volume = p.id), '') FROM pmax_volumes p WHERE p.naa = ? LIMIT 1`, naa).Scan(&arr, &dev, &sg) == nil {
		set("root_pmax_array", arr)
		set("root_pmax_dev", dev)
		set("root_pmax_sg", sg)
	}
	var sys, pool, pvol string
	if s.db.QueryRowContext(ctx, `SELECT f.system, COALESCE(f.pool,''), f.name FROM pflex_volumes f JOIN luns l ON l.id = f.lun_id WHERE l.naa = ? LIMIT 1`, naa).Scan(&sys, &pool, &pvol) == nil {
		set("root_pf_system", sys)
		set("root_pf_pool", pool)
		set("root_pf_volume", pvol)
	}
	return out
}

// GameOtherPort is a port on switch sw that carries none of the host
// vc/host's HBAs (a herring "in the other fabric" must not sit on the game
// VM's own path): a host's or array's F-port first, "" when none.
func (s *Snapshot) GameOtherPort(ctx context.Context, sw, vc, host string) string {
	var port string
	_ = s.db.QueryRowContext(ctx, `WITH mine AS (SELECT hb.wwpn FROM hbas hb JOIN hosts h ON h.id = hb.host_id JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ?),
busy AS (SELECT DISTINCT port FROM fabric_logins WHERE switch = ? AND wwpn IN (SELECT wwpn FROM mine))
SELECT fl.port FROM fabric_logins fl WHERE fl.switch = ? AND fl.port NOT IN (SELECT port FROM busy)
ORDER BY CASE WHEN fl.wwpn IN (SELECT wwpn FROM hbas) THEN 0 ELSE 1 END, fl.port LIMIT 1`, vc, host, sw, sw).Scan(&port)
	return port
}
