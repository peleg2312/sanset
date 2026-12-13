package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// buildONTAP stores the ONTAP volumes and LUNs Harvest reports and links each
// LUN to the device ESXi sees (naa.600a0980 + the hex of its serial). A LUN
// no ESXi host sees gets a LUN row of its own (kind no_host), so the LUN list
// (?array=cluster) and the device page show it.
func buildONTAP(w *writer, st *Stats, inv *ontap.Inventory, lunID map[string]int64) {
	if inv == nil {
		return
	}
	if len(inv.Excluded) > 0 { // Settings > NetApp: kept off the LUN lists (lunWhere)
		naas := make([]string, len(inv.Excluded))
		for i, e := range inv.Excluded {
			naas[i] = e.NAA
		}
		b, _ := json.Marshal(naas)
		w.exec("INSERT INTO meta(key,value) VALUES(?,?)", MetaNetAppExcluded, string(b))
	}
	for _, v := range inv.Volumes {
		w.exec("INSERT OR IGNORE INTO ontap_volumes(cluster,svm,name,aggr,node,type,size_bytes) VALUES(?,?,?,?,?,?,?)",
			v.Cluster, v.SVM, v.Name, nullable(v.Aggr), nullable(v.Node), nullable(v.Type), v.SizeBytes)
	}
	for _, l := range inv.LIFs {
		if ww := ontap.NormWWPN(l.WWPN); ww != "" {
			w.exec("INSERT OR IGNORE INTO ontap_lifs(wwpn,cluster,svm,name,home_node,home_port,state,node,port) VALUES(?,?,?,?,?,?,?,?,?)",
				ww, l.Cluster, l.SVM, l.Name, nullable(l.HomeNode), nullable(l.HomePort), nullable(l.State), nullable(l.Node), nullable(l.Port))
			st.ONTAPLIFs++
		}
	}
	for _, g := range inv.Igroups {
		if len(g.Initiators) == 0 { // an empty group still says the SVM has igroups
			w.exec("INSERT INTO ontap_igroups(cluster,svm,igroup,protocol,initiator) VALUES(?,?,?,?,?)", g.Cluster, g.SVM, g.Name, g.Protocol, "")
		}
		for _, in := range g.Initiators {
			w.exec("INSERT INTO ontap_igroups(cluster,svm,igroup,protocol,initiator) VALUES(?,?,?,?,?)", g.Cluster, g.SVM, g.Name, g.Protocol, in)
		}
	}
	for _, m := range inv.LunMaps {
		for _, n := range m.Nodes {
			w.exec("INSERT INTO ontap_lun_maps(cluster,svm,volume,lun,igroup,node) VALUES(?,?,?,?,?,?)", m.Cluster, m.SVM, m.Volume, m.LUN, m.Igroup, n)
		}
	}
	own := map[string]bool{} // rows added here: not seen by ESXi
	for i, l := range inv.LUNs {
		var lun any
		naa := l.NAA()
		if id, ok := lunID[naa]; ok && naa != "" {
			lun = id
			if !own[naa] {
				st.ONTAPLinked++
			}
		} else if naa != "" {
			id := int64(len(lunID) + 1)
			lunID[naa], own[naa] = id, true
			w.exec("INSERT INTO luns(id,naa,kind,rdm_no_hosts,host_count,datastore_count,rdm_vm_count) VALUES(?,?,?,0,0,0,0)", id, naa, KindNoHost)
			st.LUNs++
			lun = id
		} else if l.Cluster != "" && l.Name != "" {
			// No serial from Harvest (its lun template has no serial label):
			// the LUN still gets a row of its own, keyed by cluster, SVM,
			// volume and name, so the LUN list shows it. Who uses it is not
			// known (no NAA to match the hosts' devices), so not "no host".
			key := ONTAPKey(l.Cluster, l.SVM, l.Volume, l.Name)
			if _, dup := lunID[key]; !dup {
				id := int64(len(lunID) + 1)
				lunID[key], own[key] = id, true
				w.exec("INSERT INTO luns(id,naa,kind,rdm_no_hosts,host_count,datastore_count,rdm_vm_count) VALUES(?,?,?,0,0,0,0)", id, key, KindNoNAA)
				st.LUNs++
				st.ONTAPNoNAA++
				lun = id
			}
		}
		w.exec("INSERT OR IGNORE INTO ontap_luns(id,cluster,svm,volume,name,node,serial,size_bytes,lun_id) VALUES(?,?,?,?,?,?,?,?,?)",
			int64(i+1), l.Cluster, l.SVM, l.Volume, l.Name, nullable(l.Node), nullable(l.SerialHex), l.SizeBytes, lun)
		st.ONTAPLUNs++
	}
	linkNamespaces(w, st, inv, lunID, len(inv.LUNs), own)
}

