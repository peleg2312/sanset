package topology

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Zoned vs masked (docs/checks.md): per host, array and fabric, the array
// ports the masking gives the host against the array ports its zones reach.
//
//   - masked_not_zoned: devices are masked to the host, but no zone joins any
//     of its HBAs to a port they are served on: the host cannot reach them.
//   - masked_one_fabric: they are reached on one fabric only; the host's HBA on
//     the other fabric is masked too but zoned to none of those ports.
//   - zoned_not_masked: the host's HBAs on a fabric are zoned to an array
//     whose masking does not hold them: a leftover zone (or an HBA missing from
//     the initiator group).
//
// Masking is PowerMax masking views (initiator group, port group, storage
// group with devices) and NetApp FC igroups with their LUN maps: a LUN is
// served only on the LIFs of its reporting nodes (Selective LUN Map), so the
// "ports" of a LUN map are the SVM's LIFs on those nodes. NVMe/TCP and iSCSI
// (Ethernet port groups, non-FC igroups), PowerFlex (IP) and VAST (NVMe/TCP)
// have no FC zoning and are left out. Arrays whose masking SANset did not read,
// and fabrics whose zones it did not read, are not judged.
//
// The work is done once per topology build, in Go (a few maps over at most a
// few hundred thousand rows), and stored in zonemask_rows for the checks.

const zoneMaskSchema = `CREATE TABLE IF NOT EXISTS zonemask_rows (check_id TEXT NOT NULL, object TEXT NOT NULL, detail TEXT NOT NULL, refs TEXT NOT NULL)`

// zmUnit is one way the masking serves devices: a PowerMax masking view, or
// the LUNs of one NetApp igroup that share their reporting nodes.
type zmUnit struct {
	platform string // powermax, ontap
	array    string // PowerMax array id or ONTAP cluster
	label    string // "MV_x (PG_x)" or "igroup ig_x on node-01, node-02"
	devices  int
	ports    map[string]bool // array port WWPNs the devices are served on
	unknown  bool            // a port of the port group has no WWPN known: cannot say "not zoned"
	inits    map[string]bool // host HBA WWPNs it is masked to
}

// zmPort is an array port: its array and a short name.
type zmPort struct{ platform, array, name string }

type zmHBA struct {
	wwpn, fabric string
	unresolved   bool // in a zone with a member SANset could not resolve: its zones are not fully known
}

type zmHost struct {
	key  string // vc/host
	hbas []zmHBA
}

