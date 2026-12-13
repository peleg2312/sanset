package topology

// Sites (data centers, docs/sites.md). Each object gets its site from the
// config rules (a name pattern, else the site of the source it came from);
// an object neither names gets the site of what uses it, worked out here:
// a vCenter from the arrays its hosts see, an array from the vCenters whose
// hosts see its devices, a switch from the hosts that log in on it, a UCS
// domain from the hosts on its vHBAs, an OpenShift cluster from the arrays
// under its volumes. A LUN is at its array's site, else at its hosts'.

import (
	"context"
	"database/sql"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// SiteRules give an object its site from the config (config.SiteRules).
type SiteRules interface {
	Names() []string
	// Of is the site of an object named name that came from source ("" = none).
	Of(name, source string) string
	Key() string
}

// Site object kinds (object_sites.kind).
const (
	SiteVCenter = "vcenter"
	SiteArray   = "array" // PowerMax array id
	SiteONTAP   = "ontap" // ONTAP cluster
	SitePFlex   = "pflex" // PowerFlex system name
	SiteSwitch  = "switch"
	SiteOCP     = "ocp"
	SiteUCS     = "ucs" // UCS domain
)

// How an object got its site (object_sites.how).
const (
	SiteHowRule = "config" // a name pattern or its source's site
	SiteHowUsed = "used"   // from what uses it
)

const sitesSchema = `
CREATE TABLE sites (name TEXT PRIMARY KEY, ord INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE object_sites (kind TEXT NOT NULL, name TEXT NOT NULL, site TEXT NOT NULL, how TEXT NOT NULL,
  PRIMARY KEY (kind, name)) WITHOUT ROWID;
CREATE INDEX object_sites_site ON object_sites(site, kind);
-- Every object that can carry a site and the source it came from, for the
-- Settings > Sites preview (what a new pattern or source site would move).
CREATE TABLE site_objects (kind TEXT NOT NULL, name TEXT NOT NULL, source TEXT NOT NULL, PRIMARY KEY (kind, name)) WITHOUT ROWID;
`

// siteObj is one object to place: its kind, name and source.
type siteObj struct{ kind, name, source string }

// siteObjects lists every object that can carry a site.
func siteObjects(w *writer, exports []*kuparashit.Export, in Inputs) []siteObj {
	var out []siteObj
	for _, e := range exports {
		out = append(out, siteObj{SiteVCenter, e.VC, in.VCSource})
	}
	for _, u := range in.PowerMax {
		for _, a := range u.Arrays {
			out = append(out, siteObj{SiteArray, a.Array, u.Source})
		}
	}
	for _, p := range in.PowerFlex {
		out = append(out, siteObj{SitePFlex, p.System, p.Name})
	}
	for _, f := range in.Fabric {
		out = append(out, siteObj{SiteSwitch, f.Switch, f.Switch})
	}
	for _, o := range in.OpenShift {
		out = append(out, siteObj{SiteOCP, o.Cluster, o.Cluster})
	}
	for _, u := range in.UCS {
		src := u.Source
		if src == "" {
			src = u.Domain
		}
		out = append(out, siteObj{SiteUCS, u.Domain, src})
	}
	// ONTAP clusters come from Harvest, which is no source of its own.
	for _, c := range w.strs("SELECT DISTINCT cluster FROM ontap_volumes UNION SELECT DISTINCT cluster FROM ontap_luns") {
		out = append(out, siteObj{SiteONTAP, c, ""})
	}
	return out
}

// strs runs a one-column query in the build transaction.
func (w *writer) strs(q string, args ...any) []string {
	if w.err != nil {
		return nil
	}
	rows, err := w.tx.QueryContext(w.ctx, q, args...)
	if err != nil {
		w.err = err
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			w.err = err
			return nil
		}
		out = append(out, s.String)
	}
	if err := rows.Err(); err != nil {
		w.err = err
	}
	return out
}