// linkNamespaces stores the NVMe namespaces (ontap_namespaces, and
// ontap_luns so every NetApp page finds them) and links each to the ESXi
// device eui.<hex> by the first of its candidate ids (ontap.Namespace.Forms)
// that a host or datastore lists. A namespace no host lists gets a row of its
// own keyed like a LUN without a serial (who uses it is not known). One issue
// says how many were linked and by which form, so a site sees which of the
// forms ONTAP uses (not documented) worked.
func linkNamespaces(w *writer, st *Stats, inv *ontap.Inventory, lunID map[string]int64, base int, own map[string]bool) {
	if len(inv.Namespaces) == 0 {
		return
	}
	forms := map[string]int{}
	linked := 0
	for i, n := range inv.Namespaces {
		var lun any
		form := ""
		for _, f := range n.Forms() {
			// "eui.", or "naa." for a bare id (NormNAA writes bare hex as naa.<hex>).
			if id, ok := lunID["eui."+f.Hex]; ok {
				lun, form = id, f.Form
				break
			}
			if id, ok := lunID["uuid."+f.Hex]; ok && len(f.Hex) == 32 { // ESXi 8 lists some namespaces as uuid.<hex>
				lun, form = id, f.Form+", uuid. id"
				break
			}
			if id, ok := lunID["naa."+f.Hex]; ok && len(f.Hex) == 32 {
				lun, form = id, f.Form+", bare id"
				break
			}
		}
		if lun == nil {
			key := ONTAPKey(n.Cluster, n.SVM, n.Volume, n.Name)
			if _, dup := lunID[key]; !dup {
				id := int64(len(lunID) + 1)
				lunID[key], own[key] = id, true
				w.exec("INSERT INTO luns(id,naa,kind,rdm_no_hosts,host_count,datastore_count,rdm_vm_count) VALUES(?,?,?,0,0,0,0)", id, key, KindNoNAA)
				st.LUNs++
				st.ONTAPNoNAA++
				lun = id
			}
		} else {
			linked++
			forms[form]++
		}
		w.exec("INSERT OR IGNORE INTO ontap_luns(id,cluster,svm,volume,name,node,serial,size_bytes,lun_id) VALUES(?,?,?,?,?,?,?,?,?)",
			int64(base+i+1), n.Cluster, n.SVM, n.Volume, n.Name, nullable(n.Node), nullable(strings.ReplaceAll(n.UUID, "-", "")), n.SizeBytes, lun)
		w.exec("INSERT OR IGNORE INTO ontap_namespaces(cluster,svm,volume,name,uuid,nsid,subsystem,form,lun_id) VALUES(?,?,?,?,?,?,?,?,?)",
			n.Cluster, n.SVM, n.Volume, n.Name, n.UUID, n.NSID, n.Subsystem, form, lun)
		st.ONTAPNamespaces++
	}
	st.ONTAPNSLinked = linked
	ks := make([]string, 0, len(forms))
	for f, c := range forms {
		ks = append(ks, fmt.Sprintf("%s %d", f, c))
	}
	sort.Strings(ks)
	msg := fmt.Sprintf("%d NVMe namespaces from Harvest, %d linked to an ESXi eui.* device", len(inv.Namespaces), linked)
	if len(ks) > 0 {
		msg += " (by " + strings.Join(ks, ", ") + ")"
	}
	if linked < len(inv.Namespaces) {
		msg += fmt.Sprintf("; %d not linked: no host lists an eui.* id built from their UUID or NGUID", len(inv.Namespaces)-linked)
	}
	w.issue("nvme_namespaces", "", "", msg)
}

// KindNoNAA marks a NetApp LUN Harvest reports without a serial: SANset
// cannot tell which host devices it is, so who uses it is not known.
const KindNoNAA = "no_naa"

// ontapKeyPrefix starts the id of a NetApp LUN without a serial (ONTAPKey).
const ontapKeyPrefix = "ontap."

// ONTAPKey is the LUN list id of a NetApp LUN Harvest reports without a
// serial: "ontap.<cluster>:<svm>:<volume>:<lun>" (names repeat across
// clusters and SVMs, so every part is in it).
func ONTAPKey(cluster, svm, volume, lun string) string {
	return ontapKeyPrefix + cluster + ":" + svm + ":" + volume + ":" + lun
}

// IsONTAPKey reports whether id is an ONTAPKey, not a device NAA.
func IsONTAPKey(id string) bool { return strings.HasPrefix(id, ontapKeyPrefix) }