// zoneMask fills zonemask_rows. Call after the zones, the masking and the
// LUN maps are in, before runChecks.
func zoneMask(w *writer) {
	w.exec(zoneMaskSchema)
	if w.err != nil {
		return
	}
	read := map[string]bool{} // fabrics whose zones were read
	allRead := true
	for _, r := range w.read("SELECT f.fabric, max(w.zones_read) FROM switch_fabrics f JOIN switches w ON w.name = f.switch GROUP BY f.fabric", 2) {
		read[r[0]] = r[1] == "1"
		allRead = allRead && r[1] == "1"
	}
	if len(read) == 0 {
		return
	}
	ports := map[string]zmPort{}
	for _, r := range w.read("SELECT wwpn, array, port FROM pmax_ports ORDER BY wwpn, array", 3) {
		if _, ok := ports[r[0]]; !ok {
			ports[r[0]] = zmPort{"powermax", r[1], r[2]}
		}
	}
	var lifs []zmLIF
	for _, r := range w.read("SELECT wwpn, cluster, svm, name, COALESCE(node, home_node, '') FROM ontap_lifs ORDER BY wwpn", 5) {
		if _, ok := ports[r[0]]; !ok {
			ports[r[0]] = zmPort{"ontap", r[1], r[2] + "/" + r[3]}
		}
		lifs = append(lifs, zmLIF{r[1], r[2], r[0], r[4]})
	}
	units := zmPowerMaxUnits(w)
	units = append(units, zmONTAPUnits(w, lifs)...)
	byHBA := map[string][]*zmUnit{}
	maskedArrays := map[string]bool{} // platform/array whose masking was read
	for _, r := range w.read("SELECT array FROM pmax_masking_read", 1) {
		maskedArrays["powermax/"+r[0]] = true
	}
	for _, r := range w.read("SELECT DISTINCT cluster FROM ontap_lun_maps", 1) {
		maskedArrays["ontap/"+r[0]] = true
	}
	for _, u := range units {
		for wwpn := range u.inits {
			byHBA[wwpn] = append(byHBA[wwpn], u)
		}
	}

	// Zoned array ports per HBA, and HBAs in a zone with an unresolved member.
	zoned := map[string]map[string]bool{}
	for _, r := range w.read(`SELECT DISTINCT m.wwpn, m2.wwpn FROM zone_members m JOIN zone_members m2 ON m2.zone_id = m.zone_id AND m2.wwpn <> m.wwpn
WHERE m.wwpn IN (SELECT wwpn FROM hbas) AND (m2.wwpn IN (SELECT wwpn FROM pmax_ports) OR m2.wwpn IN (SELECT wwpn FROM ontap_lifs))`, 2) {
		if zoned[r[0]] == nil {
			zoned[r[0]] = map[string]bool{}
		}
		zoned[r[0]][r[1]] = true
	}
	unresolved := map[string]bool{}
	for _, r := range w.read(`SELECT DISTINCT m.wwpn FROM zone_members m JOIN zone_refs f ON f.zone_id = m.zone_id AND f.wwpn = ''
WHERE m.wwpn IN (SELECT wwpn FROM hbas)`, 1) {
		unresolved[r[0]] = true
	}

	hosts := map[string]*zmHost{}
	var order []string
	for _, r := range w.read(`SELECT c.name || '/' || h.name, b.wwpn, COALESCE(hp.fabric, '') FROM hbas b JOIN hosts h ON h.id = b.host_id
JOIN vcenters c ON c.id = h.vc_id LEFT JOIN wwpn_hop hp ON hp.wwpn = b.wwpn ORDER BY 1, 2`, 3) {
		h := hosts[r[0]]
		if h == nil {
			h = &zmHost{key: r[0]}
			hosts[r[0]] = h
			order = append(order, r[0])
		}
		h.hbas = append(h.hbas, zmHBA{wwpn: r[1], fabric: r[2], unresolved: unresolved[r[1]]})
	}
	if w.err != nil {
		return
	}
	judged := func(fabric string) bool {
		if fabric == "" {
			return allRead
		}
		return read[fabric]
	}
	add := func(check, object, detail, refs string) {
		w.exec("INSERT INTO zonemask_rows(check_id, object, detail, refs) VALUES(?,?,?,?)", check, object, detail, refs)
	}
	for _, hk := range order {
		h := hosts[hk]
		zmHostRows(h, byHBA, zoned, ports, maskedArrays, judged, add)
	}
}

