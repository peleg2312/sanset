package topology

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Page asks for one page of a list. Sort is a column key from the list's
// allowed set, with a leading "-" for descending.
type Page struct {
	Offset, Limit int
	Sort          string
}

func (p Page) clamp() Page {
	if p.Limit <= 0 || p.Limit > 500 {
		p.Limit = 50
	}
	if p.Offset < 0 {
		p.Offset = 0
	}
	return p
}

// orderBy maps a sort key to SQL through an allowlist, never string-builds user input.
func orderBy(sort string, allowed map[string]string, def string) string {
	desc := strings.HasPrefix(sort, "-")
	col, ok := allowed[strings.TrimPrefix(sort, "-")]
	if !ok {
		return def
	}
	if desc {
		// every key descends, not only the last tie-breaker
		parts := splitTopLevel(col)
		for i := range parts {
			parts[i] += " DESC"
		}
		return strings.Join(parts, ", ")
	}
	return col
}

// splitTopLevel splits an ORDER BY list at its commas outside parentheses
// (COALESCE(a, b) is one term: splitting inside it made sort=-paths a 500).
func splitTopLevel(col string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(col); i++ {
		switch col[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(col[start:i]))
				start = i + 1
			}
		}
	}
	return append(parts, strings.TrimSpace(col[start:]))
}

// VMRow is one line of the Hosts and VMs list.
type VMRow struct {
	VC, Name, Cluster, Host, Datastore, DatastoreNAA string
	Site                                             string // its vCenter's data center ("" = none)
	RDMs, Paths, BlindPaths                          int
	Fabrics                                          int // fabrics its working lanes use; 0 = not known
}

// VMFilter narrows the VM list.
type VMFilter struct {
	Q        string // text anywhere in the name (any case)
	VC       string
	Site     string // its vCenter is at this site (docs/sites.md)
	Cluster  string
	Host     string
	HasRDM   bool
	Problems bool // a path whose host does not see the LUN, no host, or storage on one fabric only
	// Problem narrows Problems to one kind, as the VMs page tiles count them
	// (WP8 F33): "fabric" (issue single_fabric) or "blind" (path_host_blind).
	Problem string
	Array   string     // a path reaches a LUN on this PowerMax array, NetApp cluster or PowerFlex system
	Groups  []GroupKey // when not nil, a path reaches a LUN in one of these PowerMax storage groups
	Names   []string   // when not nil, only VMs with these names
	IDs     []int64    // when not nil, only VMs with these row ids (an app filter)
}

// vmWhere turns a filter into a WHERE clause over vms v / vcenters c.
func vmWhere(f VMFilter) (string, []any) {
	var where []string
	var args []any
	if f.Q != "" {
		where, args = append(where, "v.name LIKE ? ESCAPE '\\'"), append(args, likeContains(f.Q))
	}
	if f.VC != "" {
		where, args = append(where, "c.name = ?"), append(args, f.VC)
	}
	if f.Site != "" {
		where, args = append(where, "c.site = ?"), append(args, f.Site)
	}
	if f.Cluster != "" {
		where, args = append(where, "v.cluster = ?"), append(args, f.Cluster)
	}
	if f.Host != "" {
		where, args = append(where, "v.host_name = ?"), append(args, f.Host)
	}
	if f.HasRDM {
		where = append(where, "v.rdm_count > 0")
	}
	if f.Array != "" {
		// Driven from the LUNs of the array (luns_sys, then vm_paths_lun).
		where = append(where, "v.id IN (SELECT p.vm_id FROM vm_paths p WHERE p.lun_id IN (SELECT l.id FROM luns l WHERE l.sys = ? OR substr(l.sys, 1, length(?) + 1) = ? || '@' OR l.pm_array = ?))")
		args = append(args, f.Array, f.Array, f.Array, f.Array)
	}
	if f.Groups != nil {
		w, a := groupsWhere(f.Groups)
		where, args = append(where, w), append(args, a...)
	}
	if f.Problems {
		where = append(where, "v.problem = 1") // no host, one fabric, or a path whose host does not see the LUN
		if k := map[string]string{"fabric": "single_fabric", "blind": "path_host_blind"}[f.Problem]; k != "" {
			where, args = append(where, "EXISTS (SELECT 1 FROM issues i WHERE i.kind = ? AND i.vc = c.name AND i.object = v.name)"), append(args, k)
		}
	}
	if f.Names != nil {
		if len(f.Names) == 0 {
			where = append(where, "0")
		} else {
			where = append(where, "v.name IN (?"+strings.Repeat(",?", len(f.Names)-1)+")")
			for _, n := range f.Names {
				args = append(args, n)
			}
		}
	}
	if f.IDs != nil {
		w, a := idSet("v.id", f.IDs)
		where, args = append(where, w), append(args, a)
	}
	if len(where) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(where, " AND "), args
}

// groupsWhere: a path of the VM reaches a LUN in one of the storage groups
// (pmax_vol_sgs_sg, then vm_paths_lun; datastores and RDMs alike).
func groupsWhere(gs []GroupKey) (string, []any) {
	by := map[string][]string{}
	var arrays []string
	for _, g := range gs {
		if by[g.Array] == nil {
			arrays = append(arrays, g.Array)
		}
		by[g.Array] = append(by[g.Array], g.Group)
	}
	if len(arrays) == 0 {
		return "0", nil
	}
	slices.Sort(arrays)
	var or []string
	var args []any
	for _, a := range arrays {
		or = append(or, "(pv.array = ? AND g.sg IN (?"+strings.Repeat(",?", len(by[a])-1)+"))")
		args = append(args, a)
		for _, g := range by[a] {
			args = append(args, g)
		}
	}
	return "v.id IN (SELECT p.vm_id FROM vm_paths p WHERE p.lun_id IN (SELECT pv.lun_id FROM pmax_vol_sgs g JOIN pmax_volumes pv ON pv.id = g.volume WHERE " +
		strings.Join(or, " OR ") + "))", args
}

// VMKey names one VM.
type VMKey struct{ VC, Name string }

// VMKeys returns every VM that matches the filter, by name. The API sorts
// these by a metric (latency, IOPS) and then asks ListVMs for one page.
func (s *Snapshot) VMKeys(ctx context.Context, f VMFilter) ([]VMKey, error) {
	return s.VMKeysSorted(ctx, f, "")
}