// addLUNText stores, per LUN, the NetApp cluster or PowerFlex system behind
// it (sys) and its volume (vol: "svm/volume/lun" on NetApp, the volume name
// on PowerFlex), and q: the lower-case text the LUN list's filter matches
// (NAA, array, device ids and names, storage groups, datastores, sys, vol).
// Run after addCounts (it reads pm_array).
func addLUNText(w *writer) {
	for _, q := range []string{
		"ALTER TABLE luns ADD COLUMN sys TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE luns ADD COLUMN vol TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE luns ADD COLUMN q TEXT NOT NULL DEFAULT ''",
		`UPDATE luns AS l SET
  sys = COALESCE((SELECT o.cluster FROM ontap_luns o WHERE o.lun_id = l.id ORDER BY o.id LIMIT 1),
                 (SELECT f.system FROM pflex_volumes f WHERE f.lun_id = l.id ORDER BY f.id LIMIT 1), ''),
  vol = COALESCE((SELECT o.svm || '/' || o.volume || '/' || o.name FROM ontap_luns o WHERE o.lun_id = l.id ORDER BY o.id LIMIT 1),
                 (SELECT f.name FROM pflex_volumes f WHERE f.lun_id = l.id ORDER BY f.id LIMIT 1), '')
WHERE EXISTS (SELECT 1 FROM ontap_luns o WHERE o.lun_id = l.id) OR EXISTS (SELECT 1 FROM pflex_volumes f WHERE f.lun_id = l.id)`,
		// VAST block volumes: the cluster and the volume name (its metric labels).
		`UPDATE luns AS l SET
  sys = (SELECT x.cluster FROM vast_volumes x WHERE x.lun_id = l.id ORDER BY x.id LIMIT 1),
  vol = (SELECT x.name FROM vast_volumes x WHERE x.lun_id = l.id ORDER BY x.id LIMIT 1)
WHERE l.sys = '' AND EXISTS (SELECT 1 FROM vast_volumes x WHERE x.lun_id = l.id)`,
		`UPDATE luns AS l SET q = lower(l.naa || ' ' || l.pm_array || ' ' || l.sys || ' ' || l.vol || ' ' ||
  COALESCE((SELECT group_concat(m.dev_id || ' ' || COALESCE(m.name,''), ' ') FROM pmax_volumes m WHERE m.lun_id = l.id), '') || ' ' ||
  COALESCE((SELECT group_concat(g.sg, ' ') FROM pmax_volumes m JOIN pmax_vol_sgs g ON g.volume = m.id WHERE m.lun_id = l.id), '') || ' ' ||
  COALESCE((SELECT group_concat(d.name, ' ') FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id WHERE dd.naa = l.naa), ''))`,
		"CREATE INDEX luns_sys ON luns(sys, naa)",
	} {
		w.exec(q)
	}
}

// bareID is a device id without its "naa." or "eui." prefix, so a search
// for the hex alone finds it.
func bareID(id string) string {
	if i := strings.IndexByte(id, '.'); i >= 0 {
		return id[i+1:]
	}
	return id
}

// serialTails are the short forms people use for a PowerMax serial
// ("000120000020"): the last 4 digits, as the UI shows it ("…0020"), and people type it,
// the last 3 (the SID), and the serial without its leading zeros.
func serialTails(serial string) string {
	if len(serial) < 9 || strings.Trim(serial, "0123456789") != "" {
		return ""
	}
	return serial[len(serial)-4:] + " " + serial[len(serial)-3:] + " " + strings.TrimLeft(serial, "0")
}

// bareWWPNs are the WWPNs without colons, as some tools print them.
func bareWWPNs(ws []string) []string {
	out := make([]string, 0, len(ws))
	for _, w := range ws {
		out = append(out, strings.ReplaceAll(w, ":", ""))
	}
	return out
}

// read runs q inside the build and returns its rows as strings.
func (w *writer) read(q string, cols int) [][]string {
	if w.err != nil {
		return nil
	}
	rows, err := w.tx.QueryContext(w.ctx, q)
	if err != nil {
		w.err = err
		return nil
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		r := make([]sql.NullString, cols)
		dst := make([]any, cols)
		for i := range r {
			dst[i] = &r[i]
		}
		if err := rows.Scan(dst...); err != nil {
			w.err = err
			return nil
		}
		s := make([]string, cols)
		for i, x := range r {
			s[i] = x.String
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		w.err = err
	}
	return out
}

func lunPage(naa string) string { return "/luns/" + url.PathEscape(naa) }

func lunList(kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return "/luns?" + v.Encode()
}

// objPage is an object page's address (internal/api/obj.go): /o/<kind>?k=v...
func objPage(kind string, kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			v.Set(kv[i], kv[i+1])
		}
	}
	return "/o/" + kind + "?" + v.Encode()
}