// zmHostRows judges one host and adds its rows.
func zmHostRows(h *zmHost, byHBA map[string][]*zmUnit, zoned map[string]map[string]bool, ports map[string]zmPort,
	maskedArrays map[string]bool, judged func(string) bool, add func(check, object, detail, refs string)) {
	type arrKey struct{ platform, array string }
	// Masked side: per array, the units the host's HBAs are in.
	var unitOrder []*zmUnit
	unitHBAs := map[*zmUnit][]zmHBA{}
	for _, b := range h.hbas {
		for _, u := range byHBA[b.wwpn] {
			if unitHBAs[u] == nil {
				unitOrder = append(unitOrder, u)
			}
			unitHBAs[u] = append(unitHBAs[u], b)
		}
	}
	notZoned := map[arrKey][]*zmUnit{}
	oneFab := map[arrKey]map[string][]*zmUnit{} // array -> fabric with no zone -> units
	var arrays []arrKey
	seenArr := map[arrKey]bool{}
	for _, u := range unitOrder {
		ak := arrKey{u.platform, u.array}
		okFab := map[string]bool{} // fabric -> some masked HBA there is zoned to the unit's ports
		anyOK, canJudge := false, !u.unknown
		var fabs []string
		for _, b := range unitHBAs[u] {
			ok := b.unresolved // zones not fully known: take it as zoned
			for p := range zoned[b.wwpn] {
				if u.ports[p] {
					ok = true
					break
				}
			}
			if _, seen := okFab[b.fabric]; !seen {
				fabs = append(fabs, b.fabric)
			}
			okFab[b.fabric] = okFab[b.fabric] || ok
			anyOK = anyOK || ok
			canJudge = canJudge && judged(b.fabric)
		}
		if !seenArr[ak] {
			seenArr[ak] = true
			arrays = append(arrays, ak)
		}
		switch {
		case !anyOK && canJudge:
			notZoned[ak] = append(notZoned[ak], u)
		case anyOK:
			for _, f := range fabs {
				if f != "" && !okFab[f] && judged(f) {
					if oneFab[ak] == nil {
						oneFab[ak] = map[string][]*zmUnit{}
					}
					oneFab[ak][f] = append(oneFab[ak][f], u)
				}
			}
		}
	}
	for _, ak := range arrays {
		refs := "host:" + h.key + " " + zmArrayRef(ak.platform, ak.array)
		if us := notZoned[ak]; len(us) > 0 {
			add("masked_not_zoned", h.key+" "+ak.array,
				fmt.Sprintf("%s masked to it on %s %s (%s); no zone joins its HBAs to any of their ports", zmDevices(us), zmPlatform(ak.platform), ak.array, zmLabels(us)), refs)
		}
		for _, f := range sortedKeys(oneFab[ak]) {
			us := oneFab[ak][f]
			var hb []string
			for _, b := range h.hbas {
				if b.fabric == f {
					hb = append(hb, b.wwpn)
				}
			}
			add("masked_one_fabric", h.key+" "+ak.array+" fabric "+f,
				fmt.Sprintf("%s on %s %s (%s) reached on the other fabric only: fabric %s HBA %s is masked but zoned to none of their ports",
					zmDevices(us), zmPlatform(ak.platform), ak.array, zmLabels(us), f, strings.Join(hb, ", ")), refs+" fabric:"+f)
		}
	}

	// Zoned side: per fabric and array, HBAs zoned to an array whose masking holds none of them.
	type fk struct {
		fabric string
		arrKey
	}
	zonedTo := map[fk]map[string]bool{} // -> array ports
	hbasOn := map[fk][]string{}
	masked := map[fk]bool{}
	maskedOn := map[arrKey][]string{} // fabrics where the host is masked to the array
	for _, b := range h.hbas {
		if b.fabric == "" {
			continue // logged in nowhere: hba_not_logged_in tells
		}
		mine := map[arrKey]bool{}
		for _, u := range byHBA[b.wwpn] {
			ak := arrKey{u.platform, u.array}
			mine[ak] = true
			if !masked[fk{b.fabric, ak}] {
				maskedOn[ak] = append(maskedOn[ak], b.fabric)
			}
			masked[fk{b.fabric, ak}] = true
		}
		for p := range zoned[b.wwpn] {
			pi := ports[p]
			ak := arrKey{pi.platform, pi.array}
			if !maskedArrays[ak.platform+"/"+ak.array] {
				continue
			}
			k := fk{b.fabric, ak}
			if zonedTo[k] == nil {
				zonedTo[k] = map[string]bool{}
			}
			if len(hbasOn[k]) == 0 || hbasOn[k][len(hbasOn[k])-1] != b.wwpn {
				hbasOn[k] = append(hbasOn[k], b.wwpn)
			}
			zonedTo[k][pi.name] = true
		}
	}
	keys := make([]fk, 0, len(zonedTo))
	for k := range zonedTo {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].array != keys[j].array {
			return keys[i].array < keys[j].array
		}
		if keys[i].platform != keys[j].platform {
			return keys[i].platform < keys[j].platform
		}
		return keys[i].fabric < keys[j].fabric
	})
	for _, k := range keys {
		if masked[k] {
			continue
		}
		ps := sortedKeys(zonedTo[k])
		shown := ps
		if len(shown) > 4 {
			shown = shown[:4]
		}
		more := ""
		if len(ps) > len(shown) {
			more = fmt.Sprintf(" and %d more", len(ps)-len(shown))
		}
		what := "no masking view holds"
		if k.platform == "ontap" {
			what = "no FC igroup with a LUN map holds"
		}
		hint := ""
		var other []string
		for _, f := range maskedOn[k.arrKey] {
			if f != k.fabric {
				other = append(other, f)
			}
		}
		if len(other) > 0 {
			hint = fmt.Sprintf(" (its fabric %s HBA is masked: add this one, or remove the zone)", strings.Join(other, ", "))
		}
		add("zoned_not_masked", h.key+" "+k.array+" fabric "+k.fabric,
			fmt.Sprintf("fabric %s HBA %s zoned to %d port%s of %s %s (%s%s) but %s it%s",
				k.fabric, strings.Join(hbasOn[k], ", "), len(ps), zmS(len(ps)), zmPlatform(k.platform), k.array, strings.Join(shown, ", "), more, what, hint),
			"host:"+h.key+" "+zmArrayRef(k.platform, k.array)+" fabric:"+k.fabric)
	}
}