// pairs runs a query of (object, site, weight) rows and keeps, per object,
// the site with the most weight (ties: the first site in config order).
func (w *writer) pairs(order map[string]int, q string) map[string]string {
	if w.err != nil {
		return nil
	}
	rows, err := w.tx.QueryContext(w.ctx, q)
	if err != nil {
		w.err = err
		return nil
	}
	defer rows.Close()
	type best struct {
		site string
		n    int64
	}
	m := map[string]best{}
	for rows.Next() {
		var obj, site string
		var n int64
		if err := rows.Scan(&obj, &site, &n); err != nil {
			w.err = err
			return nil
		}
		b, ok := m[obj]
		if !ok || n > b.n || (n == b.n && order[site] < order[b.site]) {
			m[obj] = best{site, n}
		}
	}
	if err := rows.Err(); err != nil {
		w.err = err
	}
	out := map[string]string{}
	for k, b := range m {
		out[k] = b.site
	}
	return out
}

// addSites fills sites, object_sites, vcenters.site and luns.site. With no
// rules (no sites configured) the tables stay empty and every site is "".
func addSites(w *writer, exports []*kuparashit.Export, in Inputs) {
	w.exec("ALTER TABLE vcenters ADD COLUMN site TEXT NOT NULL DEFAULT ''")
	w.exec("ALTER TABLE luns ADD COLUMN site TEXT NOT NULL DEFAULT ''")
	for _, o := range siteObjects(w, exports, in) { // also with no sites yet: the first preview needs them
		w.exec("INSERT OR IGNORE INTO site_objects(kind,name,source) VALUES(?,?,?)", o.kind, o.name, o.source)
	}
	if in.Sites == nil || len(in.Sites.Names()) == 0 {
		return
	}
	order := map[string]int{}
	for i, n := range in.Sites.Names() {
		order[n] = i
		w.exec("INSERT OR IGNORE INTO sites(name,ord) VALUES(?,?)", n, i)
	}
	set := func(kind, name, site, how string) {
		if site == "" || name == "" {
			return
		}
		w.exec("INSERT OR IGNORE INTO object_sites(kind,name,site,how) VALUES(?,?,?,?)", kind, name, site, how)
	}
	// 1. What the config says.
	for _, o := range siteObjects(w, exports, in) {
		// "name@site": a name held at two sites carries its site (samesys.go,
		// metrics/netappsites.go); a name pattern must not move it to the other.
		if i := strings.LastIndex(o.name, "@"); i > 0 && (o.kind == SiteONTAP || o.kind == SitePFlex) {
			if _, ok := order[o.name[i+1:]]; ok {
				set(o.kind, o.name, o.name[i+1:], SiteHowRule)
				continue
			}
		}
		set(o.kind, o.name, in.Sites.Of(o.name, o.source), SiteHowRule)
	}
	syncVC := func() {
		w.exec("UPDATE vcenters SET site = COALESCE((SELECT s.site FROM object_sites s WHERE s.kind = 'vcenter' AND s.name = vcenters.name), '')")
	}
	syncVC()
	// Storage systems behind each LUN: (lun_id, kind, system).
	const lunSys = `SELECT m.lun_id AS lun_id, 'array' AS kind, m.array AS sys FROM pmax_volumes m WHERE m.lun_id IS NOT NULL
UNION SELECT f.lun_id, 'pflex', f.system FROM pflex_volumes f WHERE f.lun_id IS NOT NULL
UNION SELECT o.lun_id, 'ontap', o.cluster FROM ontap_luns o WHERE o.lun_id IS NOT NULL`
	// 2 and 3. A vCenter with no site: where the storage its hosts see is.
	// A storage system with no site: where the hosts that see it are. One
	// pass over host_links (1.3M rows at full scale) serves both.
	inferStorage(w, order, lunSys, set)
	syncVC()
	// 4. A switch: the site its fabric was built with (switchSites), else
	// where the hosts that log in on it are.
	for _, r := range w.strs("SELECT name || char(0) || site FROM switches WHERE site <> ''") {
		name, site, _ := strings.Cut(r, "\x00")
		set(SiteSwitch, name, site, SiteHowUsed)
	}
	// A switch no site was given: where the hosts that log in on it are.
	for sw, site := range w.pairs(order, `SELECT l.switch, c.site, count(DISTINCT h.id) FROM fabric_logins l
JOIN hbas b ON b.wwpn = l.wwpn JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE c.site <> '' AND l.switch NOT IN (SELECT name FROM object_sites WHERE kind = 'switch') GROUP BY l.switch, c.site`) {
		set(SiteSwitch, sw, site, SiteHowUsed)
	}
	// 5. A UCS domain: where the hosts on its vHBAs are.
	for d, site := range w.pairs(order, `SELECT u.domain, c.site, count(DISTINCT h.id) FROM ucs_vhbas u
JOIN hbas b ON b.wwpn = u.wwpn JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE c.site <> '' AND u.domain NOT IN (SELECT name FROM object_sites WHERE kind = 'ucs') GROUP BY u.domain, c.site`) {
		set(SiteUCS, d, site, SiteHowUsed)
	}
	// 6. An OpenShift cluster: where the storage under its volumes is.
	for cl, site := range w.pairs(order, `SELECT p.cluster, s.site, count(*) FROM ocp_pvs p
JOIN (`+lunSys+`) x ON x.lun_id = p.lun_id JOIN object_sites s ON s.kind = x.kind AND s.name = x.sys
WHERE p.cluster NOT IN (SELECT name FROM object_sites WHERE kind = 'ocp') GROUP BY p.cluster, s.site`) {
		set(SiteOCP, cl, site, SiteHowUsed)
	}
	// LUNs: the site of the storage behind it, else of the hosts that see it.
	// (one indexed lookup per platform; a LUN is on one system)
	for _, q := range []string{
		"SELECT s.site FROM pmax_volumes m JOIN object_sites s ON s.kind = 'array' AND s.name = m.array WHERE m.lun_id = luns.id LIMIT 1",
		"SELECT s.site FROM pflex_volumes f JOIN object_sites s ON s.kind = 'pflex' AND s.name = f.system WHERE f.lun_id = luns.id LIMIT 1",
		"SELECT s.site FROM ontap_luns o JOIN object_sites s ON s.kind = 'ontap' AND s.name = o.cluster WHERE o.lun_id = luns.id LIMIT 1",
	} {
		w.exec("UPDATE luns SET site = COALESCE((" + q + "), '') WHERE site = ''")
	}
	for lun, site := range w.pairs(order, `SELECT hl.lun_id, c.site, count(*) FROM host_luns hl JOIN hosts h ON h.id = hl.host_id
JOIN vcenters c ON c.id = h.vc_id WHERE c.site <> '' AND hl.lun_id IN (SELECT id FROM luns WHERE site = '') GROUP BY hl.lun_id, c.site`) {
		w.exec("UPDATE luns SET site = ? WHERE id = ?", site, lun)
	}
	w.exec("CREATE INDEX luns_site ON luns(site)")
	w.exec("CREATE INDEX vcenters_site ON vcenters(site)")
}