// arrayPage is an array's own page (PowerMax, PowerFlex system or ONTAP cluster).
func arrayPage(name, platform string) string {
	return "/arrays/" + url.PathEscape(name) + "?" + url.Values{"platform": {platform}}.Encode()
}

// pmaxDirector is the director of a PowerMax port name: "FA-1D:4" -> "FA-1D".
func pmaxDirector(port string) string {
	if i := strings.LastIndex(port, ":"); i > 0 {
		return port[:i]
	}
	return ""
}

func portPage(sw, port string) string {
	return "/fabric/" + url.PathEscape(sw) + "?" + url.Values{"port": {port}}.Encode()
}

// searchRows adds the search rows of every SAN object beyond VMs, hosts,
// datastores and PVCs: devices (by NAA and by array device id), storage
// groups, arrays and clusters, switches and switch ports, array target
// ports, PowerFlex volumes and NetApp SVMs, volumes and LUNs. Run last.
// For these kinds ref is the UI page the hit opens; names repeat across
// arrays, so place says where each one lives.
func searchRows(w *writer) {
	// LUNs, with the array and device behind them.
	for _, r := range w.read(`SELECT l.naa, l.kind, l.pm_array, l.sys, l.vol,
  COALESCE((SELECT m.dev_id FROM pmax_volumes m WHERE m.lun_id = l.id ORDER BY m.id LIMIT 1), ''),
  EXISTS(SELECT 1 FROM ontap_luns o WHERE o.lun_id = l.id),
  EXISTS(SELECT 1 FROM vast_volumes x WHERE x.lun_id = l.id) FROM luns l ORDER BY l.id`, 8) {
		naa, kind, arr, sys, vol, dev := r[0], r[1], r[2], r[3], r[4], r[5]
		onta := r[6] == "1" // an NVMe namespace is eui.*, not naa.600a0980
		place := ""
		switch {
		case arr != "":
			place = "PowerMax " + arr + " · " + dev
		case sys != "" && (onta || strings.HasPrefix(naa, ontap.NAAPrefix)):
			place = "NetApp " + sys + " · " + vol
		case sys != "" && r[7] == "1": // a VAST block volume (sys = its cluster)
			place = "VAST " + sys + " · " + vol
		case sys != "":
			place = "PowerFlex " + sys + " · " + vol
		}
		w.searchAt("lun", naa, naa, kind+" "+bareID(naa), place)
	}
	// PowerMax devices by id ("0093C"), storage groups and arrays.
	for _, r := range w.read(`SELECT m.array, m.dev_id, COALESCE(m.name,''), COALESCE(l.naa,'') FROM pmax_volumes m LEFT JOIN luns l ON l.id = m.lun_id ORDER BY m.id`, 4) {
		ref := lunList("array", r[0])
		if r[3] != "" {
			ref = lunPage(r[3])
		}
		// The array serial too, so "000120000001 0093C" finds the one device.
		w.searchAt("device", ref, r[1], r[2]+" "+r[0], "PowerMax "+r[0])
	}
	for _, r := range w.read(`SELECT DISTINCT m.array, g.sg FROM pmax_vol_sgs g JOIN pmax_volumes m ON m.id = g.volume ORDER BY 1, 2`, 2) {
		w.searchAt("sg", objPage("pmax-sg", "array", r[0], "sg", r[1]), r[1], "", "PowerMax "+r[0])
	}
	// PowerMax masking views and initiator groups (hosts and host groups).
	for _, r := range w.read(`SELECT array, name, sg FROM pmax_mviews ORDER BY 1, 2`, 3) {
		w.searchAt("mview", objPage("pmax-mview", "array", r[0], "name", r[1]), r[1], r[2], "PowerMax "+r[0]+" · masking view")
	}
	for _, r := range w.read(`SELECT DISTINCT array, ig FROM pmax_mviews WHERE ig <> '' UNION SELECT DISTINCT array, ig FROM pmax_ig_wwpns ORDER BY 1, 2`, 2) {
		w.searchAt("pmax_ig", objPage("pmax-ig", "array", r[0], "ig", r[1]), r[1], "", "PowerMax "+r[0]+" · initiator group")
	}
	for _, r := range w.read(`SELECT array, min(source) FROM pmax_volumes GROUP BY array ORDER BY array`, 2) {
		w.searchAt("array", arrayPage(r[0], PlatPowerMax), r[0], r[1]+" "+serialTails(r[0]), "PowerMax · "+r[1])
	}
	for _, r := range w.read(`SELECT system, min(source), min(system_id) FROM pflex_volumes GROUP BY system ORDER BY system`, 3) {
		w.searchAt("array", arrayPage(r[0], PlatPowerFlex), r[0], r[1]+" "+r[2], "PowerFlex")
	}
	// PowerFlex volumes.
	for _, r := range w.read(`SELECT f.system, f.name, COALESCE(f.pool,''), COALESCE(l.naa,''), f.vol_id FROM pflex_volumes f LEFT JOIN luns l ON l.id = f.lun_id ORDER BY f.id`, 5) {
		w.searchAt("pfvol", objPage("pflex-volume", "system", r[0], "volume", r[1]), r[1], r[4]+" "+r[2], "PowerFlex "+r[0]+" · "+r[2])
	}
	// VAST views (by path and by name) and block volumes: their own pages.
	for _, r := range w.read(`SELECT cluster, path, COALESCE(name,''), COALESCE(tenant,'') FROM vast_views ORDER BY cluster, path`, 4) {
		name, extra := r[1], "view "+r[3]
		if r[2] != "" && r[2] != r[1] {
			name, extra = r[2], r[1]+" "+extra
		}
		w.searchAt("vast_view", objPage("vast-view", "cluster", r[0], "view", r[1]), name, extra, "VAST "+r[0]+" · view")
	}
	for _, r := range w.read(`SELECT cluster, name, vol_id, COALESCE(view,''), COALESCE(nguid,'') FROM vast_volumes ORDER BY cluster, name`, 5) {
		place := "VAST " + r[0]
		if r[3] != "" {
			place += " · " + r[3]
		}
		w.searchAt("vast_volume", objPage("vast-volume", "cluster", r[0], "volume", r[1]), r[1], r[2]+" "+r[4], place)
	}
	// PowerFlex storage pools and SDSs: their own pages.
	for _, r := range w.read(`SELECT system, name FROM pflex_pools ORDER BY system, name`, 2) {
		w.searchAt("pfpool", objPage("pflex-pool", "system", r[0], "pool", r[1]), r[1], "pool", "PowerFlex "+r[0])
	}
	for _, r := range w.read(`SELECT system, name FROM pflex_sds ORDER BY system, name`, 2) {
		w.searchAt("sds", objPage("pflex-sds", "system", r[0], "sds", r[1]), r[1], "sds", "PowerFlex "+r[0])
	}
	// PowerFlex protection domains and clients (SDCs): their own pages too.
	for _, r := range w.read(`SELECT DISTINCT system, name FROM pflex_pds ORDER BY system, name`, 2) {
		w.searchAt("pfpd", objPage("pflex-pd", "system", r[0], "pd", r[1]), r[1], "protection domain", "PowerFlex "+r[0])
	}
	for _, r := range w.read(`SELECT system, name, COALESCE(ips,'') FROM pflex_sdcs ORDER BY system, name`, 3) {
		w.searchAt("sdc", objPage("pflex-sdc", "system", r[0], "sdc", r[1]), r[1], "sdc "+strings.ReplaceAll(r[2], ",", " "), "PowerFlex "+r[0])
	}
	// Switches, their ports (with the WWPNs logged in) and array target ports.
	for _, r := range w.read(`SELECT name, fabric FROM switches ORDER BY name`, 2) {
		w.searchAt("switch", "/fabric/"+url.PathEscape(r[0]), r[0], "", "Fabric "+r[1])
	}
	for _, r := range w.read(`SELECT p.switch, p.port, COALESCE((SELECT pf.fabric FROM port_fabrics pf WHERE pf.switch = p.switch AND pf.port = p.port), s.fabric), COALESCE((SELECT group_concat(l.wwpn, ' ') FROM fabric_logins l WHERE l.switch = p.switch AND l.port = p.port), '')
FROM switch_ports p JOIN switches s ON s.name = p.switch ORDER BY p.switch, p.port`, 4) {
		ws := strings.Fields(r[3])
		w.searchAt("port", portPage(r[0], r[1]), r[0]+" "+r[1], strings.Join(append(ws, bareWWPNs(ws)...), " "), "Fabric "+r[2])
	}
	// PowerMax front-end ports open their own page; the switch port they log
	// in on is a second hit. Directors ("FA-1D") from the port names.
	dirs := map[[2]string]bool{}
	var dirList [][2]string
	for _, r := range w.read(`SELECT pp.array, pp.port, pp.wwpn, COALESCE(h.switch,''), COALESCE(h.port,'') FROM pmax_ports pp LEFT JOIN wwpn_hop h ON h.wwpn = pp.wwpn ORDER BY 1, 2`, 5) {
		place := "PowerMax " + r[0]
		if r[3] != "" {
			place += " · " + r[3] + " " + r[4]
		}
		w.searchAt("feport", objPage("pmax-port", "array", r[0], "port", r[1]), r[1], r[2]+" "+strings.ReplaceAll(r[2], ":", ""), place)
		if r[3] != "" {
			w.searchAt("port", portPage(r[3], r[4]), r[1], r[3]+" "+r[4], "PowerMax "+r[0]+" "+r[1]+" logs in on "+r[3]+" "+r[4])
		}
		if d := pmaxDirector(r[1]); d != "" && !dirs[[2]string{r[0], d}] {
			dirs[[2]string{r[0], d}] = true
			dirList = append(dirList, [2]string{r[0], d})
		}
	}
	for _, d := range dirList {
		w.searchAt("director", objPage("pmax-director", "array", d[0], "director", d[1]), d[1], "director", "PowerMax "+d[0])
	}
	// PowerMax port groups: no page of their own; a hit opens a masking view
	// that uses it (its ports are listed there, each linked).
	for _, r := range w.read(`SELECT array, pg, min(name) FROM pmax_mviews WHERE pg <> '' GROUP BY array, pg ORDER BY 1, 2`, 3) {
		w.searchAt("pmax_pg", objPage("pmax-mview", "array", r[0], "name", r[2]), r[1], "port group "+r[2], "PowerMax "+r[0]+" · port group, in masking view "+r[2])
	}
	// MDS zones (active zone sets). With NetApp clusters left out (Settings >
	// NetApp), a zone whose NetApp target (OUI 00:a0:98) is no longer known
	// leads only to the excluded cluster: it is left out of search too.
	zoneSQL := `SELECT fabric, COALESCE(vsan,0), site, name FROM zones ORDER BY fabric, vsan, name`
	if len(w.read(`SELECT 1 FROM meta WHERE key = '`+MetaNetAppExcluded+`'`, 1)) > 0 {
		zoneSQL = `SELECT fabric, COALESCE(vsan,0), site, name FROM zones z WHERE NOT EXISTS (SELECT 1 FROM zone_members m
  WHERE m.zone_id = z.id AND substr(lower(m.wwpn), 7, 8) = '00:a0:98' AND m.wwpn NOT IN (SELECT wwpn FROM ontap_lifs)) ORDER BY fabric, vsan, name`
	}
	for _, r := range w.read(zoneSQL, 4) {
		place := "Fabric " + r[0] + " · VSAN " + r[1]
		if r[2] != "" {
			place += " · " + r[2]
		}
		w.searchAt("zone", objPage("mds-zone", "fabric", r[0], "fsite", r[2], "vsan", r[1], "name", r[3]), r[3], "zone", place)
	}
	// Target WWPNs (array ports: PowerMax, NetApp LIFs, others) where they log in.
	for _, r := range w.read(`SELECT h.wwpn, h.switch, h.port, COALESCE((SELECT pp.array || ' ' || pp.port FROM pmax_ports pp WHERE pp.wwpn = h.wwpn LIMIT 1), ''),
  COALESCE((SELECT na.cluster || ' ' || na.svm || ' ' || na.name FROM ontap_lifs na WHERE na.wwpn = h.wwpn), '')
FROM wwpn_hop h WHERE NOT EXISTS (SELECT 1 FROM hbas b WHERE b.wwpn = h.wwpn) ORDER BY h.wwpn`, 5) {
		what := map[string]string{"powermax": "PowerMax", "netapp": "NetApp"}[wwpnVendor(r[0])]
		extra := r[3]
		switch {
		case r[3] != "":
			what = "PowerMax " + r[3]
		case r[4] != "": // the ONTAP FC LIF Harvest lists: "NetApp ntap-01 svm_san1 lif_fc_1a"
			what, extra = "NetApp "+r[4], r[4]
		}
		w.searchAt("target", portPage(r[1], r[2]), r[0], strings.ReplaceAll(r[0], ":", "")+" "+extra, strings.TrimPrefix(what+" · "+r[1]+" "+r[2], " · "))
	}
	// ONTAP FC LIFs by name, also those logged in to no polled switch.
	for _, r := range w.read(`SELECT na.wwpn, na.cluster, na.svm, na.name, COALESCE(na.home_node,''), COALESCE(na.home_port,''), COALESCE(h.switch,''), COALESCE(h.port,'')
FROM ontap_lifs na LEFT JOIN wwpn_hop h ON h.wwpn = na.wwpn ORDER BY 2, 3, 4`, 8) {
		ref, place := objPage("netapp-lif", "cluster", r[1], "svm", r[2], "lif", r[3]), "NetApp "+r[1]+" · "+r[2]
		if r[6] != "" {
			place += " · " + r[6] + " " + r[7]
		}
		w.searchAt("lif", ref, r[3], r[0]+" "+strings.ReplaceAll(r[0], ":", "")+" "+r[4]+" "+r[5], place)
	}
	// NetApp initiator groups.
	for _, r := range w.read(`SELECT DISTINCT cluster, svm, igroup FROM ontap_igroups ORDER BY 1, 2, 3`, 3) {
		w.searchAt("igroup", objPage("netapp-igroup", "cluster", r[0], "svm", r[1], "igroup", r[2]), r[2], "", "NetApp "+r[0]+" · "+r[1])
	}
	// NetApp: clusters, SVMs, volumes and LUNs. Every LUN with a serial has
	// a LUN row (buildONTAP), so the hits open the LUN list of the cluster,
	// filtered; a volume with no LUN shows there under "Volumes with no LUN".
	for _, r := range w.read(`SELECT cluster FROM ontap_volumes UNION SELECT cluster FROM ontap_luns ORDER BY 1`, 1) {
		w.searchAt("array", arrayPage(r[0], PlatONTAP), r[0], "ontap", "NetApp cluster")
	}
	for _, r := range w.read(`SELECT cluster, svm FROM ontap_volumes UNION SELECT cluster, svm FROM ontap_luns ORDER BY 1, 2`, 2) {
		w.searchAt("svm", objPage("netapp-svm", "cluster", r[0], "svm", r[1]), r[1], "", "NetApp "+r[0])
	}
	for _, r := range w.read(`SELECT cluster, svm, name, COALESCE(aggr,'') FROM ontap_volumes ORDER BY 1, 2, 3`, 4) {
		w.searchAt("ontap_volume", objPage("netapp-volume", "cluster", r[0], "svm", r[1], "volume", r[2]), r[2], r[3], "NetApp "+r[0]+" · "+r[1])
	}
	// Aggregates and nodes: their own pages.
	for _, r := range w.read(`SELECT DISTINCT cluster, aggr, COALESCE(node,'') FROM ontap_volumes WHERE COALESCE(aggr,'') != '' ORDER BY 1, 2`, 3) {
		w.searchAt("aggr", objPage("netapp-aggr", "cluster", r[0], "aggr", r[1]), r[1], r[2], "NetApp "+r[0]+" · "+r[2])
	}
	for _, r := range w.read(`SELECT DISTINCT cluster, node FROM ontap_volumes WHERE COALESCE(node,'') != '' ORDER BY 1, 2`, 2) {
		w.searchAt("netapp_node", objPage("netapp-node", "cluster", r[0], "node", r[1]), r[1], "", "NetApp "+r[0])
	}
	for _, r := range w.read(`SELECT o.cluster, o.svm, o.volume, o.name, COALESCE(o.serial,''), COALESCE(l.naa,'') FROM ontap_luns o LEFT JOIN luns l ON l.id = o.lun_id ORDER BY o.id`, 6) {
		ref := lunList("array", r[0], "q", r[1]+"/"+r[2]+"/")
		if r[5] != "" {
			ref = lunPage(r[5])
		}
		w.searchAt("ontap_lun", ref, r[3], r[4], "NetApp "+r[0]+" · "+r[1]+"/"+r[2])
	}
}