func zmS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func zmPlatform(p string) string {
	if p == "ontap" {
		return "NetApp"
	}
	return "PowerMax"
}

func zmArrayRef(platform, array string) string {
	if platform == "ontap" {
		return "ontap:" + array
	}
	return "array:" + array
}

func zmDevices(us []*zmUnit) string {
	n := 0
	ontap := false
	for _, u := range us {
		n += u.devices
		ontap = ontap || u.platform == "ontap"
	}
	word := "device"
	if ontap {
		word = "LUN"
	}
	return strconv.Itoa(n) + " " + word + zmS(n)
}

func zmLabels(us []*zmUnit) string {
	var ls []string
	for i, u := range us {
		if i == 3 {
			ls = append(ls, fmt.Sprintf("%d more", len(us)-3))
			break
		}
		ls = append(ls, u.label)
	}
	return strings.Join(ls, ", ")
}

// zmLIF is a NetApp FC LIF: its WWPN and the node it is on now.
type zmLIF struct{ cluster, svm, wwpn, node string }

// zmPowerMaxUnits is one unit per masking view of an array whose masking was
// read: its port group's FC ports, its storage group's devices, its initiator
// group's WWPNs. Views of an Ethernet port group (iSCSI, NVMe/TCP), with no
// device or with an initiator group whose members were not read are left out.
func zmPowerMaxUnits(w *writer) []*zmUnit {
	devs := map[string]int{}
	for _, r := range w.read(`SELECT v.array, g.sg, count(*) FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume
WHERE v.array IN (SELECT array FROM pmax_masking_read) GROUP BY 1, 2`, 3) {
		devs[r[0]+"\x00"+r[1]], _ = strconv.Atoi(r[2])
	}
	pg := map[string]map[string]bool{}
	pgUnknown := map[string]bool{}
	for _, r := range w.read("SELECT array, pg, COALESCE(wwpn, '') FROM pmax_pg_ports", 3) {
		k := r[0] + "\x00" + r[1]
		if pg[k] == nil {
			pg[k] = map[string]bool{}
		}
		if r[2] == "" {
			pgUnknown[k] = true
			continue
		}
		pg[k][r[2]] = true
	}
	ig := map[string]map[string]bool{}
	for _, r := range w.read("SELECT array, ig, wwpn FROM pmax_ig_wwpns", 3) {
		k := r[0] + "\x00" + r[1]
		if ig[k] == nil {
			ig[k] = map[string]bool{}
		}
		ig[k][r[2]] = true
	}
	var out []*zmUnit
	for _, r := range w.read(`SELECT mv.array, mv.name, mv.sg, mv.pg, mv.ig FROM pmax_mviews mv
WHERE mv.array IN (SELECT array FROM pmax_masking_read) AND mv.ig <> ''
  AND NOT EXISTS (SELECT 1 FROM pmax_pg_ip i WHERE i.array = mv.array AND i.pg = mv.pg)
ORDER BY mv.array, mv.name`, 5) {
		n := devs[r[0]+"\x00"+r[2]]
		pk, ik := r[0]+"\x00"+r[3], r[0]+"\x00"+r[4]
		if n == 0 || len(pg[pk]) == 0 || len(ig[ik]) == 0 {
			continue
		}
		out = append(out, &zmUnit{platform: "powermax", array: r[0], label: r[1] + " with " + r[3], devices: n,
			ports: pg[pk], unknown: pgUnknown[pk], inits: ig[ik]})
	}
	return out
}