// SiteInfo is one site and what it holds.
type SiteInfo struct {
	Name                                         string
	VCenters, Hosts, VMs, LUNs                   int
	Arrays, ONTAP, PowerFlex, Switches, OCP, UCS int
}

// Sites lists the configured sites in order, with counts. A last row named
// "" counts what has no site, when anything is left over. None configured:
// nil.
func (s *Snapshot) Sites(ctx context.Context) ([]SiteInfo, error) {
	if !s.hasTable(ctx, "sites") {
		return nil, nil
	}
	names, err := s.strings(ctx, "SELECT name FROM sites ORDER BY ord")
	if err != nil || len(names) == 0 {
		return nil, err
	}
	idx := map[string]int{}
	out := make([]SiteInfo, 0, len(names)+1)
	for i, n := range names {
		idx[n] = i
		out = append(out, SiteInfo{Name: n})
	}
	out = append(out, SiteInfo{})
	idx[""] = len(names)
	count := func(q string, f func(*SiteInfo, int)) error {
		rows, err := s.db.QueryContext(ctx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var site string
			var n int
			if err := rows.Scan(&site, &n); err != nil {
				return err
			}
			if i, ok := idx[site]; ok {
				f(&out[i], n)
			}
		}
		return rows.Err()
	}
	for _, c := range []struct {
		q string
		f func(*SiteInfo, int)
	}{
		{"SELECT site, count(*) FROM vcenters GROUP BY site", func(x *SiteInfo, n int) { x.VCenters = n }},
		{"SELECT c.site, count(*) FROM hosts h JOIN vcenters c ON c.id = h.vc_id GROUP BY c.site", func(x *SiteInfo, n int) { x.Hosts = n }},
		{"SELECT c.site, count(*) FROM vms v JOIN vcenters c ON c.id = v.vc_id GROUP BY c.site", func(x *SiteInfo, n int) { x.VMs = n }},
		{"SELECT site, count(*) FROM luns GROUP BY site", func(x *SiteInfo, n int) { x.LUNs = n }},
		{"SELECT site, count(*) FROM object_sites WHERE kind = 'array' GROUP BY site", func(x *SiteInfo, n int) { x.Arrays = n }},
		{"SELECT site, count(*) FROM object_sites WHERE kind = 'ontap' GROUP BY site", func(x *SiteInfo, n int) { x.ONTAP = n }},
		{"SELECT site, count(*) FROM object_sites WHERE kind = 'pflex' GROUP BY site", func(x *SiteInfo, n int) { x.PowerFlex = n }},
		{"SELECT site, count(*) FROM object_sites WHERE kind = 'switch' GROUP BY site", func(x *SiteInfo, n int) { x.Switches = n }},
		{"SELECT site, count(*) FROM object_sites WHERE kind = 'ocp' GROUP BY site", func(x *SiteInfo, n int) { x.OCP = n }},
		{"SELECT site, count(*) FROM object_sites WHERE kind = 'ucs' GROUP BY site", func(x *SiteInfo, n int) { x.UCS = n }},
	} {
		if err := count(c.q, c.f); err != nil {
			return nil, err
		}
	}
	// Objects of a kind with no site row: count them under "".
	for _, c := range []struct {
		q string
		f func(*SiteInfo, int)
	}{
		{"SELECT '', count(DISTINCT array) FROM pmax_volumes WHERE array NOT IN (SELECT name FROM object_sites WHERE kind = 'array')", func(x *SiteInfo, n int) { x.Arrays = n }},
		{"SELECT '', count(*) FROM switches WHERE name NOT IN (SELECT name FROM object_sites WHERE kind = 'switch')", func(x *SiteInfo, n int) { x.Switches = n }},
		{"SELECT '', count(*) FROM ocp_clusters WHERE name NOT IN (SELECT name FROM object_sites WHERE kind = 'ocp')", func(x *SiteInfo, n int) { x.OCP = n }},
		// ONTAP clusters, PowerFlex systems and UCS domains too (site_objects
		// lists every object that can carry a site), so nothing is dropped.
		{noSiteQ("ontap"), func(x *SiteInfo, n int) { x.ONTAP = n }},
		{noSiteQ("pflex"), func(x *SiteInfo, n int) { x.PowerFlex = n }},
		{noSiteQ("ucs"), func(x *SiteInfo, n int) { x.UCS = n }},
	} {
		if err := count(c.q, c.f); err != nil {
			return nil, err
		}
	}
	if last := out[len(out)-1]; last == (SiteInfo{}) {
		out = out[:len(out)-1]
	}
	return out, nil
}

