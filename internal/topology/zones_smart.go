package topology

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Smart zoning and fcalias (docs/fabric-pages.md "Smart zoning and
// fcalias"). No new call: the roles and fcalias names come with the active
// zoneset, smart zoning per VSAN with "show zone status" (health read) or the
// daily running-config copy, the fcalias database with "show fcalias" (read
// when the zoneset does not expand an fcalias) or the running-config copy.
//
// Tables (added without a schema bump; readers check they exist):
//   - zone_smart: smart zoning on/off per site, fabric and VSAN, and where it was read.
//   - zone_roles: each member's role in zones parsed by a role-aware release
//     (role "" = none given: with smart zoning on it acts as both).
//   - zone_fcalias: the fcalias each zone member was given by.
//   - fcaliases + fcalias_db_read: the fcalias database per fabric.
//   - zonesmart_rows: findings of the checks below (checks_fabric.go).

const zoneSmartSchema = `CREATE TABLE IF NOT EXISTS zone_smart (site TEXT NOT NULL, fabric TEXT NOT NULL, vsan INTEGER NOT NULL, enabled INTEGER NOT NULL, src TEXT NOT NULL, PRIMARY KEY (site, fabric, vsan)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS zone_roles (zone_id INTEGER NOT NULL, wwpn TEXT NOT NULL, role TEXT NOT NULL, PRIMARY KEY (zone_id, wwpn)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS zone_fcalias (zone_id INTEGER NOT NULL, fcalias TEXT NOT NULL, wwpn TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS zone_fcalias_zone ON zone_fcalias(zone_id);
CREATE TABLE IF NOT EXISTS fcaliases (site TEXT NOT NULL, fabric TEXT NOT NULL, vsan INTEGER NOT NULL, name TEXT NOT NULL, wwpn TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS fcalias_db_read (site TEXT NOT NULL, fabric TEXT NOT NULL, src TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS zonesmart_rows (check_id TEXT NOT NULL, object TEXT NOT NULL, detail TEXT NOT NULL, refs TEXT NOT NULL)`

// zoneSmartTables creates the tables one statement at a time: a prepared
// statement runs only its first statement on the browser (sqlitejs) driver.
func zoneSmartTables(w *writer) {
	for _, q := range strings.Split(zoneSmartSchema, ";") {
		if q = strings.TrimSpace(q); q != "" {
			w.exec(q)
		}
	}
}

// zoneSmart gathers roles and fcalias names while the zones are built.
type zoneSmart struct {
	roles     map[int64]map[string]string   // zone -> wwpn -> role
	rolesRead map[int64]bool                // zones whose roles are known
	fca       map[int64]map[string][]string // zone -> fcalias -> wwpns ("" unresolved)
}

func newZoneSmart() *zoneSmart {
	return &zoneSmart{roles: map[int64]map[string]string{}, rolesRead: map[int64]bool{}, fca: map[int64]map[string][]string{}}
}

func (s *zoneSmart) role(id int64, w, role string) {
	if s.roles[id] == nil {
		s.roles[id] = map[string]string{}
	}
	if old, ok := s.roles[id][w]; !ok || old == "" {
		s.roles[id][w] = role
	}
}

func (s *zoneSmart) alias(id int64, name string, ws ...string) {
	if name == "" {
		return
	}
	if s.fca[id] == nil {
		s.fca[id] = map[string][]string{}
	}
	cur := s.fca[id][name]
	for _, w := range ws {
		if w != "" && !strings.Contains(strings.Join(cur, " "), w) {
			cur = append(cur, w)
		}
	}
	s.fca[id][name] = cur
}

// ref notes the role and fcalias of a member given by alias, fcid or interface.
func (s *zoneSmart) ref(id int64, r mds.MemberRef, got []string) {
	for _, w := range got {
		s.role(id, w, r.Role)
	}
	s.alias(id, r.InFCAlias, got...)
	s.alias(id, r.FCAlias, got...)
}

// zone notes the roles and fcalias names of a zone's pWWN members.
func (s *zoneSmart) zone(id int64, z mds.Zone, members []string) {
	if z.RolesRead {
		s.rolesRead[id] = true
		for _, w := range members {
			s.role(id, w, z.Roles[w])
		}
	}
	for name, ws := range z.FCAliases {
		s.alias(id, name, ws...)
	}
}

func (s *zoneSmart) write(w *writer) {
	zoneSmartTables(w)
	for id, m := range s.roles {
		if !s.rolesRead[id] {
			continue
		}
		for ww, r := range m {
			w.exec("INSERT OR IGNORE INTO zone_roles(zone_id,wwpn,role) VALUES(?,?,?)", id, ww, r)
		}
	}
	for id, m := range s.fca {
		for name, ws := range m {
			if len(ws) == 0 {
				w.exec("INSERT INTO zone_fcalias(zone_id,fcalias,wwpn) VALUES(?,?,?)", id, name, "")
			}
			for _, x := range ws {
				w.exec("INSERT INTO zone_fcalias(zone_id,fcalias,wwpn) VALUES(?,?,?)", id, name, x)
			}
		}
	}
}

// buildZoneSmart stores smart zoning per VSAN and the fcalias database, and
// runs the smart-zoning and fcalias checks into zonesmart_rows.
func buildZoneSmart(w *writer, fabric []*mds.Inventory, fm *fabricMap, configs []*mds.ConfigHistory) {
	zoneSmartTables(w)
	if w.err != nil {
		return
	}
	site := map[string]string{} // switch -> site
	for _, r := range w.read("SELECT name, site FROM switches", 2) {
		site[r[0]] = r[1]
	}
	type fk struct{ site, fabric string }
	type vk struct {
		fk
		vsan int
	}
	// Smart zoning: "show zone status" of the freshest switch per fabric,
	// else the newest running-config copy (VSANs it does not enable are off).
	smart := map[vk]bool{}
	smartSrc := map[vk]string{}
	// k is the switch's fabric (fm.switchLabel: "A+B" on a switch that
	// carries both); each VSAN is stored under its own fabric (vk).
	newest := map[fk]time.Time{}
	vkOf := func(sw string, v int) vk { return vk{fk{site[sw], fm.of(sw, v)}, v} }
	for _, inv := range fabric {
		k := fk{site[inv.Switch], fm.switchLabel(inv.Switch)}
		if t, ok := newest[k]; inv.SmartZoning == nil || ok && inv.Collected.Before(t) {
			continue
		}
		newest[k] = inv.Collected
		for v, on := range inv.SmartZoning {
			smart[vkOf(inv.Switch, v)], smartSrc[vkOf(inv.Switch, v)] = on, "show zone status on "+inv.Switch
		}
	}
	zoneVSANs := map[fk][]int{}
	for _, r := range w.read("SELECT DISTINCT site, fabric, vsan FROM zones WHERE vsan IS NOT NULL", 3) {
		v, _ := strconv.Atoi(r[2])
		zoneVSANs[fk{r[0], r[1]}] = append(zoneVSANs[fk{r[0], r[1]}], v)
	}
	cfgAt := map[fk]string{}
	type dbEntry struct {
		sw    string
		src   string
		pwwns map[string][]string
		alias map[string][]string
	}
	db := map[fk]dbEntry{}
	for _, h := range configs {
		if len(h.Copies) == 0 {
			continue
		}
		c := h.Copies[len(h.Copies)-1]
		k := fk{site[h.Switch], fm.switchLabel(h.Switch)}
		if _, polled := fm.byName[h.Switch]; !polled {
			k.fabric = h.Fabric // a config copy of a switch no longer polled
		}
		day := c.Day()
		if day < cfgAt[k] {
			continue
		}
		cfgAt[k] = day
		src := "running-config of " + h.Switch + " " + day
		if _, ok := newest[k]; !ok {
			on := mds.SmartZoningFromConfig(c.Text)
			for _, lf := range fm.letters(h.Switch) {
				for _, v := range zoneVSANs[fk{k.site, lf}] {
					if fm.of(h.Switch, v) == lf {
						smart[vkOf(h.Switch, v)], smartSrc[vkOf(h.Switch, v)] = on[v], src
					}
				}
			}
			for v, e := range on {
				smart[vkOf(h.Switch, v)], smartSrc[vkOf(h.Switch, v)] = e, src
			}
		}
		pw, al := mds.FCAliasesFromConfig(c.Text)
		db[k] = dbEntry{h.Switch, src, pw, al}
	}
	// "show fcalias" read this hour wins over a day-old config copy.
	for _, inv := range fabric {
		if inv.FCAliasDB != nil {
			db[fk{site[inv.Switch], fm.switchLabel(inv.Switch)}] = dbEntry{inv.Switch, "show fcalias on " + inv.Switch, inv.FCAliasDB, nil}
		}
	}
	for k, on := range smart {
		w.exec("INSERT OR REPLACE INTO zone_smart(site,fabric,vsan,enabled,src) VALUES(?,?,?,?,?)", k.site, k.fabric, k.vsan, boolInt(on), smartSrc[k])
	}
	devAlias := map[string]string{}
	for _, r := range w.read("SELECT site, fabric, name, wwpn FROM device_aliases", 4) {
		devAlias[r[0]+"/"+r[1]+"/"+r[2]] = r[3]
	}
	for k, e := range db {
		// Each fcalias belongs to a VSAN, so to that VSAN's fabric.
		fabOf := func(v int) string { return fm.of(e.sw, v) }
		if _, polled := fm.byName[e.sw]; !polled {
			fabOf = func(int) string { return k.fabric }
		}
		read := map[string]bool{}
		if _, polled := fm.byName[e.sw]; polled {
			for _, lf := range fm.letters(e.sw) {
				read[lf] = true
			}
		} else {
			read[k.fabric] = true
		}
		for lf := range read {
			w.exec("INSERT OR IGNORE INTO fcalias_db_read(site,fabric,src) VALUES(?,?,?)", k.site, lf, e.src)
		}
		for key, ws := range e.pwwns {
			vs, name, _ := strings.Cut(key, "/")
			v, _ := strconv.Atoi(vs)
			f := fabOf(v)
			for _, a := range e.alias[key] {
				if x := devAlias[k.site+"/"+f+"/"+a]; x != "" {
					ws = append(ws, x)
				}
			}
			if len(ws) == 0 && len(e.alias[key]) == 0 {
				w.exec("INSERT INTO fcaliases(site,fabric,vsan,name,wwpn) VALUES(?,?,?,?,?)", k.site, f, v, name, "")
			}
			for _, x := range ws {
				w.exec("INSERT INTO fcaliases(site,fabric,vsan,name,wwpn) VALUES(?,?,?,?,?)", k.site, f, v, name, x)
			}
		}
	}
	zoneSmartChecks(w)
}

// zoneSmartChecks writes the findings of the smart-zoning and fcalias checks.
func zoneSmartChecks(w *writer) {
	set := func(q string) map[string]bool {
		out := map[string]bool{}
		for _, r := range w.read(q, 1) {
			out[r[0]] = true
		}
		return out
	}
	inits := set("SELECT wwpn FROM initiators")
	storage := set("SELECT wwpn FROM pmax_ports UNION SELECT wwpn FROM ontap_lifs")
	logged := set("SELECT wwpn FROM fabric_logins")
	loginsUnknown := len(w.read("SELECT why FROM mds_logins_unknown LIMIT 1", 1)) > 0
	type zinfo struct {
		obj, dom   string
		vsan       int
		rolesRead  bool
		members    []string
		roles      map[string]string
		fcaOf      map[string]string
		withRole   int
		initiators int
	}
	zones := map[string]*zinfo{}
	var ids []string
	for _, r := range w.read("SELECT id, site, fabric, COALESCE(vsan,0), name FROM zones WHERE vsan IS NOT NULL ORDER BY id", 5) {
		d := fabricDom(r[1], r[2])
		v, _ := strconv.Atoi(r[3])
		zones[r[0]] = &zinfo{obj: d + "/" + r[4], dom: d, vsan: v, roles: map[string]string{}, fcaOf: map[string]string{}}
		ids = append(ids, r[0])
	}
	for _, r := range w.read("SELECT zone_id, wwpn FROM zone_members", 2) {
		if z := zones[r[0]]; z != nil {
			z.members = append(z.members, r[1])
			if inits[r[1]] {
				z.initiators++
			}
		}
	}
	for _, r := range w.read("SELECT zone_id, wwpn, role FROM zone_roles", 3) {
		if z := zones[r[0]]; z != nil {
			z.rolesRead = true
			z.roles[r[1]] = r[2]
			if r[2] != "" {
				z.withRole++
			}
		}
	}
	for _, r := range w.read("SELECT zone_id, fcalias, wwpn FROM zone_fcalias WHERE wwpn != ''", 3) {
		if z := zones[r[0]]; z != nil {
			z.fcaOf[r[2]] = r[1]
		}
	}
	smart := map[string]string{} // dom/vsan -> "1" | "0"
	for _, r := range w.read("SELECT site, fabric, vsan, enabled FROM zone_smart", 4) {
		smart[fabricDom(r[0], r[1])+"/"+r[2]] = r[3]
	}
	vsanRoles := map[string]int{} // dom/vsan -> zones with a role
	vsanMulti := map[string]int{} // dom/vsan -> zones with several host HBAs
	for _, z := range zones {
		k := z.dom + "/" + strconv.Itoa(z.vsan)
		if z.withRole > 0 {
			vsanRoles[k]++
		}
		if z.initiators > 1 {
			vsanMulti[k]++
		}
	}
	row := func(check, obj, detail, refs string) {
		w.exec("INSERT INTO zonesmart_rows(check_id,object,detail,refs) VALUES(?,?,?,?)", check, obj, detail, refs)
	}
	name := func(z *zinfo, x string) string {
		if a := z.fcaOf[x]; a != "" {
			return a + " (" + x + ")"
		}
		return x
	}
	for _, id := range ids {
		z := zones[id]
		k := z.dom + "/" + strconv.Itoa(z.vsan)
		ref := "fabric:" + z.dom
		if z.rolesRead && smart[k] == "1" && vsanRoles[k] > 0 {
			var none []string
			for _, x := range z.members {
				if z.roles[x] == "" {
					none = append(none, name(z, x))
				}
			}
			if len(none) > 0 {
				row("zone_smart_no_role", z.obj, fmt.Sprintf("%d member%s with no role act as both initiator and target (VSAN %d): %s", len(none), zsPlural(len(none)), z.vsan, zsFirst(none, 4)), ref)
			}
		}
		if z.rolesRead {
			var bad []string
			for _, x := range z.members {
				switch r := z.roles[x]; {
				case r == mds.RoleTarget && inits[x] && !storage[x]:
					bad = append(bad, name(z, x)+" is a host HBA tagged target")
				case r == mds.RoleInit && storage[x]:
					bad = append(bad, name(z, x)+" is an array port tagged init")
				}
			}
			if len(bad) > 0 {
				row("zone_smart_role_wrong", z.obj, zsFirst(bad, 3), ref)
			}
		}
	}
	keys := make([]string, 0, len(smart))
	for k := range smart {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if smart[k] != "0" || vsanRoles[k]+vsanMulti[k] == 0 {
			continue
		}
		i := strings.LastIndex(k, "/")
		var why []string
		if n := vsanRoles[k]; n > 0 {
			why = append(why, fmt.Sprintf("%d zone%s give roles the switch ignores", n, zsPlural(n)))
		}
		if n := vsanMulti[k]; n > 0 {
			why = append(why, fmt.Sprintf("%d zone%s hold several host HBAs that are zoned to each other", n, zsPlural(n)))
		}
		row("zone_smart_off", k[:i]+" VSAN "+k[i+1:], "smart zoning is off: "+strings.Join(why, "; "), "fabric:"+k[:i])
	}
	// fcalias database checks.
	used := map[string]bool{}    // dom/vsan/name
	namesIn := map[string]bool{} // dom: its zoneset names fcaliases (else "unused" is not known)
	for _, r := range w.read("SELECT DISTINCT z.site, z.fabric, COALESCE(z.vsan,0), f.fcalias FROM zone_fcalias f JOIN zones z ON z.id = f.zone_id", 4) {
		used[fabricDom(r[0], r[1])+"/"+r[2]+"/"+r[3]] = true
		namesIn[fabricDom(r[0], r[1])] = true
	}
	type alias struct {
		dom, vsan, name string
		ws              []string
	}
	var list []*alias
	byKey := map[string]*alias{}
	for _, r := range w.read("SELECT site, fabric, vsan, name, wwpn FROM fcaliases ORDER BY site, fabric, vsan, name", 5) {
		k := fabricDom(r[0], r[1]) + "/" + r[2] + "/" + r[3]
		a := byKey[k]
		if a == nil {
			a = &alias{dom: fabricDom(r[0], r[1]), vsan: r[2], name: r[3]}
			byKey[k] = a
			list = append(list, a)
		}
		if r[4] != "" {
			a.ws = append(a.ws, r[4])
		}
	}
	for _, a := range list {
		obj := a.dom + "/" + a.name + " (VSAN " + a.vsan + ")"
		ref := "fabric:" + a.dom
		if len(a.ws) == 0 {
			row("fcalias_empty", obj, "fcalias with no member", ref)
			continue
		}
		if namesIn[a.dom] && !used[a.dom+"/"+a.vsan+"/"+a.name] {
			row("fcalias_unused", obj, fmt.Sprintf("in no active zone (%d pWWN%s: %s)", len(a.ws), zsPlural(len(a.ws)), zsFirst(a.ws, 3)), ref)
		}
		if loginsUnknown {
			continue // a switch is unread: "logs in nowhere" is not known
		}
		var dead []string
		for _, x := range a.ws {
			if !logged[x] {
				dead = append(dead, x)
			}
		}
		if len(dead) > 0 {
			row("fcalias_dead_member", obj, fmt.Sprintf("%d of %d pWWN%s log in nowhere (no FLOGI/FDISC on any polled switch): %s", len(dead), len(a.ws), zsPlural(len(a.ws)), zsFirst(dead, 3)), ref)
		}
	}
}

func zsPlural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func zsFirst(xs []string, n int) string {
	if len(xs) <= n {
		return strings.Join(xs, ", ")
	}
	return strings.Join(xs[:n], ", ") + fmt.Sprintf(" and %d more", len(xs)-n)
}

// readSmart loads smart zoning per VSAN, the zones' roles and fcalias names
// into the zone index (snapshots built before have none of these tables).
func (x *ZoneIndex) readSmart(ctx context.Context, s *Snapshot, smart map[string]string) error {
	if s.hasTable(ctx, "zone_smart") {
		if err := s.each(ctx, `SELECT site, fabric, vsan, enabled FROM zone_smart`, func(r *sql.Rows) error {
			var site, f string
			var v, on int
			if err := r.Scan(&site, &f, &v, &on); err != nil {
				return err
			}
			smart[fabricDom(site, f)+"/"+strconv.Itoa(v)] = map[bool]string{true: "on", false: "off"}[on == 1]
			return nil
		}); err != nil {
			return err
		}
	}
	if s.hasTable(ctx, "zone_roles") {
		if err := s.each(ctx, `SELECT zone_id, wwpn, role FROM zone_roles`, func(r *sql.Rows) error {
			var id int64
			var w, role string
			if err := r.Scan(&id, &w, &role); err != nil {
				return err
			}
			if x.roles[id] == nil {
				x.roles[id] = map[string]string{}
			}
			x.roles[id][w] = role
			return nil
		}); err != nil {
			return err
		}
	}
	add := func(dom, w, name string) {
		k := dom + "/" + w
		for _, n := range x.fcaOf[k] {
			if n == name {
				return
			}
		}
		x.fcaOf[k] = append(x.fcaOf[k], name)
	}
	if s.hasTable(ctx, "zone_fcalias") {
		if err := s.each(ctx, `SELECT f.zone_id, z.site, z.fabric, f.fcalias, f.wwpn FROM zone_fcalias f JOIN zones z ON z.id = f.zone_id ORDER BY f.fcalias`, func(r *sql.Rows) error {
			var id int64
			var site, fab, name, w string
			if err := r.Scan(&id, &site, &fab, &name, &w); err != nil {
				return err
			}
			if x.zoneFCA[id] == nil {
				x.zoneFCA[id] = map[string]string{}
			}
			if _, ok := x.zoneFCA[id][w]; !ok && w != "" {
				x.zoneFCA[id][w] = name
			}
			x.zoneNames[id] = append(x.zoneNames[id], name)
			if w != "" {
				add(fabricDom(site, fab), w, name)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if s.hasTable(ctx, "fcaliases") {
		return s.each(ctx, `SELECT site, fabric, name, wwpn FROM fcaliases WHERE wwpn != '' ORDER BY name`, func(r *sql.Rows) error {
			var site, fab, name, w string
			if err := r.Scan(&site, &fab, &name, &w); err != nil {
				return err
			}
			add(fabricDom(site, fab), w, name)
			return nil
		})
	}
	return nil
}