// VMKeysSorted is VMKeys in a VM list order (ListVMs' sort keys: name, vc,
// cluster, ...; "" is by name), ties by vCenter.
func (s *Snapshot) VMKeysSorted(ctx context.Context, f VMFilter, sort string) ([]VMKey, error) {
	w, args := vmWhere(f)
	ob := orderBy(sort, vmOrder, "v.name") + ", c.name"
	rows, err := s.db.QueryContext(ctx, "SELECT c.name, v.name FROM vms v JOIN vcenters c ON c.id = v.vc_id"+w+" ORDER BY "+ob, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VMKey
	for rows.Next() {
		var k VMKey
		if err := rows.Scan(&k.VC, &k.Name); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// vmOrder is the VM list's sort keys (columns of vms v and vcenters c).
var vmOrder = map[string]string{
	"name": "v.name", "vc": "c.name, v.name", "cluster": "v.cluster, v.host_name, v.name", "host": "v.host_name, v.name", "datastore": "v.ds_name, v.name",
	"rdms": "v.rdm_count, v.name", "fabrics": "COALESCE(v.fabrics,0), v.name", "site": "c.site, v.name",
}

// ListVMs returns one page of VMs and the total that match.
func (s *Snapshot) ListVMs(ctx context.Context, f VMFilter, p Page) ([]VMRow, int, error) {
	p = p.clamp()
	from := `FROM vms v JOIN vcenters c ON c.id = v.vc_id LEFT JOIN hosts h ON h.id = v.host_id LEFT JOIN datastores d ON d.id = v.datastore_id`
	w, args := vmWhere(f)
	// The count needs no joins: the filter reads only vms, and vcenters when filtering by vCenter.
	cfrom := "FROM vms v"
	if f.VC != "" || f.Site != "" {
		cfrom += " JOIN vcenters c ON c.id = v.vc_id"
	}
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) "+cfrom+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	// The same VM name lives in several vCenters: without the vCenter as the
	// last key, rows that tie can swap between two pages (OFFSET paging) and the
	// list shows one twice and misses the other. v.id (the rowid) ends it: a joined column such as c.name here would stop SQLite reading the name indexes in order (every matching VM sorted per page, 20x slower).
	ob := orderBy(p.Sort, vmOrder, "v.name") + ", v.id"
	q := `SELECT c.name, v.name, COALESCE(h.cluster,''), COALESCE(h.name,''), COALESCE(d.name,''), COALESCE(d.naa,''),
  v.rdm_count, v.path_count,
  (SELECT count(*) FROM vm_paths p WHERE p.vm_id = v.id AND p.host_sees_lun = 0), COALESCE(v.fabrics, 0), c.site ` +
		from + w + " ORDER BY " + ob + " LIMIT ? OFFSET ?"
	rows, err := s.db.QueryContext(ctx, q, append(args, p.Limit, p.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []VMRow
	for rows.Next() {
		var r VMRow
		if err := rows.Scan(&r.VC, &r.Name, &r.Cluster, &r.Host, &r.Datastore, &r.DatastoreNAA, &r.RDMs, &r.Paths, &r.BlindPaths, &r.Fabrics, &r.Site); err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// Cluster is one compute cluster, for the list filters.
type Cluster struct {
	VC, Name   string
	Hosts, VMs int
	Site       string // its vCenter's data center
}

// Clusters lists every compute cluster with its host and VM counts.
func (s *Snapshot) Clusters(ctx context.Context) ([]Cluster, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.name, h.cluster, count(DISTINCT h.id),
  (SELECT count(*) FROM vms v WHERE v.vc_id = h.vc_id AND v.cluster = h.cluster), c.site
FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE h.cluster != '' GROUP BY h.vc_id, h.cluster ORDER BY c.name, h.cluster`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Cluster
	for rows.Next() {
		var c Cluster
		if err := rows.Scan(&c.VC, &c.Name, &c.Hosts, &c.VMs, &c.Site); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// VMDetail is everything the VM page shows from the topology.
type VMDetail struct {
	VC, Name, URL               string
	Host, Cluster, FI, HostURL  string
	Datastore, DatastoreCluster string
	DatastoreNAA                string
	DatastoreSize               int64
	RDMs                        []string
	Paths                       []PathRow
	// PathCounts: per device, its paths (HBA x target port), how many work, by fabric.
	PathCounts         []PathCount `json:",omitempty"`
	SharedDatastoreVMs []string    // other VMs on the same datastore LUN
	// Datastores is every datastore the export names for the VM, home
	// first, each with its devices (none for NFS and vSAN).
	Datastores []VMDatastore
	Issues     []Issue
}

// VMDatastore is one datastore a VM has disks on.
type VMDatastore struct {
	Name, Cluster string
	Home          bool
	SizeBytes     int64
	NAAs          []string // its devices, head first; several for a VMFS on extents
	NotSAN        string   `json:",omitempty"` // NFS export or vSAN id: no SAN device
}

// Issue is one data problem from the build.
type Issue struct{ Kind, VC, Object, Detail string }

// VM returns one VM, or sql.ErrNoRows.
func (s *Snapshot) VM(ctx context.Context, vc, name string) (*VMDetail, error) {
	d := &VMDetail{VC: vc, Name: name}
	var vmID int64
	err := s.db.QueryRowContext(ctx, `
SELECT v.id, COALESCE(v.url,''), COALESCE(h.name,''), COALESCE(h.cluster,''), COALESCE(h.fi,''), COALESCE(h.url,''),
       COALESCE(ds.name,''), COALESCE(ds.ds_cluster,''), COALESCE(ds.naa,''), COALESCE(ds.size_bytes,0)
FROM vms v JOIN vcenters c ON c.id = v.vc_id
LEFT JOIN hosts h ON h.id = v.host_id LEFT JOIN datastores ds ON ds.id = v.datastore_id
WHERE c.name = ? AND v.name = ?`, vc, name).Scan(&vmID, &d.URL, &d.Host, &d.Cluster, &d.FI, &d.HostURL,
		&d.Datastore, &d.DatastoreCluster, &d.DatastoreNAA, &d.DatastoreSize)
	if err != nil {
		return nil, err
	}
	if d.RDMs, err = s.strings(ctx, "SELECT l.naa FROM vm_rdms r JOIN luns l ON l.id = r.lun_id WHERE r.vm_id = ? ORDER BY 1", vmID); err != nil {
		return nil, err
	}
	if d.Paths, err = s.VMPath(ctx, vc, name); err != nil {
		return nil, err
	}
	d.PathCounts = CountPaths(d.Paths)
	err = s.each(ctx, `SELECT d.name, COALESCE(d.ds_cluster,''), vd.home, COALESCE(d.size_bytes,0), d.not_san,
  COALESCE((SELECT group_concat(n, char(9)) FROM (SELECT dd.naa n FROM ds_devices dd WHERE dd.ds_id = d.id ORDER BY dd.naa != COALESCE(d.naa,''), dd.naa)), '')
FROM vm_datastores vd JOIN datastores d ON d.id = vd.ds_id WHERE vd.vm_id = ? ORDER BY vd.home DESC, d.name`, func(rs *sql.Rows) error {
		var x VMDatastore
		var naas string
		if err := rs.Scan(&x.Name, &x.Cluster, &x.Home, &x.SizeBytes, &x.NotSAN, &naas); err != nil {
			return err
		}
		if naas != "" {
			x.NAAs = strings.Split(naas, "\t")
		}
		d.Datastores = append(d.Datastores, x)
		return nil
	}, vmID)
	if err != nil {
		return nil, err
	}
	if d.DatastoreNAA != "" {
		if d.SharedDatastoreVMs, err = s.strings(ctx, `
SELECT DISTINCT c.name || '/' || v.name FROM vm_paths p JOIN luns l ON l.id = p.lun_id
JOIN vms v ON v.id = p.vm_id JOIN vcenters c ON c.id = v.vc_id
WHERE l.naa = ? AND p.vm_id != ? ORDER BY 1 LIMIT 200`, d.DatastoreNAA, vmID); err != nil {
			return nil, err
		}
	}
	d.Issues, err = s.issues(ctx, "SELECT kind, COALESCE(vc,''), object, detail FROM issues WHERE vc = ? AND object = ?", vc, name)
	return d, err
}

// HostRow is one ESXi host in the list.
type HostRow struct {
	VC, Name, Cluster, FI string
	Site                  string // its vCenter's data center
	HBAs, LUNs, VMs       int
}

// ListHosts returns one page of hosts.
func (s *Snapshot) ListHosts(ctx context.Context, q, vc, cluster string, p Page) ([]HostListRow, int, error) {
	return s.ListHostsAt(ctx, q, vc, cluster, "", p)
}

// ListHostsAt is ListHosts at one site ("" = every site).
func (s *Snapshot) ListHostsAt(ctx context.Context, q, vc, cluster, site string, p Page) ([]HostListRow, int, error) {
	return s.ListHostsFilter(ctx, HostFilter{Q: q, VC: vc, Cluster: cluster, Site: site}, p)
}

// HostFilter narrows the host list. Paths "problem" keeps the hosts whose
// path state is none, one or degraded.
type HostFilter struct {
	Q, VC, Cluster, Site, Paths string
}

// Path states of a host, worst first (the list's "paths" sort uses this order).
const (
	PathsNone     = "none"     // HBAs listed, none logged in and zoned: no path to storage
	PathsOne      = "one"      // working HBAs on one fabric only (host_one_fabric)
	PathsDegraded = "degraded" // both fabrics up, but an HBA is down or in no zone
	PathsUnknown  = "unknown"  // no switch polled, only one fabric polled, or no HBA in the export
	PathsOK       = "ok"
)

// HostPaths is a host's storage path health, by the host page's rules: an
// HBA works when a polled switch sees it log in and, once a zoneset is
// read, it is in an active zone. The host needs a working HBA on each fabric.
type HostPaths struct {
	State    string   // PathsNone .. PathsOK
	LoggedIn int      // HBAs some polled switch sees log in
	Up       int      // of those, the ones in an active zone (all of them when no zoneset is read)
	Fabrics  []string // fabrics of the working HBAs, sorted
}

// HostListRow is one row of the host list: the host and its path health.
type HostListRow struct {
	HostRow
	Paths HostPaths
}

// hostPathsCTE computes every host's path health in one pass over hbas
// (about 4 per host) with their wwpn_hop row; the switch counts are read once.
// hba_login_unknown: an HBA that logs in nowhere SANset read because a switch is unread is not down:
// a host with one is "unknown", not "one fabric" or "degraded" (the host_one_fabric check does the same).
const hostPathsCTE = `WITH env AS (SELECT (SELECT count(*) FROM switches) sw, (SELECT count(DISTINCT fabric) FROM switches) fab,
    (SELECT count(*) FROM switches WHERE zones_read = 1) zr),
  hb AS (SELECT b.host_id, w.fabric, w.wwpn IS NOT NULL li,
    w.wwpn IS NOT NULL AND ((SELECT zr FROM env) = 0 OR EXISTS (SELECT 1 FROM zone_members z WHERE z.wwpn = b.wwpn)) AND @TD@ up,
    @UNK@ unk
    FROM hbas b LEFT JOIN wwpn_hop w ON w.wwpn = b.wwpn),
  hp AS (SELECT host_id, count(*) n, sum(li) li, sum(up) up, sum(unk) unk, count(DISTINCT CASE WHEN up THEN fabric END) nf,
    min(CASE WHEN up THEN fabric END) f1, max(CASE WHEN up THEN fabric END) f2 FROM hb GROUP BY host_id),
  ps AS (SELECT hp.*, CASE
    WHEN env.sw = 0 THEN 'unknown'
    WHEN hp.up = 0 AND hp.unk = 0 THEN 'none'
    WHEN hp.unk > 0 AND hp.nf < 2 THEN 'unknown'
    WHEN hp.nf < 2 THEN CASE WHEN env.fab >= 2 THEN 'one' ELSE 'unknown' END
    WHEN hp.up < hp.n THEN 'degraded' ELSE 'ok' END st FROM hp, env)
`

// pathsCTE is hostPathsCTE for this snapshot (older ones have no hba_login_unknown).
func (s *Snapshot) pathsCTE(ctx context.Context) string {
	unk := "0"
	if s.hasTable(ctx, "hba_login_unknown") {
		unk = "EXISTS (SELECT 1 FROM hba_login_unknown u WHERE u.wwpn = b.wwpn)"
	}
	td := "1" // an HBA whose every zoned array port is down works no more than an unzoned one (hba_targets_down)
	if s.hasTable(ctx, "hba_targets_down") {
		td = "NOT EXISTS (SELECT 1 FROM hba_targets_down d WHERE d.wwpn = b.wwpn)"
	}
	return strings.Replace(strings.Replace(hostPathsCTE, "@UNK@", unk, 1), "@TD@", td, 1)
}

// pathRank orders path states worst first.
const pathRank = `CASE COALESCE(ps.st, 'unknown') WHEN 'none' THEN 0 WHEN 'one' THEN 1 WHEN 'degraded' THEN 2 WHEN 'unknown' THEN 3 ELSE 4 END`

// ListHostsFilter returns one page of hosts with their path health: one
// query for the page, one for the count, whatever the sort or filter.
func (s *Snapshot) ListHostsFilter(ctx context.Context, f HostFilter, p Page) ([]HostListRow, int, error) {
	p = p.clamp()
	var where []string
	var args []any
	if f.Site != "" {
		where, args = append(where, "c.site = ?"), append(args, f.Site)
	}
	if f.Q != "" {
		// A WWPN (or its start, any spelling) finds the host with that HBA.
		if w := colonWWPN(f.Q); w != "" {
			where, args = append(where, "(h.name LIKE ? ESCAPE '\\' OR EXISTS (SELECT 1 FROM hbas b WHERE b.host_id = h.id AND b.wwpn LIKE ?))"),
				append(args, likeContains(f.Q), likeContains(w))
		} else {
			where, args = append(where, "h.name LIKE ? ESCAPE '\\'"), append(args, likeContains(f.Q))
		}
	}
	if f.VC != "" {
		where, args = append(where, "c.name = ?"), append(args, f.VC)
	}
	if f.Cluster != "" {
		where, args = append(where, "h.cluster = ?"), append(args, f.Cluster)
	}
	if f.Paths == "problem" {
		where = append(where, "ps.st IN ('none', 'one', 'degraded')")
	}
	w := ""
	if len(where) > 0 {
		w = " WHERE " + strings.Join(where, " AND ")
	}
	from := " FROM hosts h JOIN vcenters c ON c.id = h.vc_id LEFT JOIN ps ON ps.host_id = h.id"
	var total int
	if err := s.db.QueryRowContext(ctx, s.pathsCTE(ctx)+"SELECT count(*)"+from+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	ob := orderBy(p.Sort, map[string]string{"name": "h.name", "cluster": "h.cluster, h.name", "vc": "c.name, h.name",
		"fi": "4, h.name", "hbas": "5, h.name", "luns": "h.lun_count, h.name", "vms": "7, h.name", "site": "c.site, h.name",
		"paths": pathRank + ", h.name"}, "h.name") + ", h.id" // host names repeat across vCenters: a total order keeps pages apart (h.id is the rowid: the name indexes still stream the page)
	rows, err := s.db.QueryContext(ctx, s.pathsCTE(ctx)+`SELECT c.name, h.name, COALESCE(h.cluster,''), COALESCE(h.fi,''),
  COALESCE(ps.n, 0), h.lun_count, (SELECT count(*) FROM vms v WHERE v.host_id = h.id), c.site,
  COALESCE(ps.st, 'unknown'), COALESCE(ps.li, 0), COALESCE(ps.up, 0),
  COALESCE(ps.f1, ''), COALESCE(ps.f2, '')`+from+w+" ORDER BY "+ob+" LIMIT ? OFFSET ?", append(args, p.Limit, p.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []HostListRow{}
	for rows.Next() {
		var r HostListRow
		var f1, f2 string
		if err := rows.Scan(&r.VC, &r.Name, &r.Cluster, &r.FI, &r.HBAs, &r.LUNs, &r.VMs, &r.Site,
			&r.Paths.State, &r.Paths.LoggedIn, &r.Paths.Up, &f1, &f2); err != nil {
			return nil, 0, err
		}
		r.Paths.Fabrics = []string{}
		if f1 != "" {
			r.Paths.Fabrics = append(r.Paths.Fabrics, f1)
		}
		if f2 != "" && f2 != f1 {
			r.Paths.Fabrics = append(r.Paths.Fabrics, f2)
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// HostDetail is the host page.
type HostDetail struct {
	HostRow
	URL     string
	WWPNs   []string
	Fabric  []HBAHop // one per WWPN, empty without fabric data
	VMNames []string
	Issues  []Issue
	// UsedLUNs: devices the VMs on this host use; SeenLUNs: of those, the ones the host sees.
	// A logged-in, zoned HBA carries one path to each seen device.
	UsedLUNs, SeenLUNs int
	VMList             []HostVM
	// Arrays: the PowerMax arrays, NetApp clusters and PowerFlex systems
	// behind the LUNs this host sees, most LUNs first.
	Arrays []HostArray
}

// HostArray is one array a host reaches: its name (PowerMax serial, NetApp
// cluster or PowerFlex system), platform and how many of the host's LUNs are on it.
type HostArray struct {
	Name, Platform string // Platform: powermax | netapp | powerflex
	LUNs           int
}

// HostVM is one VM on a host, with its datastore and RDM count. FC: the VM
// has a disk on an FC path (an HBA); false for a VM whose disks are all on
// PowerFlex over IP (SDC), which a fabric fault does not stop.
type HostVM struct {
	Name, Datastore string
	// DatastoreNAA: the LUN behind the datastore (its first extent); "" for NFS.
	DatastoreNAA string
	RDMs         int
	FC           bool
}

// HBAHop is where one host HBA logs in, and how many active zones it is in.
type HBAHop struct {
	WWPN, Fabric, Switch, Port string
	Zones                      int
	UCSDomain, FISide, Profile string
	// Server: the UCS server of this vHBA ("chassis-1/blade-3"), "" when unknown.
	Server string `json:",omitempty"`
	// Model, Driver, Firmware: from the kuparashit esx export when it has them (hba_info), else "".
	Model, Driver, Firmware string
	// PortState, PortSpeed: the MDS port the HBA logs in on, as the switch
	// reports it ("" when the port is not in the switch's port list).
	PortState, PortSpeed string
	// FIUplinks, FIUplinksUp: the FC uplinks of the UCS fabric interconnect
	// the vHBA is pinned to, and how many are up (0, 0 without UCS data).
	FIUplinks, FIUplinksUp int
	// LoginUnknown: why an HBA logged in nowhere is not called logged out
	// (a switch unread or not answering, one fabric polled); "" otherwise.
	LoginUnknown string `json:",omitempty"`
}

// Host returns one host, or sql.ErrNoRows.
func (s *Snapshot) Host(ctx context.Context, vc, name string) (*HostDetail, error) {
	d := &HostDetail{}
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT h.id, c.name, h.name, COALESCE(h.cluster,''), COALESCE(h.fi,''), COALESCE(h.url,''),
  h.lun_count, (SELECT count(*) FROM vms v WHERE v.host_id = h.id), COALESCE(c.site,'')
FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ?`, vc, name).Scan(
		&id, &d.VC, &d.Name, &d.Cluster, &d.FI, &d.URL, &d.LUNs, &d.VMs, &d.Site)
	if err != nil {
		return nil, err
	}
	// Each HBA with its fabric hop, FI and zone count in one query (wwpn_hop
	// and ucs_vhbas hold at most one row per WWPN).
	lu := "''" // older snapshots have no hba_login_unknown
	if s.hasTable(ctx, "hba_login_unknown") {
		lu = "COALESCE((SELECT why FROM hba_login_unknown lu WHERE lu.wwpn = b.wwpn), '')"
	}
	hr, err := s.db.QueryContext(ctx, strings.Replace(`SELECT b.wwpn, COALESCE(hop.fabric,''), COALESCE(hop.switch,''), COALESCE(hop.port,''),
  COALESCE(u.domain,''), COALESCE(u.fi,''), COALESCE(u.profile,''), COALESCE(u.server,''), (SELECT count(DISTINCT z.fabric || '/' || COALESCE(z.vsan,0) || '/' || z.name) FROM zone_members zm JOIN zones z ON z.id = zm.zone_id WHERE zm.wwpn = b.wwpn),
  COALESCE(i.model,''), COALESCE(i.driver,''), COALESCE(i.firmware,''),
  COALESCE(sp.state,''), COALESCE(sp.speed,''),
  (SELECT count(*) FROM ucs_uplinks x WHERE x.domain = u.domain AND x.fi = u.fi),
  (SELECT count(*) FROM ucs_uplinks x WHERE x.domain = u.domain AND x.fi = u.fi AND lower(x.state) = 'up'),
  @LU@
FROM hbas b LEFT JOIN wwpn_hop hop ON hop.wwpn = b.wwpn LEFT JOIN ucs_vhbas u ON u.wwpn = b.wwpn
LEFT JOIN hba_info i ON i.wwpn = b.wwpn AND i.host_id = b.host_id
LEFT JOIN switch_ports sp ON sp.switch = hop.switch AND sp.port = hop.port
WHERE b.host_id = ? ORDER BY b.wwpn`, "@LU@", lu, 1), id)
	if err != nil {
		return nil, err
	}
	for hr.Next() {
		var h HBAHop
		var srv string
		if err := hr.Scan(&h.WWPN, &h.Fabric, &h.Switch, &h.Port, &h.UCSDomain, &h.FISide, &h.Profile, &srv, &h.Zones, &h.Model, &h.Driver, &h.Firmware,
			&h.PortState, &h.PortSpeed, &h.FIUplinks, &h.FIUplinksUp, &h.LoginUnknown); err != nil {
			hr.Close()
			return nil, err
		}
		h.Server = ucsServerKey(srv)
		d.WWPNs, d.Fabric = append(d.WWPNs, h.WWPN), append(d.Fabric, h)
	}
	hr.Close()
	if err := hr.Err(); err != nil {
		return nil, err
	}
	d.HBAs = len(d.WWPNs)
	if err := s.db.QueryRowContext(ctx, `SELECT count(DISTINCT lun_id), count(DISTINCT CASE WHEN host_sees_lun = 1 THEN lun_id END)
FROM vm_paths WHERE host_id = ?`, id).Scan(&d.UsedLUNs, &d.SeenLUNs); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT v.name, v.ds_name, v.rdm_count,
  COALESCE((SELECT min(dd.naa) FROM ds_devices dd JOIN luns l ON l.naa = dd.naa WHERE dd.ds_id = v.datastore_id), ''),
  EXISTS (SELECT 1 FROM vm_paths p WHERE p.vm_id = v.id AND p.wwpn != ''
    AND NOT EXISTS (SELECT 1 FROM pflex_volumes f WHERE f.lun_id = p.lun_id)) -- PowerFlex goes over IP
FROM vms v WHERE v.host_id = ? ORDER BY v.name`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v HostVM
		if err := rows.Scan(&v.Name, &v.Datastore, &v.RDMs, &v.DatastoreNAA, &v.FC); err != nil {
			rows.Close()
			return nil, err
		}
		d.VMList, d.VMNames = append(d.VMList, v), append(d.VMNames, v.Name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if d.Arrays, err = s.hostArrays(ctx, id); err != nil {
		return nil, err
	}
	d.Issues, err = s.issues(ctx, `SELECT i.kind, COALESCE(i.vc,''), i.object, i.detail FROM issues i
JOIN vms v ON v.name = i.object JOIN vcenters c ON c.id = v.vc_id AND c.name = i.vc WHERE v.host_id = ?
UNION ALL SELECT kind, COALESCE(vc,''), object, detail FROM issues WHERE vc = ? AND object = ? AND kind IN ('hba_not_logged_in','hba_login_unknown','hba_not_zoned')`, id, vc, name)
	return d, err
}

// hostArrays lists the arrays behind the LUNs a host sees: one pass over the
// host's host_luns rows (host_luns_host index), grouped by array; the
// NetApp/PowerFlex split is read from one LUN per system.
func (s *Snapshot) hostArrays(ctx context.Context, hostID int64) ([]HostArray, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a, n, CASE WHEN pm THEN 'powermax'
  WHEN EXISTS (SELECT 1 FROM ontap_luns o WHERE o.lun_id = mid) THEN 'netapp' ELSE 'powerflex' END
FROM (SELECT CASE WHEN l.pm_array != '' THEN l.pm_array ELSE l.sys END AS a, l.pm_array != '' AS pm, count(*) AS n, min(l.id) AS mid
  FROM host_luns h JOIN luns l ON l.id = h.lun_id WHERE h.host_id = ? GROUP BY 1, 2)
WHERE a != '' ORDER BY n DESC, a`, hostID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HostArray
	for rows.Next() {
		var a HostArray
		if err := rows.Scan(&a.Name, &a.LUNs, &a.Platform); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// LUNRow is one LUN in the list.
type LUNRow struct {
	NAA, Kind                      string
	RDMNoHosts                     bool
	Hosts, Datastores, RDMVMs, VMs int
	DatastoreNames                 string
	SizeBytes                      int64
	Array, Device                  string // PowerMax array and device id, when Unisphere knows the device
	Group                          string // its first PowerMax storage group
	RDMNames                       string // up to 3 VMs that use it as an RDM
	// System and Volume: the NetApp cluster and "svm/volume/lun", or the
	// PowerFlex system and volume, behind the device.
	System, Volume string
	Site           string // its storage's data center, else its hosts'
	// NotRead: the device belongs to an array or cluster SANset could not read
	// (lun_unread). Its array, size and groups are not known, not absent.
	NotRead *ArrayUnread `json:",omitempty"`
}

// LUNFilter narrows the LUN list. Groups are "array/storage group"; when set, only devices in them are
// listed, ordered as given (the API passes the slowest first).
type LUNFilter struct {
	Q, Kind, Array string
	Site           string // at this site (luns.site)
	NAA            string // exactly this device
	Groups         []string
	NAAs           []string // when not nil, only these LUNs
	IDs            []int64  // when not nil, only LUNs with these row ids (an app filter)
	PFVolume       string   // "system/volume": the device of this PowerFlex volume (names repeat across systems)
	MinBytes       int64    // at least this size (luns.size_bytes); 0: any
	VC             string   // seen by a host of this vCenter
	unread         bool     // the snapshot has lun_unread (set by Snapshot.lunWhere)
	Platform       string   // with Array: only that platform's array (powermax | powerflex | ontap); a PowerFlex system and a NetApp cluster may share a name
}

// snapLUNs are the luns rows that are PowerFlex snapshots (mapped to an ESXi
// host). Every LUN count leaves them out and shows them as "N snapshots".
const snapLUNs = "(SELECT lun_id FROM pflex_volumes WHERE snapshot = 1 AND lun_id IS NOT NULL)"

// KindOrphan is a LUN list filter, not a stored kind: devices no VM, datastore
// or PV uses (unused or no_host), the "orphan LUNs" people ask for.
const KindOrphan = "orphan"

// lunWhere turns a filter into a WHERE clause over luns l, and a join that
// gives each LUN its rank rk.r: the position of its first storage group in
// the filter's list, so a page keeps the groups in the order given.
// lunWhere is lunWhereOf with the snapshot's optional tables known.
func (s *Snapshot) lunWhere(ctx context.Context, f LUNFilter) (w string, args []any, rank string, none bool) {
	f.unread = f.Array != "" && s.hasTable(ctx, "lun_unread")
	return lunWhereOf(f)
}

func lunWhereOf(f LUNFilter) (w string, args []any, rank string, none bool) {
	var where []string
	if f.NAAs == nil && f.IDs == nil && f.NAA == "" && f.PFVolume == "" {
		// A PowerFlex snapshot is a restore point, not a LUN: never counted
		// or listed as one (SnapshotLUNs counts them apart).
		where = append(where, "l.id NOT IN "+snapLUNs)
	}
	if f.Array != "" {
		// A PowerMax array, a NetApp cluster or a PowerFlex system.
		// A name held at two sites is "name@site" (samesys.go, metrics/
		// netappsites.go): the bare name an old link carries lists both.
		at := func(col string) string {
			return "(" + col + " = ? OR substr(" + col + ", 1, length(?) + 1) = ? || '@')"
		}
		const pm = "l.id IN (SELECT m.lun_id FROM pmax_volumes m WHERE m.array = ?)"
		na, pf := "l.id IN (SELECT o.lun_id FROM ontap_luns o WHERE "+at("o.cluster")+")", "l.id IN (SELECT v.lun_id FROM pflex_volumes v WHERE "+at("v.system")+")"
		var clause string
		switch f.Platform {
		case PlatPowerMax:
			clause = "(" + pm
			args = append(args, f.Array)
		case PlatONTAP:
			clause = "(" + na
			args = append(args, f.Array, f.Array, f.Array)
		case PlatPowerFlex:
			clause = "(" + pf
			args = append(args, f.Array, f.Array, f.Array)
		case PlatVAST:
			clause = "(l.id IN (SELECT x.lun_id FROM vast_volumes x WHERE x.cluster = ?)"
			args = append(args, f.Array)
		default:
			clause = "(" + at("l.sys") + " OR " + pm
			args = append(args, f.Array, f.Array, f.Array, f.Array)
		}
		if f.unread {
			// Devices of an array SANset could not read (lun_unread).
			clause += " OR l.id IN (SELECT u.lun_id FROM lun_unread u WHERE u.array = ?)"
			args = append(args, f.Array)
		}
		where = append(where, clause+")")
	}
	if f.Groups != nil {
		if len(f.Groups) == 0 {
			return "", nil, "", true
		}
		// Driven from the storage group index (pmax_vol_sgs_sg), not a scan of
		// every LUN with a correlated lookup: the slow-groups list asks for
		// dozens of groups on every page.
		sgs := map[string]bool{}
		var cases []string
		for i, g := range f.Groups {
			_, sg, _ := strings.Cut(g, "/")
			sgs[sg] = true
			cases = append(cases, fmt.Sprintf("WHEN %s THEN %d", sqlQuote(g), i))
		}
		for sg := range sgs {
			args = append(args, sg)
		}
		for _, g := range f.Groups {
			args = append(args, g)
		}
		where = append(where, "l.id IN (SELECT m.lun_id FROM pmax_vol_sgs g JOIN pmax_volumes m ON m.id = g.volume WHERE g.sg IN ("+
			strings.TrimSuffix(strings.Repeat("?,", len(sgs)), ",")+") AND m.array || '/' || g.sg IN ("+
			strings.TrimSuffix(strings.Repeat("?,", len(f.Groups)), ",")+"))")
		// The rank of every listed LUN in one grouped pass over the same
		// index, not a correlated lookup per LUN (a LUN's best rank is among
		// its listed groups, so the others need not be read).
		var sgLits, gLits []string
		for sg := range sgs {
			sgLits = append(sgLits, sqlQuote(sg))
		}
		slices.Sort(sgLits)
		for _, g := range f.Groups {
			gLits = append(gLits, sqlQuote(g))
		}
		rank = " JOIN (SELECT m.lun_id AS id, min(CASE m.array || '/' || g.sg " + strings.Join(cases, " ") + " ELSE 1000000 END) AS r" +
			" FROM pmax_vol_sgs g JOIN pmax_volumes m ON m.id = g.volume WHERE g.sg IN (" + strings.Join(sgLits, ",") +
			") AND m.array || '/' || g.sg IN (" + strings.Join(gLits, ",") + ") GROUP BY m.lun_id) rk ON rk.id = l.id"
	}
	if f.VC != "" {
		where, args = append(where, "l.id IN (SELECT hl.lun_id FROM host_luns hl JOIN hosts h ON h.id = hl.host_id JOIN vcenters v ON v.id = h.vc_id WHERE v.name = ?)"), append(args, f.VC)
	}
	if f.PFVolume != "" {
		sys, vol, ok := strings.Cut(f.PFVolume, "/")
		if !ok {
			return "", nil, "", true
		}
		where, args = append(where, "l.id IN (SELECT v.lun_id FROM pflex_volumes v WHERE v.system = ? AND v.name = ?)"), append(args, sys, vol)
	}
	if f.Q != "" {
		// NAA, array, device id or name, storage group, datastore, NetApp or PowerFlex volume (addLUNText).
		where, args = append(where, "l.q LIKE ? ESCAPE '\\'"), append(args, "%"+likeEscape(strings.ToLower(strings.TrimSpace(f.Q)))+"%")
	}
	if f.NAA != "" {
		where, args = append(where, "l.naa = ?"), append(args, f.NAA)
	}
	if f.Site != "" {
		where, args = append(where, "l.site = ?"), append(args, f.Site)
	}
	if f.MinBytes > 0 {
		where, args = append(where, "l.size_bytes >= ?"), append(args, f.MinBytes)
	}
	if f.Kind == "stale_rdm" {
		where = append(where, "l.rdm_no_hosts = 1")
	} else if f.Kind == KindOrphan {
		where = append(where, "l.kind IN ('"+kuparashit.KindUnused+"', '"+KindNoHost+"')")
	} else if f.Kind != "" {
		where, args = append(where, "l.kind = ?"), append(args, f.Kind)
	}
	if f.NAAs != nil {
		if len(f.NAAs) == 0 {
			return "", nil, "", true
		}
		where = append(where, "l.naa IN (?"+strings.Repeat(",?", len(f.NAAs)-1)+")")
		for _, n := range f.NAAs {
			args = append(args, n)
		}
	}
	if f.IDs != nil {
		iw, a := idSet("l.id", f.IDs)
		where, args = append(where, iw), append(args, a)
	}
	if f.NAA == "" && f.NAAs == nil && f.IDs == nil { // lists, not lookups: no excluded NetApp LUNs
		where = append(where, notExcludedSQL)
	}
	if len(where) > 0 {
		w = " WHERE " + strings.Join(where, " AND ")
	}
	return w, args, rank, false
}

// lunArraySQL and lunGroupSQL are the PowerMax array and first storage group
// a LUN row shows, and lunSizeSQL its size: the datastore's, else the PowerMax
// or PowerFlex volume's. The builder stores them in luns.pm_array, pm_group
// and size_bytes (addCounts); reads use those columns.
const lunArraySQL = "COALESCE((SELECT m.array FROM pmax_volumes m WHERE m.lun_id = l.id ORDER BY m.id LIMIT 1), '')"
const lunGroupSQL = "COALESCE((SELECT min(g.sg) FROM pmax_volumes m JOIN pmax_vol_sgs g ON g.volume = m.id WHERE m.lun_id = l.id), '')"

const lunSizeSQL = `COALESCE((SELECT max(d.size_bytes) FROM datastores d WHERE d.naa = l.naa),
           (SELECT max(m.size_bytes) FROM pmax_volumes m WHERE m.lun_id = l.id),
           (SELECT max(f.size_bytes) FROM pflex_volumes f WHERE f.lun_id = l.id),
           (SELECT max(o.size_bytes) FROM ontap_luns o WHERE o.lun_id = l.id), 0)`

// LUNKey is one LUN and the storage group its row shows.
type LUNKey struct {
	NAA, Array, Group string
	// Sys and Vol: the NetApp cluster and "svm/volume/lun", or the PowerFlex
	// system and volume (luns.sys, luns.vol), for per-LUN sorting.
	Sys, Vol string
	// Dev: "array/device" of its PowerMax device ("" for none). An NVMe
	// device's NAA is eui.<NGUID>, not the naa label of its device series.
	Dev string
}

// LUNKeys returns every LUN that matches the filter, in NAA order, with the
// storage group its row shows. The API sorts these by that group's latency or IOPS.
func (s *Snapshot) LUNKeys(ctx context.Context, f LUNFilter) ([]LUNKey, error) {
	if lunIndexed(f) {
		return s.lunKeysIndexed(ctx, f)
	}
	return s.lunKeysSQL(ctx, f)
}

// lunKeysSQL is LUNKeys through SQLite, for any filter.
func (s *Snapshot) lunKeysSQL(ctx context.Context, f LUNFilter) ([]LUNKey, error) {
	w, args, _, none := s.lunWhere(ctx, f)
	if none {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT l.naa, l.pm_array, l.pm_group, l.sys, l.vol, COALESCE((SELECT m.array || '/' || m.dev_id FROM pmax_volumes m WHERE m.lun_id = l.id ORDER BY m.array = l.pm_array DESC, m.id LIMIT 1), '') FROM luns l"+w+" ORDER BY l.naa", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LUNKey
	for rows.Next() {
		var k LUNKey
		if err := rows.Scan(&k.NAA, &k.Array, &k.Group, &k.Sys, &k.Vol, &k.Dev); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// LUNOrder returns every LUN that matches f, ordered by size or by storage
// group ("size", "group", "-" first for descending), as the LUN list orders
// them. Those keys are worked out per row, so the API keeps this order for
// the snapshot and reads one page at a time.
func (s *Snapshot) LUNOrder(ctx context.Context, f LUNFilter, sort string) ([]string, error) {
	col := map[string]string{"size": "l.size_bytes", "group": "l.pm_group"}[strings.TrimPrefix(sort, "-")]
	if col == "" {
		return nil, fmt.Errorf("cannot order LUNs by %q", sort)
	}
	if lunIndexed(f) {
		return s.lunOrderIndexed(ctx, f, sort)
	}
	return s.lunOrderSQL(ctx, f, sort, col)
}

// lunOrderSQL is LUNOrder through SQLite, for any filter.
func (s *Snapshot) lunOrderSQL(ctx context.Context, f LUNFilter, sort, col string) ([]string, error) {
	w, args, _, none := s.lunWhere(ctx, f)
	if none {
		return nil, nil
	}
	ob := orderBy(sort, map[string]string{"size": "k, l.naa", "group": "k, l.naa"}, "")
	rows, err := s.db.QueryContext(ctx, "SELECT l.naa, "+col+" AS k FROM luns l"+w+" ORDER BY "+ob, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	var naa string
	var k any
	for rows.Next() {
		if err := rows.Scan(&naa, &k); err != nil {
			return nil, err
		}
		out = append(out, naa)
	}
	return out, rows.Err()
}

// ListLUNs returns one page of LUNs, optionally of one kind.
func (s *Snapshot) ListLUNs(ctx context.Context, f LUNFilter, p Page) ([]LUNRow, int, error) {
	p = p.clamp()
	w, args, rank, none := s.lunWhere(ctx, f)
	if none {
		return nil, 0, nil
	}
	from := " FROM luns l"
	if rank != "" {
		// The rank join holds exactly the LUNs of the listed groups: drive the
		// query from it rather than also testing each LUN against the list.
		nf := f
		nf.Groups = nil
		w, args, _, _ = s.lunWhere(ctx, nf)
		from += rank
	}
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*)"+from+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	ob := orderBy(p.Sort, map[string]string{"naa": "l.naa", "kind": "l.kind, l.naa", "hosts": "l.host_count, l.naa", "vms": "l.vm_count, l.naa",
		"size": "size_b, l.naa", "group": "grp, l.naa", "site": "l.site, l.naa"}, "l.naa")
	sortCol := ""
	switch strings.TrimPrefix(p.Sort, "-") {
	case "size":
		sortCol = ", l.size_bytes AS size_b"
	case "group":
		sortCol = ", l.pm_group AS grp"
	}
	if rank != "" && p.Sort == "" {
		ob, sortCol = "rk.r, l.naa", ""
	}
	// Two steps: pick the page's ids first, then fill in the columns for those
	// rows only. One query with ORDER BY would make SQLite work out every
	// correlated column for every matching LUN before it sorts.
	ids, err := s.int64s(ctx, "SELECT l.id"+sortCol+from+w+" ORDER BY "+ob+" LIMIT ? OFFSET ?", append(args, p.Limit, p.Offset)...)
	if err != nil || len(ids) == 0 {
		return nil, total, err
	}
	in := make([]any, len(ids))
	pos := make(map[int64]int, len(ids))
	for i, id := range ids {
		in[i], pos[id] = id, i
	}
	rows, err := s.db.QueryContext(ctx, `SELECT l.id, l.naa, l.kind, l.rdm_no_hosts, l.host_count, l.datastore_count, l.rdm_vm_count,
  l.vm_count,
  COALESCE((SELECT group_concat(name, ', ') FROM (SELECT DISTINCT d.name FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id WHERE dd.naa = l.naa LIMIT 5)),''),
  l.size_bytes,
  COALESCE((SELECT m.array || char(9) || m.dev_id FROM pmax_volumes m WHERE m.lun_id = l.id ORDER BY m.id LIMIT 1), ''),
  l.pm_group,
  COALESCE((SELECT group_concat(name, ', ') FROM (SELECT v.name FROM vm_rdms r JOIN vms v ON v.id = r.vm_id WHERE r.lun_id = l.id ORDER BY v.name LIMIT 3)), ''),
  l.sys, l.vol, l.site
FROM luns l WHERE l.id IN (?`+strings.Repeat(",?", len(ids)-1)+")", in...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]LUNRow, len(ids))
	for rows.Next() {
		var r LUNRow
		var id int64
		var dev string
		if err := rows.Scan(&id, &r.NAA, &r.Kind, &r.RDMNoHosts, &r.Hosts, &r.Datastores, &r.RDMVMs, &r.VMs, &r.DatastoreNames, &r.SizeBytes, &dev, &r.Group, &r.RDMNames, &r.System, &r.Volume, &r.Site); err != nil {
			return nil, 0, err
		}
		r.Array, r.Device, _ = strings.Cut(dev, "\t")
		out[pos[id]] = r
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := s.markUnread(ctx, out, ids); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// int64s runs a query whose first column is an integer and returns that column.
func (s *Snapshot) int64s(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	cols, _ := rows.Columns()
	dst := make([]any, len(cols))
	var id int64
	dst[0] = &id
	for i := 1; i < len(dst); i++ {
		dst[i] = new(any)
	}
	for rows.Next() {
		if err := rows.Scan(dst...); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// LUNDetail is the device page with its delete check.
type LUNDetail struct {
	LUNRow
	DatastoreRefs []string // vc/name
	RDMVMRefs     []string
	HostRefs      []string
	VMRefs        []string // every VM whose path reaches it
	HomeVMs       int      // VMs whose home datastore is on it
	ListedVMs     int      // VMs the export lists on a datastore on it (home or not, with a host or not)
	// OneDSPerVM are the vCenters with a datastore on it whose export names
	// one datastore per VM: a VM with only a second disk here is missing.
	OneDSPerVM []string
	// VMCountNote replaces an exact VM count when OneDSPerVM is set.
	VMCountNote string `json:",omitempty"`
	PowerFlex   *PFVolume
	VAST        *VASTVolume `json:",omitempty"`
	PowerMax    *PMVolume
	NetApp      *NALUN   // the ONTAP LUN, when Harvest reports its serial
	PVCs        []PVCRef // OpenShift claims on this device
	OpenShift   bool     // every configured OpenShift cluster was read (and recently)
	// OpenShiftUnread are configured clusters not read, as "name (why)".
	OpenShiftUnread []string
	// PartialVCs are the vCenters of its hosts and RDM VMs whose export was
	// read in part, as "vc (left out ...)" (partial.go).
	PartialVCs []string `json:",omitempty"`
	Delete     DeleteCheck
}

// PVCRef is one OpenShift persistent volume on a device.
type PVCRef struct {
	Cluster, PV, Claim, Phase string
	Pods                      []string
}

// PMVolume is the PowerMax device behind a LUN.
type PMVolume struct {
	Unisphere, Array, Device, Name string
	SizeBytes                      int64
	StorageGroups                  []string
	// Masking is who its storage groups are masked to (LUN page only; nil
	// on lists).
	Masking *PMMasking `json:",omitempty"`
	// Twins are the other arrays' devices with the same NAA (SRDF/Metro R2,
	// a migration target), as "array/device".
	Twins []string `json:",omitempty"`
	// TwinGroups are each twin's storage groups ("array/device" -> groups):
	// their SRDF and SnapVX hold a removal too.
	TwinGroups map[string][]string `json:",omitempty"`
	// SRP: the pool it draws from, set by the API on an array with one SRP
	// (api/vmsrp.go), so the LUN page names and links it. "" otherwise.
	SRP string `json:",omitempty"`
}

// PMMasking says who a device's storage groups are masked to, for the
// delete check: a host outside VMware in a masking view may use the device.
type PMMasking struct {
	Read    bool     // the array's masking views were read
	Views   []string // masking views of its storage groups
	Foreign []string // initiator groups holding an initiator that is no ESXi HBA SANset reads
	Unread  []string // initiator groups in its views whose initiators were not read
}

// pmaxMasking reads the masking of one device's storage groups.
func (s *Snapshot) pmaxMasking(ctx context.Context, array string, sgs []string) (*PMMasking, error) {
	m := &PMMasking{}
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM pmax_masking_read WHERE array = ?", array).Scan(&n); err != nil {
		return nil, err
	}
	if m.Read = n > 0; !m.Read || len(sgs) == 0 {
		return m, nil
	}
	foreign, unread := map[string]bool{}, map[string]bool{}
	err := s.eachIn(ctx, `SELECT v.name, v.ig,
 NOT EXISTS (SELECT 1 FROM pmax_ig_wwpns i WHERE i.array = v.array AND i.ig = v.ig),
 EXISTS (SELECT 1 FROM pmax_ig_wwpns i WHERE i.array = v.array AND i.ig = v.ig AND NOT EXISTS (SELECT 1 FROM hbas h WHERE h.wwpn = i.wwpn))
FROM pmax_mviews v WHERE v.array = `+sqlQuote(array)+` AND v.sg IN (%s) ORDER BY v.name`, sgs, func(rs *sql.Rows) error {
		var name, ig string
		var none, other bool
		if err := rs.Scan(&name, &ig, &none, &other); err != nil {
			return err
		}
		m.Views = append(m.Views, name)
		switch {
		case none || ig == "":
			unread[cmp.Or(ig, "(none) in view "+name)] = true
		case other:
			foreign[ig] = true
		}
		return nil
	})
	m.Foreign, m.Unread = sortedKeys(foreign), sortedKeys(unread)
	return m, err
}

func (s *Snapshot) pmaxVolume(ctx context.Context, naa string) (*PMVolume, error) {
	var v PMVolume
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT m.id, m.source, m.array, m.dev_id, COALESCE(m.name,''), COALESCE(m.size_bytes,0)
FROM pmax_volumes m JOIN luns l ON l.id = m.lun_id WHERE l.naa = ? ORDER BY m.id LIMIT 1`, naa).Scan(&id, &v.Unisphere, &v.Array, &v.Device, &v.Name, &v.SizeBytes)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if v.StorageGroups, err = s.strings(ctx, "SELECT sg FROM pmax_vol_sgs WHERE volume = ? ORDER BY sg", id); err != nil {
		return nil, err
	}
	if v.Twins, err = s.strings(ctx, `SELECT m.array || '/' || m.dev_id FROM pmax_volumes m JOIN luns l ON l.id = m.lun_id
WHERE l.naa = ? AND m.id != ? ORDER BY m.array, m.dev_id`, naa, id); err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT m.array || '/' || m.dev_id, g.sg FROM pmax_volumes m JOIN luns l ON l.id = m.lun_id
JOIN pmax_vol_sgs g ON g.volume = m.id WHERE l.naa = ? AND m.id != ? ORDER BY 1, 2`, func(rs *sql.Rows) error {
		var tw, sg string
		if err := rs.Scan(&tw, &sg); err != nil {
			return err
		}
		if v.TwinGroups == nil {
			v.TwinGroups = map[string][]string{}
		}
		v.TwinGroups[tw] = append(v.TwinGroups[tw], sg)
		return nil
	}, naa, id)
	if err != nil {
		return nil, err
	}
	v.Masking, err = s.pmaxMasking(ctx, v.Array, v.StorageGroups)
	return &v, err
}

// PFVolume is the PowerFlex volume behind a device.
type PFVolume struct {
	System, Name, Pool, Type string
	Snapshot                 bool
	SDCs                     []PFMap
}

// esxOS says whether an SDC's osType is an ESXi host. PowerFlex says "Esx";
// "ESXi" is accepted too (the SQL checks use NOT LIKE 'esx%' the same way).
func esxOS(os string) bool { return strings.HasPrefix(strings.ToLower(os), "esx") }

// PFMap is one SDC a volume is mapped to.
type PFMap struct{ SDC, IP, OS string }

// NonVMware lists SDCs that are not ESXi hosts.
func (v *PFVolume) NonVMware() []string {
	var out []string
	for _, m := range v.SDCs {
		if strings.TrimSpace(m.OS) != "" && !esxOS(m.OS) {
			out = append(out, m.SDC)
		}
	}
	return out
}

// UnknownOS lists SDCs with no osType (NVMe/TCP hosts on PowerFlex 4.5+ may
// have none): not known to be ESXi, not known to be anything else.
func (v *PFVolume) UnknownOS() []string {
	var out []string
	for _, m := range v.SDCs {
		if strings.TrimSpace(m.OS) == "" {
			out = append(out, m.SDC)
		}
	}
	return out
}

// pvcsBound: some PV on the device is Bound (or has no phase) or has a pod.
func pvcsBound(ps []PVCRef) bool {
	for _, p := range ps {
		if p.Phase == "" || p.Phase == "Bound" || len(p.Pods) > 0 {
			return true
		}
	}
	return false
}

// DeleteCheck answers "can I remove this LUN" from what SANset can see.
type DeleteCheck struct {
	Verdict string // safe_to_unmask | in_use | do_not_delete | replicated | remove_mapping_first | unmask_first | check_first
	Reason  string
	Checked []string // which sources the answer covers
	Missing []string // sources not covered yet, so the answer may be incomplete
	// Hold lists what else stops a removal or needs a check first, beyond
	// VMware and OpenShift use: replication, snapshots, no storage group.
	Hold []string `json:",omitempty"`
}

// MissingReplication is the Missing entry until the API reads replication
// state from the metrics store (the topology snapshot does not hold it).
const MissingReplication = "replication (SRDF, SnapMirror) and snapshots"

// verdictRank orders verdicts from most to least blocking.
func verdictRank(v string) int {
	switch v {
	case "do_not_delete":
		return 6
	case "in_use":
		return 5
	case "replicated":
		return 4
	case "check_first":
		// Above "unmask first": that advice says what to do before
		// removing; a check says SANset cannot vouch for that advice.
		return 3
	case "remove_mapping_first", "unmask_first":
		return 2
	}
	return 1
}

// AddHold adds a reason not to remove the device yet. The verdict only ever
// gets stricter: verdict is replicated (a pair or mirror) or check_first.
func (c *DeleteCheck) AddHold(verdict, line string) {
	c.Hold = append(c.Hold, line)
	if verdictRank(verdict) > verdictRank(c.Verdict) {
		c.Verdict, c.Reason = verdict, line
	}
}

// UnreadVCenters lists vCenters whose export did not parse at build time.
// Their hosts and VMs are unknown, so removal answers must not say safe.
func (s *Snapshot) UnreadVCenters(ctx context.Context) []string {
	var v string
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", MetaUnreadVCenters).Scan(&v)
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}

// LUN returns one LUN by NAA, or sql.ErrNoRows.
func (s *Snapshot) LUN(ctx context.Context, naa string) (*LUNDetail, error) {
	d, err := s.lun(ctx, naa)
	if errors.Is(err, sql.ErrNoRows) {
		// A link or a typed id in another spelling ("NAA.6000...", bare
		// "6000...", "0x6000...", with colons): one try
		// with the id written the way the snapshot has it.
		n := kuparashit.NormNAA(naa)
		if n != naa && n != "" {
			if d, err := s.lun(ctx, n); !errors.Is(err, sql.ErrNoRows) {
				return d, err
			}
		}
		// Bare hex has no "naa." or "eui.": a PowerFlex or NVMe id is the
		// other kind.
		if h, ok := strings.CutPrefix(n, "naa."); ok && len(h) == 32 && !strings.HasPrefix(h, "6") {
			return s.lun(ctx, "eui."+h)
		}
	}
	return d, err
}

func (s *Snapshot) lun(ctx context.Context, naa string) (*LUNDetail, error) {
	rows, _, err := s.ListLUNs(ctx, LUNFilter{NAA: naa}, Page{Limit: 1})
	if err != nil {
		return nil, err
	}
	var d LUNDetail
	found := false
	for _, r := range rows {
		if r.NAA == naa {
			d.LUNRow, found = r, true
		}
	}
	if !found {
		return nil, sql.ErrNoRows
	}
	// The datastores, RDM VMs, hosts and VMs on it in one query, each list in name order.
	err = s.each(ctx, `
SELECT 0, c.name || '/' || d.name FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id JOIN vcenters c ON c.id = d.vc_id WHERE dd.naa = ?1
UNION ALL
SELECT 1, c.name || '/' || v.name FROM vm_rdms r JOIN luns l ON l.id = r.lun_id
JOIN vms v ON v.id = r.vm_id JOIN vcenters c ON c.id = v.vc_id WHERE l.naa = ?1
UNION ALL
SELECT 2, c.name || '/' || h.name FROM host_luns hl JOIN luns l ON l.id = hl.lun_id
JOIN hosts h ON h.id = hl.host_id JOIN vcenters c ON c.id = h.vc_id WHERE l.naa = ?1
UNION ALL
SELECT DISTINCT 3, c.name || '/' || v.name FROM vm_paths p JOIN luns l ON l.id = p.lun_id
JOIN vms v ON v.id = p.vm_id JOIN vcenters c ON c.id = v.vc_id WHERE l.naa = ?1
UNION ALL
SELECT DISTINCT 4, c.name FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id JOIN vcenters c ON c.id = d.vc_id WHERE dd.naa = ?1 AND c.multi_ds = 0
UNION ALL
SELECT 5, '' FROM vms v JOIN ds_devices dd ON dd.ds_id = v.datastore_id WHERE dd.naa = ?1
UNION ALL
SELECT DISTINCT 6, CAST(vd.vm_id AS TEXT) FROM vm_datastores vd JOIN ds_devices dd ON dd.ds_id = vd.ds_id WHERE dd.naa = ?1
ORDER BY 1, 2`, func(rs *sql.Rows) error {
		var k int
		var ref string
		if err := rs.Scan(&k, &ref); err != nil {
			return err
		}
		switch k {
		case 0:
			d.DatastoreRefs = append(d.DatastoreRefs, ref)
		case 1:
			d.RDMVMRefs = append(d.RDMVMRefs, ref)
		case 2:
			d.HostRefs = append(d.HostRefs, ref)
		case 3:
			d.VMRefs = append(d.VMRefs, ref)
		case 4:
			d.OneDSPerVM = append(d.OneDSPerVM, ref)
		case 5:
			d.HomeVMs++
		case 6:
			d.ListedVMs++
		}
		return nil
	}, naa)
	if err != nil {
		return nil, err
	}
	if d.PowerFlex, err = s.pflexVolume(ctx, naa); err != nil {
		return nil, err
	}
	if d.PowerMax, err = s.pmaxVolume(ctx, naa); err != nil {
		return nil, err
	}
	if d.VAST, err = s.vastVolume(ctx, naa); err != nil {
		return nil, err
	}
	na, err := s.netappLUNs(ctx, []string{naa})
	if err != nil {
		return nil, err
	}
	d.NetApp = na[naa]
	if l := d.NetApp; l != nil && s.hasTable(ctx, "ontap_lun_maps") {
		_ = s.each(ctx, "SELECT DISTINCT igroup FROM ontap_lun_maps WHERE cluster = ? AND svm = ? AND volume = ? AND lun = ? ORDER BY igroup", func(rs *sql.Rows) error {
			var g string
			if err := rs.Scan(&g); err != nil {
				return err
			}
			l.Igroups = append(l.Igroups, g)
			return nil
		}, l.Cluster, l.SVM, l.Volume, l.LUN)
	}
	if d.PVCs, err = s.pvcs(ctx, naa); err != nil {
		return nil, err
	}
	cov, err := s.openShift(ctx)
	if err != nil {
		return nil, err
	}
	d.OpenShift, d.OpenShiftUnread = cov.Read, cov.Unread
	if len(d.DatastoreRefs) > 0 && len(d.OneDSPerVM) > 0 {
		d.VMCountNote = fmt.Sprintf("VMs homed here: %d. VMs with only a second disk here are not in the export: check first.", d.HomeVMs)
	}
	d.PartialVCs = partialOf(s.PartialVCenters(ctx), d.HostRefs, d.RDMVMRefs, d.DatastoreRefs)
	d.Delete = deleteCheck(&d)
	return &d, nil
}

// VASTVolume is the VAST block volume behind a device, with its block hosts.
type VASTVolume struct {
	Source, Cluster, Name, View, Tenant, State string
	SizeBytes, UsedBytes                       int64
	Hosts                                      []VASTMap
}

// VASTMap is one block host a VAST volume is mapped to. ESXi: SANset matched
// it to an ESXi host (by name or NQN).
type VASTMap struct {
	Name, NQN string
	ESXi      bool
}

func (s *Snapshot) vastVolume(ctx context.Context, naa string) (*VASTVolume, error) {
	if !s.hasTable(ctx, "vast_volumes") {
		return nil, nil
	}
	var v VASTVolume
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT x.id, x.source, x.cluster, x.name, COALESCE(x.view,''), COALESCE(x.tenant,''), COALESCE(x.state,''), x.size_bytes, x.used_bytes
FROM vast_volumes x JOIN luns l ON l.id = x.lun_id WHERE l.naa = ? ORDER BY x.id LIMIT 1`, naa).Scan(&id, &v.Source, &v.Cluster, &v.Name, &v.View, &v.Tenant, &v.State, &v.SizeBytes, &v.UsedBytes)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT m.host, COALESCE(h.nqn,''), h.host_id IS NOT NULL FROM vast_maps m
LEFT JOIN vast_hosts h ON h.cluster = ?2 AND h.name = m.host WHERE m.volume = ?1 ORDER BY m.host`, func(rs *sql.Rows) error {
		var m VASTMap
		if err := rs.Scan(&m.Name, &m.NQN, &m.ESXi); err != nil {
			return err
		}
		v.Hosts = append(v.Hosts, m)
		return nil
	}, id, v.Cluster)
	return &v, err
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return append(slices.Clone(s[:n]), fmt.Sprintf("and %d more", len(s)-n))
	}
	return s
}

func (s *Snapshot) pflexVolume(ctx context.Context, naa string) (*PFVolume, error) {
	var v PFVolume
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT p.id, p.system, p.name, COALESCE(p.pool,''), COALESCE(p.type,''), p.snapshot
FROM pflex_volumes p JOIN luns l ON l.id = p.lun_id WHERE l.naa = ? LIMIT 1`, naa).Scan(&id, &v.System, &v.Name, &v.Pool, &v.Type, &v.Snapshot)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT sdc, COALESCE(ip,''), COALESCE(os,'') FROM pflex_maps WHERE volume = ? ORDER BY sdc", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m PFMap
		if err := rows.Scan(&m.SDC, &m.IP, &m.OS); err != nil {
			return nil, err
		}
		v.SDCs = append(v.SDCs, m)
	}
	return &v, rows.Err()
}

func (s *Snapshot) pvcs(ctx context.Context, naa string) ([]PVCRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, p.cluster, p.name, COALESCE(p.claim,''), COALESCE(p.phase,'')
FROM ocp_pvs p WHERE p.id IN (
  SELECT p.id FROM ocp_pvs p JOIN luns l ON l.id = p.lun_id WHERE l.naa = ?1
  UNION
  SELECT o.id FROM luns l JOIN ontap_luns n ON n.lun_id = l.id JOIN ocp_pvs o ON o.ontap_volume = n.volume
  WHERE l.naa = ?1 AND o.ontap_lun IS NULL AND COALESCE(o.protocol, '') != 'file') -- Trident ontap-san: one LUN in the PV's FlexVol
ORDER BY p.cluster, p.name`, naa)
	if err != nil {
		return nil, err
	}
	var out []PVCRef
	var ids []string
	at := map[int64]int{}
	for rows.Next() {
		var r PVCRef
		var id int64
		if err := rows.Scan(&id, &r.Cluster, &r.PV, &r.Claim, &r.Phase); err != nil {
			rows.Close()
			return nil, err
		}
		at[id] = len(out)
		out, ids = append(out, r), append(ids, fmt.Sprint(id))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The pods of every PV in one query.
	err = s.eachIn(ctx, "SELECT pv, pod FROM ocp_pods WHERE pv IN (%s) ORDER BY pv, pod", ids, func(rs *sql.Rows) error {
		var id int64
		var pod string
		if err := rs.Scan(&id, &pod); err != nil {
			return err
		}
		out[at[id]].Pods = append(out[at[id]].Pods, pod)
		return nil
	})
	return out, err
}

// OCPCoverage tells how much of OpenShift the build read.
type OCPCoverage struct {
	Read   bool     // at least one cluster read and none missing
	Unread []string // "name (why)": configured clusters not read, or read too long ago
}

// shortWhy keeps a removal panel short: the first 60 characters of a
// source's failure (the whole text is on Settings > Sources). A cluster
// whose sign-in is refused said the full 200-character hint in every line.
func shortWhy(why string) string {
	why = strings.TrimSpace(why)
	if i := strings.Index(why, "; source said"); i > 0 {
		why = why[:i]
	}
	if r := []rune(why); len(r) > 60 {
		why = strings.TrimSpace(string(r[:59])) + "…"
	}
	return why
}

// Note is the reason OpenShift does not prove a device unused ("" when it does).
func (c OCPCoverage) Note() string {
	switch {
	case len(c.Unread) == 1:
		return "OpenShift cluster " + c.Unread[0] + " was not read"
	case len(c.Unread) > 1:
		return "OpenShift clusters " + strings.Join(c.Unread, ", ") + " were not read"
	case !c.Read:
		return "SANset reads no OpenShift cluster"
	}
	return ""
}

// openShift reads the build's OpenShift coverage (once: a snapshot never changes).
func (s *Snapshot) openShift(ctx context.Context) (OCPCoverage, error) {
	s.ocpMu.Lock()
	defer s.ocpMu.Unlock()
	if s.ocpCov != nil {
		return *s.ocpCov, nil
	}
	var cov OCPCoverage
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM ocp_clusters").Scan(&n); err != nil {
		return cov, err
	}
	err := s.each(ctx, "SELECT name, why FROM ocp_unread ORDER BY name", func(rs *sql.Rows) error {
		var name, why string
		if err := rs.Scan(&name, &why); err != nil {
			return err
		}
		cov.Unread = append(cov.Unread, name+" ("+shortWhy(why)+")")
		return nil
	})
	if err != nil {
		return OCPCoverage{}, err
	}
	cov.Read = n > 0 && len(cov.Unread) == 0
	s.ocpCov = &cov
	return cov, nil
}

func deleteCheck(d *LUNDetail) DeleteCheck {
	c := DeleteCheck{
		Checked: []string{"VMware datastores, RDMs and host visibility (kuparashit)"},
		Missing: []string{"non-VMware hosts in masking views", MissingReplication},
	}
	if d.OpenShift {
		c.Checked = append(c.Checked, "OpenShift persistent volumes")
	} else {
		m := "OpenShift PVCs"
		if len(d.OpenShiftUnread) > 0 {
			m += " on " + strings.Join(d.OpenShiftUnread, ", ")
		}
		c.Missing = append([]string{m}, c.Missing...)
	}
	var claims []string
	for _, p := range d.PVCs {
		n := p.Cluster + "/" + p.PV
		if p.Claim != "" {
			n = p.Cluster + "/" + p.Claim
		}
		if p.Phase != "" && p.Phase != "Bound" {
			n += " (" + p.Phase + ")"
		}
		claims = append(claims, n)
	}
	var nonVMware, unknownOS []string
	if d.PowerFlex != nil {
		unknownOS = d.PowerFlex.UnknownOS()
		c.Checked = append(c.Checked, "PowerFlex SDC mappings")
		nonVMware = d.PowerFlex.NonVMware()
	}
	var vastOther []string // VAST block hosts that are not ESXi hosts SANset knows
	if d.VAST != nil {
		c.Checked = append(c.Checked, "VAST block host mappings")
		for _, h := range d.VAST.Hosts {
			if !h.ESXi {
				vastOther = append(vastOther, h.Name)
			}
		}
	}
	// Holds that need no metrics: a snapshot, a device no host can reach.
	var hold []string
	if d.PowerFlex != nil && d.PowerFlex.Snapshot {
		hold = append(hold, "It is a PowerFlex snapshot: a restore point. Check with its owner first.")
	}
	if d.PowerMax != nil && d.Kind == KindNoHost {
		if len(d.PowerMax.StorageGroups) == 0 {
			hold = append(hold, "In no storage group, so no host can reach it. SANset reads SRDF and SnapVX per storage group, "+
				"so it cannot tell whether this device is a replication or snapshot target. Check on the array first.")
		} else {
			hold = append(hold, fmt.Sprintf("No ESXi host or OpenShift PV uses it, but it is in storage group %s: a masking view may give it to hosts SANset does not read.",
				strings.Join(d.PowerMax.StorageGroups, ", ")))
		}
	}
	if u := d.NotRead; u != nil {
		c.Missing = append([]string{"the device's array (" + u.Platform + " " + u.Array + " not read)"}, c.Missing...)
		hold = append(hold, "Its array "+u.Array+" is not read ("+u.Reason+"), so SANset cannot see its masking, replication or snapshots. Check on the array first.")
	}
	if d.Kind == KindNoNAA && d.VAST != nil {
		hold = append(hold, "VAST maps this volume to hosts that list no device SANset can match. Check its block hosts on the cluster first.")
	} else if d.Kind == KindNoNAA {
		hold = append(hold, "Harvest reports this NetApp LUN without a serial, so SANset cannot tell which hosts see it. Check its igroup on the cluster first.")
	}
	if d.NetApp != nil && d.Kind == KindNoHost {
		hold = append(hold, "No ESXi host sees it. SANset does not read ONTAP igroups, so another host may use it. Check on the cluster first.")
	}
	switch {
	case d.Kind == "conflict":
		c.Verdict, c.Reason = "do_not_delete", fmt.Sprintf("It backs datastore %s and is also mapped as an RDM to %d VMs.", strings.Join(d.DatastoreRefs, ", "), len(d.RDMVMRefs))
	case d.Kind == "datastore":
		refs := strings.Join(d.DatastoreRefs, ", ")
		c.Verdict, c.Reason = "in_use", fmt.Sprintf("It backs datastore %s, used by %d VMs.", refs, max(len(d.VMRefs), d.ListedVMs))
		switch {
		case d.VMCountNote != "":
			// The export names one datastore per VM: the count is a floor.
			c.Reason = fmt.Sprintf("It backs datastore %s. %s", refs, d.VMCountNote)
		case d.ListedVMs == 0:
			c.Reason = fmt.Sprintf("It backs datastore %s. No VM disk is listed there, but files (ISOs, templates, backups) may be. Check first.", refs)
		}
		if d.ListedVMs == 0 && len(d.VMRefs) == 0 {
			// No VM listed on it: Reclaim lists it as an empty datastore to check,
			// so the LUN page says the same ("Check first", not "in use").
			c.Verdict = "check_first"
			c.Reason += " Then unmount it and unmask the LUN."
		}
	case d.RDMNoHosts:
		verb := "maps"
		if len(d.RDMVMRefs) > 1 {
			verb = "map"
		}
		c.Verdict, c.Reason = "remove_mapping_first", fmt.Sprintf("No host sees it, but %s still %s it as an RDM. Remove the stale mapping first.", strings.Join(d.RDMVMRefs, ", "), verb)
	case d.Kind == "rdm":
		c.Verdict, c.Reason = "in_use", fmt.Sprintf("It is an RDM of %s.", strings.Join(d.RDMVMRefs, ", "))
	case len(claims) > 0 && !pvcsBound(d.PVCs):
		// Every PV on it is Released, Failed or Available with no pod: Reclaim
		// lists it as an unbound PV to check, so the LUN page says the same.
		c.Verdict, c.Reason = "check_first", fmt.Sprintf("OpenShift PV %s: no claim is bound and no pod uses it. Ask the namespace owner first; a Retain PV may hold data on purpose.", strings.Join(claims, ", "))
	case len(claims) > 0:
		c.Verdict, c.Reason = "in_use", fmt.Sprintf("OpenShift uses it: %s.", strings.Join(claims, ", "))
	case len(nonVMware) > 0:
		c.Verdict, c.Reason = "in_use", fmt.Sprintf("PowerFlex maps it to non-VMware hosts: %s.", strings.Join(nonVMware, ", "))
	case len(vastOther) > 0:
		c.Verdict, c.Reason = "in_use", fmt.Sprintf("VAST maps it to hosts that are not ESXi hosts SANset reads: %s.", strings.Join(firstN(vastOther, 10), ", "))
	case len(unknownOS) > 0:
		c.Verdict, c.Reason = "check_first", fmt.Sprintf("PowerFlex maps it to hosts that report no operating system (%s), for example NVMe/TCP hosts. SANset cannot tell whether they are VMware: ask their owner first.", strings.Join(unknownOS, ", "))
	case d.Hosts > 0:
		c.Verdict, c.Reason = "unmask_first", fmt.Sprintf("No datastore or VM uses it, but %d hosts still see it. "+
			"Unmask it from them, rescan, then delete.", d.Hosts)
	case d.VAST != nil && len(d.VAST.Hosts) > 0:
		c.Verdict, c.Reason = "unmask_first", fmt.Sprintf("No host reports it, but VAST still maps it to %d hosts. Unmap it on the cluster first.", len(d.VAST.Hosts))
	case d.PowerFlex != nil && len(d.PowerFlex.SDCs) > 0:
		c.Verdict, c.Reason = "unmask_first", fmt.Sprintf("No host reports it, but PowerFlex still maps it to %d SDCs. Unmap it first.", len(d.PowerFlex.SDCs))
		var sdcs []string
		for _, m := range d.PowerFlex.SDCs {
			sdcs = append(sdcs, m.SDC)
		}
		hold = append(hold, fmt.Sprintf("PowerFlex maps it to ESXi SDCs %s, but no ESXi host SANset reads reports it: "+
			"those hosts may be in a vCenter SANset does not read and keep a datastore on it. Check them first.", strings.Join(sdcs, ", ")))
	case d.PowerFlex != nil:
		// The one "safe" answer: the array itself says no host can reach it.
		c.Verdict, c.Reason = "safe_to_unmask", "No VMware host, datastore or VM uses or sees it."
		// Not proven without OpenShift: a worker node may use it over FC
		// (the Reclaim page says the same: not safe when OpenShift is not read).
		if !d.OpenShift && len(hold) == 0 {
			cov := OCPCoverage{Unread: d.OpenShiftUnread}
			hold = append(hold, cov.Note()+", so a persistent volume may still use it. Check first.")
		}
	default:
		// No ESXi host, datastore, RDM or PV, but no array says no host can
		// reach it either: never "safe" on the word of what SANset reads.
		// Its holds give the reason; the line below only when none does.
		c.Verdict = ""
	}
	hold = append(hold, partialHolds(d, c.Verdict)...)
	if c.Verdict == "unmask_first" || c.Verdict == "safe_to_unmask" || c.Verdict == "" {
		hold = append(hold, otherUsers(d)...)
	}
	for _, h := range hold {
		c.AddHold("check_first", h)
	}
	if c.Verdict == "" {
		c.Verdict, c.Reason = "check_first", "No VMware host, datastore, VM or OpenShift PV that SANset reads uses it, but no array says no host can reach it. Check on the array first."
	}
	// Hosts outside VMware are covered when the array names every host it gives the device to:
	// PowerFlex SDC mappings, or PowerMax masking views whose initiators were all read.
	outside := func(m string) bool { return m == "non-VMware hosts in masking views" }
	switch pm := d.PowerMax; {
	case d.PowerFlex != nil:
		c.Missing = slices.DeleteFunc(c.Missing, outside)
	case pm != nil && pm.Masking != nil && pm.Masking.Read && len(pm.Masking.Views) > 0 && len(pm.Masking.Unread) == 0:
		c.Missing = slices.DeleteFunc(c.Missing, outside)
		c.Checked = append(c.Checked, "masking views and their initiators (Unisphere)")
	}
	return c
}

// tinyDevice is the size under which a device that hosts see without a
// datastore is most likely a gatekeeper or a vVol protocol endpoint.
const tinyDevice = 64 << 20

// otherUsers lists why hosts SANset does not read may still use a device
// that no VMware or OpenShift object it reads uses: a masking view to
// initiators that are no ESXi HBA, masking not read, a twin on another
// array, ONTAP igroups (never read), or no array read at all.
func otherUsers(d *LUNDetail) []string {
	var out []string
	if pm := d.PowerMax; pm != nil {
		if len(pm.Twins) > 0 {
			out = append(out, fmt.Sprintf("The same device id is also on %s (SRDF/Metro or a migration): SANset judged only %s/%s. Check every array first.",
				strings.Join(pm.Twins, ", "), pm.Array, pm.Device))
		}
		m := pm.Masking
		switch {
		case len(pm.StorageGroups) == 0:
			// Its own hold (no storage group) when no host sees it.
			if d.Hosts > 0 {
				out = append(out, "Hosts see it, but Unisphere lists it in no storage group: the array data may be out of date. Check on the array first.")
			}
		case m == nil || !m.Read:
			out = append(out, fmt.Sprintf("The masking views of array %s were not read, so hosts outside VMware that storage group %s is masked to are unknown. Check first.",
				pm.Array, strings.Join(pm.StorageGroups, ", ")))
		case len(m.Views) == 0 && d.Hosts > 0:
			out = append(out, fmt.Sprintf("Hosts see it, but no masking view names storage group %s: it may be masked through a parent storage group SANset does not read. Check first.",
				strings.Join(pm.StorageGroups, ", ")))
		}
		if m != nil && len(m.Foreign) > 0 {
			out = append(out, fmt.Sprintf("Storage group %s is masked to initiator group %s, with hosts that are no ESXi host SANset reads (Windows, Linux, OpenShift nodes, another vCenter). Check with them first.",
				strings.Join(pm.StorageGroups, ", "), strings.Join(m.Foreign, ", ")))
		}
		if m != nil && len(m.Unread) > 0 {
			out = append(out, fmt.Sprintf("The initiators of initiator group %s were not read, so other hosts may use it. Check first.", strings.Join(m.Unread, ", ")))
		}
		if d.Hosts > 0 && pm.SizeBytes > 0 && pm.SizeBytes <= tinyDevice {
			out = append(out, fmt.Sprintf("It is only %d MB and hosts see it without a datastore: most likely a gatekeeper or a vVol protocol endpoint. Check first.", pm.SizeBytes>>20))
		}
	}
	if pf := d.PowerFlex; pf != nil && len(pf.SDCs) == 0 && d.Hosts > 0 {
		out = append(out, fmt.Sprintf("%d hosts see it, but PowerFlex maps it to no SDC: the PowerFlex data may be out of date. Check on the system first.", d.Hosts))
	}
	if d.NetApp != nil && d.Kind != KindNoHost { // KindNoHost has its own igroup hold
		out = append(out, "SANset does not read ONTAP igroups, so a host outside VMware may use it too. Check on the cluster first.")
	}
	if d.PowerMax == nil && d.NetApp == nil && d.PowerFlex == nil {
		out = append(out, "SANset reads no array this device is on (no Unisphere, Harvest or PowerFlex match), so hosts outside VMware, replication and snapshots are unknown. Check on the array first.")
	}
	return out
}

// Summary is the Home page's estate counts.
type Summary struct {
	VCenters, Clusters, Hosts, VMs, Datastores, LUNs int
	Snapshots                                        int // PowerFlex snapshots seen as devices: not in LUNs
	LUNsByKind                                       map[string]int
	Issues                                           map[string]int
	BuiltAt                                          string
}

// Summary counts the estate.
func (s *Snapshot) Summary(ctx context.Context) (*Summary, error) {
	sm := &Summary{LUNsByKind: map[string]int{}}
	err := s.db.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM vcenters), (SELECT count(DISTINCT vc_id || '/' || cluster) FROM hosts WHERE cluster != ''),
 (SELECT count(*) FROM hosts), (SELECT count(*) FROM vms), (SELECT count(*) FROM datastores), (SELECT count(*) FROM luns WHERE id NOT IN `+snapLUNs+`),
 (SELECT value FROM meta WHERE key = 'built_at'), (SELECT count(*) FROM luns WHERE id IN `+snapLUNs+`)`).Scan(&sm.VCenters, &sm.Clusters, &sm.Hosts, &sm.VMs, &sm.Datastores, &sm.LUNs, &sm.BuiltAt, &sm.Snapshots)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT kind, count(*) FROM luns WHERE id NOT IN "+snapLUNs+" GROUP BY kind")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		sm.LUNsByKind[k] = n
	}
	var stale int
	s.db.QueryRowContext(ctx, "SELECT count(*) FROM luns WHERE rdm_no_hosts = 1 AND id NOT IN "+snapLUNs).Scan(&stale)
	sm.LUNsByKind["stale_rdm"] = stale
	sm.Issues, err = s.IssueCounts(ctx)
	return sm, err
}

func (s *Snapshot) strings(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Snapshot) issues(ctx context.Context, q string, args ...any) ([]Issue, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Issue
	for rows.Next() {
		var i Issue
		if err := rows.Scan(&i.Kind, &i.VC, &i.Object, &i.Detail); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func likeContains(s string) string { return "%" + likeEscape(s) + "%" }

// sqlQuote quotes a string literal for SQLite (used only for ORDER BY ranks; values are also bound in WHERE).
// sqlQuote is v as an SQL string literal. SQLite ends the statement text at
// a NUL, so a value holding one (a pasted or crafted URL) is written as a
// blob cast to text: same value, no truncated statement.
func sqlQuote(v string) string {
	if strings.IndexByte(v, 0) >= 0 {
		return "CAST(x'" + hex.EncodeToString([]byte(v)) + "' AS TEXT)"
	}
	return "'" + strings.ReplaceAll(v, "'", "''") + "'"
}

// PowerFlexVolume is the PowerFlex volume behind a device (eui.…), or nil.
func (s *Snapshot) PowerFlexVolume(ctx context.Context, naa string) (*PFVolume, error) {
	return s.pflexVolume(ctx, naa)
}

// Has says which kinds of object the snapshot holds: vmware (vCenters),
// powermax, powerflex, netapp, mds (switches), ucs, openshift.
func (s *Snapshot) Has(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	for k, q := range map[string]string{
		"vmware":    "SELECT EXISTS(SELECT 1 FROM vcenters)",
		"powermax":  "SELECT EXISTS(SELECT 1 FROM pmax_volumes) OR EXISTS(SELECT 1 FROM pmax_ports)",
		"powerflex": "SELECT EXISTS(SELECT 1 FROM pflex_volumes) OR EXISTS(SELECT 1 FROM pflex_pools)",
		"netapp":    "SELECT EXISTS(SELECT 1 FROM ontap_volumes) OR EXISTS(SELECT 1 FROM ontap_luns)",
		"mds":       "SELECT EXISTS(SELECT 1 FROM switches)",
		"ucs":       "SELECT EXISTS(SELECT 1 FROM ucs_vhbas) OR EXISTS(SELECT 1 FROM ucs_uplinks)",
		"openshift": "SELECT EXISTS(SELECT 1 FROM ocp_clusters) OR EXISTS(SELECT 1 FROM ocp_unread)",
	} {
		var v bool
		if err := s.db.QueryRowContext(ctx, q).Scan(&v); err != nil {
			return nil, fmt.Errorf("has %s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

// idSet is a filter on row ids passed to SQLite as one JSON array, so a
// filter of 30k VMs is one bound value, not 30k.
func idSet(col string, ids []int64) (string, any) {
	b, _ := json.Marshal(ids)
	return col + " IN (SELECT value FROM json_each(?))", string(b)
}

// colonWWPN is q as the start of a WWPN in the form the topology keeps
// ("20:00:00:25:b5"), from "20000025B5", "20-00-00-25-b5" or "0x20000025b5";
// "" when q is not 8 to 16 hex digits.
func colonWWPN(q string) string {
	l := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(q)), "0x")
	b := strings.NewReplacer(":", "", "-", "", ".", "").Replace(l)
	if len(b) < 8 || len(b) > 16 || !isHex(b) {
		return ""
	}
	var sb strings.Builder
	for i := 0; i < len(b); i += 2 {
		if i > 0 {
			sb.WriteByte(':')
		}
		sb.WriteString(b[i:min(i+2, len(b))])
	}
	return sb.String()
}