// noSiteQ counts the objects of kind that have no site, under the empty site.
func noSiteQ(kind string) string {
	return "SELECT '', count(*) FROM site_objects o WHERE o.kind = '" + kind + "' AND o.name NOT IN (SELECT name FROM object_sites WHERE kind = '" + kind + "')"
}

// SiteOf is the site of one object ("" = none or unknown).
func (s *Snapshot) SiteOf(ctx context.Context, kind, name string) string {
	if !s.hasTable(ctx, "object_sites") {
		return ""
	}
	var site string
	_ = s.db.QueryRowContext(ctx, "SELECT site FROM object_sites WHERE kind = ? AND name = ?", kind, name).Scan(&site)
	return site
}

// SiteMap is every object's site of one kind, by name.
func (s *Snapshot) SiteMap(ctx context.Context, kind string) map[string]string {
	out := map[string]string{}
	if !s.hasTable(ctx, "object_sites") {
		return out
	}
	rows, err := s.db.QueryContext(ctx, "SELECT name, site FROM object_sites WHERE kind = ?", kind)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var n, site string
		if rows.Scan(&n, &site) == nil {
			out[n] = site
		}
	}
	return out
}

// SiteNames are the configured sites in order (none: nil).
func (s *Snapshot) SiteNames(ctx context.Context) []string {
	if !s.hasTable(ctx, "sites") {
		return nil
	}
	n, _ := s.strings(ctx, "SELECT name FROM sites ORDER BY ord")
	return n
}

// HasSite: site names a configured site (any case gives its spelling).
func (s *Snapshot) HasSite(ctx context.Context, site string) (string, bool) {
	for _, n := range s.SiteNames(ctx) {
		if strings.EqualFold(n, site) {
			return n, true
		}
	}
	return "", false
}