// NALUN is the NetApp ONTAP LUN behind a device, from Harvest's labels.
type NALUN struct {
	Cluster, SVM, Volume, LUN, Node string
	SizeBytes                       int64
	Aggr                            string // the volume's aggregate
	// NVMe: the device is an NVMe namespace (NVMe/FC or NVMe/TCP), LUN is its name.
	NVMe bool `json:",omitempty"`
	// Igroups are the initiator groups it is mapped to (LUN page only).
	Igroups []string `json:",omitempty"`
}

// netappLUNs returns the ONTAP LUN behind each NAA that Harvest reports.
func (s *Snapshot) netappLUNs(ctx context.Context, naas []string) (map[string]*NALUN, error) {
	out := map[string]*NALUN{}
	var keys []string
	for _, n := range naas {
		// eui.* (or bare hex, naa.<hex>): maybe an NVMe namespace Harvest lists; the join finds none for others.
		if NetAppSerial(n) != "" || IsONTAPKey(n) || euiLike(n) {
			keys = append(keys, n)
		}
	}
	nvme := "0"
	if s.hasTable(ctx, "ontap_namespaces") {
		nvme = "EXISTS(SELECT 1 FROM ontap_namespaces ns WHERE ns.cluster = o.cluster AND ns.svm = o.svm AND ns.volume = o.volume AND ns.name = o.name)"
	}
	err := s.eachIn(ctx, `SELECT l.naa, o.cluster, o.svm, o.volume, o.name, COALESCE(o.node,''), COALESCE(o.size_bytes,0), COALESCE(v.aggr,''), `+nvme+`
FROM luns l JOIN ontap_luns o ON o.lun_id = l.id LEFT JOIN ontap_volumes v ON v.cluster = o.cluster AND v.svm = o.svm AND v.name = o.volume
WHERE l.naa IN (%s) ORDER BY l.naa, o.id`, keys, func(rs *sql.Rows) error {
		var naa string
		var v NALUN
		if err := rs.Scan(&naa, &v.Cluster, &v.SVM, &v.Volume, &v.LUN, &v.Node, &v.SizeBytes, &v.Aggr, &v.NVMe); err != nil {
			return err
		}
		if out[naa] == nil {
			out[naa] = &v
		}
		return nil
	})
	return out, err
}