// zmONTAPUnits is one unit per NetApp FC igroup and set of reporting nodes
// (Selective LUN Map): its LUNs are served only on the SVM's LIFs on those
// nodes. A LIF whose node is not known counts on every node. Portsets are not
// read: every LIF of the SVM on a reporting node counts. Clusters with no LUN
// map read are left out (unknown, not "masked to nothing").
func zmONTAPUnits(w *writer, lifs []zmLIF) []*zmUnit {
	inits := map[string]map[string]bool{} // cluster/svm/igroup -> HBA WWPNs
	for _, r := range w.read(`SELECT cluster, svm, igroup, initiator FROM ontap_igroups
WHERE initiator <> '' AND lower(protocol) NOT IN ('iscsi','nvme','nvme-tcp','nvme_tcp','nvme/tcp','nvmeof')`, 4) {
		k := r[0] + "\x00" + r[1] + "\x00" + r[2]
		if inits[k] == nil {
			inits[k] = map[string]bool{}
		}
		inits[k][kuparashit.NormWWPN(r[3])] = true
	}
	// igroup -> LUN -> reporting nodes
	nodes := map[string]map[string][]string{}
	var igOrder []string
	for _, r := range w.read("SELECT cluster, svm, igroup, volume || '/' || lun, node FROM ontap_lun_maps ORDER BY 1, 2, 3, 4, 5", 5) {
		k := r[0] + "\x00" + r[1] + "\x00" + r[2]
		if inits[k] == nil {
			continue
		}
		if nodes[k] == nil {
			nodes[k] = map[string][]string{}
			igOrder = append(igOrder, k)
		}
		nodes[k][r[3]] = append(nodes[k][r[3]], r[4])
	}
	svmLIFs := map[string][]zmLIF{}
	for _, l := range lifs {
		svmLIFs[l.cluster+"\x00"+l.svm] = append(svmLIFs[l.cluster+"\x00"+l.svm], l)
	}
	var out []*zmUnit
	for _, k := range igOrder {
		parts := strings.SplitN(k, "\x00", 3)
		bySet := map[string]int{}
		for _, ns := range nodes[k] {
			sort.Strings(ns)
			bySet[strings.Join(ns, ", ")]++
		}
		for _, set := range sortedKeys(bySet) {
			on := map[string]bool{}
			for _, n := range strings.Split(set, ", ") {
				on[n] = true
			}
			ports := map[string]bool{}
			for _, l := range svmLIFs[parts[0]+"\x00"+parts[1]] {
				if l.node == "" || on[l.node] || set == "" {
					ports[l.wwpn] = true
				}
			}
			if len(ports) == 0 {
				continue // no FC LIF known on those nodes: FC not served, or LIFs not read
			}
			label := "igroup " + parts[2]
			if set != "" {
				label += " on " + set
			}
			out = append(out, &zmUnit{platform: "ontap", array: parts[0], label: label, devices: bySet[set], ports: ports, inits: inits[k]})
		}
	}
	return out
}

// zoneMaskChecks read zonemask_rows (docs/checks.md, "Zoned vs masked").
var zoneMaskChecks = []Check{
	{ID: "masked_not_zoned", Area: "zoning", Severity: "crit", needs: "mask",
		Title: "Host masked to devices it is not zoned to",
		Why: "The array gives the host devices (masking view, or igroup and LUN map), but no zone joins any of the host's HBAs to a port " +
			"they are served on: the host cannot reach them. A new datastore or RDM on them will not show up, or a zone was removed.",
		Fix: "Zone the host's HBAs to the ports of the port group (PowerMax) or to LIFs on the LUN's reporting nodes (NetApp), on both fabrics; " +
			"or remove the masking if the host should not have them.",
		sql: `SELECT object, detail, refs FROM zonemask_rows WHERE check_id = 'masked_not_zoned'`},
	{ID: "masked_one_fabric", Area: "zoning", Severity: "warn", needs: "mask",
		Title: "Masked devices reached on one fabric only",
		Why: "The host's HBAs on both fabrics are masked to the devices, but only one fabric has a zone to their ports: " +
			"losing that fabric, or a switch reboot there, cuts the host off them.",
		Fix: "Add the missing zone on the named fabric (the HBA with the masked array ports, or LIFs on the reporting nodes).",
		sql: `SELECT object, detail, refs FROM zonemask_rows WHERE check_id = 'masked_one_fabric'`},
	{ID: "zoned_not_masked", Area: "zoning", Severity: "info", needs: "mask",
		Title: "Zone to an array that masks nothing to the host",
		Why: "The host's HBAs on this fabric are zoned to the array's ports, but no masking view (PowerMax) or FC igroup with a LUN map (NetApp) " +
			"holds them: a zone left over from a migration or a decommission, or an HBA missing from the initiator group.",
		Fix: "If the host's other fabric HBA is masked, add this HBA to the initiator group or igroup; otherwise check with the owner and remove the zone.",
		sql: `SELECT object, detail, refs FROM zonemask_rows WHERE check_id = 'zoned_not_masked'`},
}

func init() { Checks = append(Checks, zoneMaskChecks...) }