// inSite reports whether a site filter keeps an object at site have.
func inSite(filter, have string) bool { return filter == "" || filter == have }

// inferStorage gives sites to vCenters and storage systems from each other,
// through the hosts that see the storage's devices: a vCenter takes the site
// whose storage most of its hosts see, then a system takes the site of most
// hosts that see it. Skipped when both already have sites.
func inferStorage(w *writer, order map[string]int, lunSys string, set func(kind, name, site, how string)) {
	if w.err != nil {
		return
	}
	var vcOpen, sysOpen bool
	_ = w.tx.QueryRowContext(w.ctx, "SELECT EXISTS(SELECT 1 FROM vcenters WHERE site = '')").Scan(&vcOpen)
	_ = w.tx.QueryRowContext(w.ctx, `SELECT EXISTS(SELECT 1 FROM (`+lunSys+`) x
WHERE NOT EXISTS (SELECT 1 FROM object_sites s WHERE s.kind = x.kind AND s.name = x.sys))`).Scan(&sysOpen)
	if !vcOpen && !sysOpen {
		return
	}
	type sysKey struct{ kind, name string }
	sysID := map[sysKey]int{}
	var syss []sysKey
	lunOf := map[int64][]int{} // lun id -> systems behind it (most have one)
	scan := func(q string, row func(r *sql.Rows) error) {
		if w.err != nil {
			return
		}
		rows, err := w.tx.QueryContext(w.ctx, q)
		if err != nil {
			w.err = err
			return
		}
		defer rows.Close()
		for rows.Next() {
			if err := row(rows); err != nil {
				w.err = err
				return
			}
		}
		w.err = rows.Err()
	}
	scan(lunSys, func(r *sql.Rows) error {
		var lun int64
		var k sysKey
		if err := r.Scan(&lun, &k.kind, &k.name); err != nil {
			return err
		}
		id, ok := sysID[k]
		if !ok {
			id = len(syss)
			sysID[k] = id
			syss = append(syss, k)
		}
		lunOf[lun] = append(lunOf[lun], id)
		return nil
	})
	sysSite := make([]string, len(syss))
	scan("SELECT kind, name, site FROM object_sites WHERE kind IN ('array','pflex','ontap')", func(r *sql.Rows) error {
		var k sysKey
		var site string
		if err := r.Scan(&k.kind, &k.name, &site); err != nil {
			return err
		}
		if id, ok := sysID[k]; ok {
			sysSite[id] = site
		}
		return nil
	})
	hostVC := map[int64]string{}
	vcSite := map[string]string{}
	scan("SELECT h.id, c.name, c.site FROM hosts h JOIN vcenters c ON c.id = h.vc_id", func(r *sql.Rows) error {
		var id int64
		var vc, site string
		if err := r.Scan(&id, &vc, &site); err != nil {
			return err
		}
		hostVC[id], vcSite[vc] = vc, site
		return nil
	})
	// Distinct (system, host) pairs.
	seen := map[[2]int64]bool{}
	sysHosts := make([][]int64, len(syss))
	scan("SELECT lun_id, host_id FROM host_luns", func(r *sql.Rows) error {
		var lun, host int64
		if err := r.Scan(&lun, &host); err != nil {
			return err
		}
		for _, id := range lunOf[lun] {
			k := [2]int64{int64(id), host}
			if !seen[k] {
				seen[k] = true
				sysHosts[id] = append(sysHosts[id], host)
			}
		}
		return nil
	})
	if w.err != nil {
		return
	}
	pick := func(n map[string]int) string {
		best := ""
		for site, c := range n {
			if best == "" || c > n[best] || (c == n[best] && order[site] < order[best]) {
				best = site
			}
		}
		return best
	}
	// vCenters: hosts that see storage at each site (a host counts once per site).
	vcHosts := map[string]map[string]map[int64]bool{}
	for id, hosts := range sysHosts {
		site := sysSite[id]
		if site == "" {
			continue
		}
		for _, h := range hosts {
			vc := hostVC[h]
			if vcSite[vc] != "" {
				continue
			}
			if vcHosts[vc] == nil {
				vcHosts[vc] = map[string]map[int64]bool{}
			}
			if vcHosts[vc][site] == nil {
				vcHosts[vc][site] = map[int64]bool{}
			}
			vcHosts[vc][site][h] = true
		}
	}
	for vc, bySite := range vcHosts {
		n := map[string]int{}
		for site, hs := range bySite {
			n[site] = len(hs)
		}
		if site := pick(n); site != "" {
			set(SiteVCenter, vc, site, SiteHowUsed)
			vcSite[vc] = site
		}
	}
	// Systems: hosts that see it, by their vCenter's site.
	for id, hosts := range sysHosts {
		if sysSite[id] != "" {
			continue
		}
		n := map[string]int{}
		for _, h := range hosts {
			if site := vcSite[hostVC[h]]; site != "" {
				n[site]++
			}
		}
		if site := pick(n); site != "" {
			set(syss[id].kind, syss[id].name, site, SiteHowUsed)
		}
	}
}