// ONTAPClusters lists the NetApp clusters Harvest reports, sorted.
func (s *Snapshot) ONTAPClusters(ctx context.Context) ([]string, error) {
	var out []string
	err := s.each(ctx, "SELECT cluster FROM ontap_volumes UNION SELECT cluster FROM ontap_luns ORDER BY 1", func(rs *sql.Rows) error {
		var c string
		if err := rs.Scan(&c); err != nil {
			return err
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

// ONTAPVol is an ONTAP volume with no LUN in the LUN list: a NAS volume, or
// one whose LUNs Harvest reports without a serial.
type ONTAPVol struct {
	Cluster, SVM, Name, Aggr, Type string
	SizeBytes                      int64
}

// ONTAPVolumesNoLUN lists cluster's volumes with no LUN row, by SVM and name,
// at most limit; q filters on "svm/volume/" (case-insensitive). total counts
// every match.
func (s *Snapshot) ONTAPVolumesNoLUN(ctx context.Context, cluster, q string, limit int) (out []ONTAPVol, total int, err error) {
	const where = ` FROM ontap_volumes v WHERE v.cluster = ?1 AND lower(v.svm || '/' || v.name || '/') LIKE ?2 ESCAPE '\'
  AND NOT EXISTS (SELECT 1 FROM ontap_luns o WHERE o.cluster = v.cluster AND o.svm = v.svm AND o.volume = v.name AND o.lun_id IS NOT NULL)`
	like := "%" + likeEscape(strings.ToLower(strings.TrimSpace(q))) + "%"
	if err := s.db.QueryRowContext(ctx, "SELECT count(*)"+where, cluster, like).Scan(&total); err != nil {
		return nil, 0, err
	}
	err = s.each(ctx, "SELECT v.cluster, v.svm, v.name, COALESCE(v.aggr,''), COALESCE(v.type,''), COALESCE(v.size_bytes,0)"+where+
		" ORDER BY v.svm, v.name LIMIT ?3", func(rs *sql.Rows) error {
		var v ONTAPVol
		if err := rs.Scan(&v.Cluster, &v.SVM, &v.Name, &v.Aggr, &v.Type, &v.SizeBytes); err != nil {
			return err
		}
		out = append(out, v)
		return nil
	}, cluster, like, limit)
	return out, total, err
}

// NetAppLUNs returns the ONTAP LUN behind each NAA that Harvest reports.
func (s *Snapshot) NetAppLUNs(ctx context.Context, naas []string) (map[string]*NALUN, error) {
	return s.netappLUNs(ctx, naas)
}

// SplitAggrs splits Harvest's volume_labels aggr label into aggregate names:
// a FlexGroup carries all of its aggregates in one label ("a1,a2").
func SplitAggrs(aggr string) []string {
	var out []string
	for _, a := range strings.Split(aggr, ",") {
		if a = strings.TrimSpace(a); a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// MetaNetAppExcluded is the meta key holding the NAAs (a JSON list) of the
// LUNs of NetApp clusters and SVMs left out on Settings > NetApp.
const MetaNetAppExcluded = "netapp_excluded"

// notExcludedSQL keeps a LUN list off the excluded NetApp LUNs. A snapshot
// without the key (built before, or nothing excluded) excludes nothing.
const notExcludedSQL = "l.naa NOT IN (SELECT value FROM json_each(COALESCE((SELECT value FROM meta WHERE key = '" + MetaNetAppExcluded + "'), '[]')))"

// ONTAPClusterSVMs lists every NetApp cluster and SVM in the snapshot
// (volumes, LUNs and FC LIFs, stale clusters kept included), for Settings >
// NetApp: [cluster, svm] pairs, svm "" for a cluster with none.
func (s *Snapshot) ONTAPClusterSVMs(ctx context.Context) ([][2]string, error) {
	var out [][2]string
	err := s.each(ctx, "SELECT cluster, svm FROM ontap_volumes UNION SELECT cluster, svm FROM ontap_luns UNION SELECT cluster, svm FROM ontap_lifs ORDER BY 1, 2", func(rs *sql.Rows) error {
		var c, v string
		if err := rs.Scan(&c, &v); err != nil {
			return err
		}
		out = append(out, [2]string{c, v})
		return nil
	})
	return out, err
}