// LUNSite is the site of one device by NAA ("" = none or unknown).
func (s *Snapshot) LUNSite(ctx context.Context, naa string) string {
	var site string
	_ = s.db.QueryRowContext(ctx, "SELECT site FROM luns WHERE naa = ?", naa).Scan(&site)
	return site
}

// SummaryAt is Summary for one site: its vCenters, clusters, hosts, VMs,
// datastores and LUNs. Issues stay estate-wide.
func (s *Snapshot) SummaryAt(ctx context.Context, site string) (*Summary, error) {
	sm, err := s.Summary(ctx)
	if err != nil || site == "" {
		return sm, err
	}
	out := *sm
	out.LUNsByKind = map[string]int{}
	err = s.db.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM vcenters WHERE site = ?1),
 (SELECT count(DISTINCT h.vc_id || '/' || h.cluster) FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE h.cluster != '' AND c.site = ?1),
 (SELECT count(*) FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.site = ?1),
 (SELECT count(*) FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE c.site = ?1),
 (SELECT count(*) FROM datastores d JOIN vcenters c ON c.id = d.vc_id WHERE c.site = ?1),
 (SELECT count(*) FROM luns WHERE site = ?1)`, site).Scan(&out.VCenters, &out.Clusters, &out.Hosts, &out.VMs, &out.Datastores, &out.LUNs)
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, "SELECT kind, count(*) FROM luns WHERE site = ? GROUP BY kind", func(rs *sql.Rows) error {
		var k string
		var n int
		if err := rs.Scan(&k, &n); err != nil {
			return err
		}
		out.LUNsByKind[k] = n
		return nil
	}, site)
	var stale int
	s.db.QueryRowContext(ctx, "SELECT count(*) FROM luns WHERE rdm_no_hosts = 1 AND site = ?", site).Scan(&stale)
	out.LUNsByKind["stale_rdm"] = stale
	if err != nil {
		return nil, err
	}
	out.Issues, err = s.IssueCountsAt(ctx, site)
	return &out, err
}

// IssueCountsAt is IssueCounts for one site: Home with a site picked said
// "427 VMs on one fabric" and "32 HBAs not logged in" for every site. An
// issue is at the site of its vCenter (or OpenShift cluster), of its LUN, of
// its PowerFlex system ("pflex-01/vol"), or of the site its name starts with
// (zones: "fn/B/20/z_..."). One whose site is not known is counted nowhere.
func (s *Snapshot) IssueCountsAt(ctx context.Context, site string) (map[string]int, error) {
	out := map[string]int{}
	err := s.each(ctx, `SELECT i.kind, count(*) FROM issues i WHERE COALESCE(
 (SELECT site FROM vcenters WHERE name = i.vc AND i.vc != ''),
 (SELECT site FROM object_sites WHERE kind = 'ocp' AND name = i.vc AND i.vc != ''),
 (SELECT site FROM luns WHERE naa = i.object),
 (SELECT site FROM object_sites WHERE kind = 'pflex' AND name = substr(i.object, 1, instr(i.object, '/') - 1)),
 (SELECT name FROM sites WHERE name = substr(i.object, 1, instr(i.object, '/') - 1))
) = ? GROUP BY i.kind`, func(rs *sql.Rows) error {
		var k string
		var n int
		if err := rs.Scan(&k, &n); err != nil {
			return err
		}
		out[k] = n
		return nil
	}, site)
	return out, err
}

// fabricDom names one fabric: its letter, after its site when sites are set
// ("maof/A"). Each site has its own fabrics A and B (Gilad, 2026-12-08).
func fabricDom(site, fabric string) string {
	if site == "" {
		return fabric
	}
	return site + "/" + fabric
}

// switchSites gives each switch its site before the fabric is built, so
// zones, FCIDs and aliases resolve inside one site's fabric: the config rule
// (a name pattern or the MDS source's site), else the site most of the hosts
// logged in on it are at by their vCenter's rule. A switch neither gives
// stays "" (one fabric per letter, as without sites).
func switchSites(in Inputs, hostWWPNs map[int64][]string, hostName map[int64]Ref) map[string]string {
	out := map[string]string{}
	if in.Sites == nil || len(in.Sites.Names()) == 0 {
		return out
	}
	order := map[string]int{}
	for i, n := range in.Sites.Names() {
		order[n] = i
	}
	wwpnSite := map[string]string{}
	vcSite := map[string]string{}
	for id, ws := range hostWWPNs {
		vc := hostName[id].VC
		site, ok := vcSite[vc]
		if !ok {
			site = in.Sites.Of(vc, in.VCSource)
			vcSite[vc] = site
		}
		if site == "" {
			continue
		}
		for _, w := range ws {
			wwpnSite[w] = site
		}
	}
	for _, inv := range in.Fabric {
		if s := in.Sites.Of(inv.Switch, inv.Switch); s != "" {
			out[inv.Switch] = s
			continue
		}
		n := map[string]int{}
		for _, l := range inv.Logins {
			if s := wwpnSite[l.WWPN]; s != "" {
				n[s]++
			}
		}
		best := ""
		for s, c := range n {
			if best == "" || c > n[best] || (c == n[best] && order[s] < order[best]) {
				best = s
			}
		}
		if best != "" {
			out[inv.Switch] = best
		}
	}
	return out
}

// SiteObject is one object that can carry a site: where it came from, and
// the site it has now (How: config, used, or "" for none).
type SiteObject struct{ Kind, Name, Source, Site, How string }

// SiteObjects lists every such object, for the Settings > Sites preview.
func (s *Snapshot) SiteObjects(ctx context.Context) ([]SiteObject, error) {
	out := []SiteObject{}
	if !s.hasTable(ctx, "site_objects") {
		return out, nil
	}
	err := s.each(ctx, `SELECT o.kind, o.name, o.source, COALESCE(x.site,''), COALESCE(x.how,'') FROM site_objects o
LEFT JOIN object_sites x ON x.kind = o.kind AND x.name = o.name ORDER BY o.kind, o.name`, func(rs *sql.Rows) error {
		var o SiteObject
		if err := rs.Scan(&o.Kind, &o.Name, &o.Source, &o.Site, &o.How); err != nil {
			return err
		}
		out = append(out, o)
		return nil
	})
	return out, err
}

// NameSites maps every name that says where something is to its site: the
// objects that carry one (vCenters, arrays, ONTAP and PowerFlex systems,
// switches, OpenShift clusters, UCS domains), ESXi hosts whose name is used
// at one site only, and LUN NAAs. For the API's site filter on lists that
// do not filter themselves. None configured: empty.
func (s *Snapshot) NameSites(ctx context.Context) map[string]string {
	out := map[string]string{}
	if !s.hasTable(ctx, "object_sites") {
		return out
	}
	add := func(q string) {
		_ = s.each(ctx, q, func(rs *sql.Rows) error {
			var n, site string
			if err := rs.Scan(&n, &site); err != nil {
				return err
			}
			if old, ok := out[n]; ok && old != site {
				out[n] = "" // the same name at two sites says nothing
				return nil
			}
			out[n] = site
			return nil
		})
	}
	add("SELECT name, site FROM object_sites")
	add("SELECT h.name, c.site FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.site <> ''")
	add("SELECT naa, site FROM luns WHERE site <> ''")
	return out
}

// VCenterSite is a vCenter and its site ("" = none).
type VCenterSite struct {
	Name string `json:"name"`
	Site string `json:"site"`
}

// VCenterSites lists every vCenter with its site, by name (the site column
// exists only once sites are configured: without it every site is "").
func (s *Snapshot) VCenterSites(ctx context.Context) ([]VCenterSite, error) {
	q := "SELECT name, site FROM vcenters ORDER BY name"
	if !s.hasTable(ctx, "sites") {
		q = "SELECT name, '' FROM vcenters ORDER BY name"
	}
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VCenterSite
	for rows.Next() {
		var v VCenterSite
		if err := rows.Scan(&v.Name, &v.Site); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
