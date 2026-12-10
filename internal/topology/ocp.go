package topology

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

// PVRow is one OpenShift persistent volume on the OpenShift volumes page,
// with the device behind it.
type PVRow struct {
	Cluster, PV, Claim, Namespace string
	StorageClass, Driver, Phase   string
	Backend                       string // powermax, powerflex, fc, other (Trident, NFS, ...)
	Linked                        bool   // the device behind it is in the inventory
	Handle                        string // CSI volume handle, shown when the device is not found
	SizeBytes                     int64
	Pods                          int
	PodNames                      string // up to 3 pods that mount it
	NAA                           string // device page, when there is one
	Array, Device, Group          string // PowerMax array, device id and first storage group
	PFSystem, PFVolume, PFPool    string // PowerFlex system, volume and pool names
	// ONTAPVolume is the FlexVol Trident made for an ontap-san PV; the NVMe
	// namespace or LUN in it, its SVM and latency come from Harvest.
	ONTAPVolume string
	// NASVolume is the FlexVol of a Trident ontap-nas PV (NFS, no LUN).
	NASVolume string
	// Why: for a PV whose device is not linked, why in plain words (the
	// array is not read by SANset, the device is not on it, the handle
	// cannot be read). Empty otherwise.
	Why string `json:",omitempty"`
	// VAST: the VAST CSI PV's volume or directory (nil for other drivers).
	VAST *PVVAST `json:",omitempty"`
}

// PVVAST is what a VAST CSI PV is on: Cluster and Source are empty when
// SANset found it on no VAST cluster (Why says why).
type PVVAST struct {
	Cluster, Source string
	Kind            string // block (NVMe/TCP volume) or file (NFS/SMB directory)
	Volume          string // block: VAST volume name; file: the PV's directory name
	View            string // file: the view the directory is in (or its path when not linked)
	Path            string // file: the PV's own directory
	Quota           string // file: the quota's path, when VAST has one on it
	VIPPool         string
	Why             string `json:",omitempty"`
}

// PVFilter narrows the PV list.
type PVFilter struct {
	Q            string // part of the claim, PV, namespace, pod or NAA
	Cluster      string
	Namespace    string
	Backend      string
	StorageClass string
	// Health: "unbound" (Released, Available or Failed and still holding a device),
	// "nopods" (bound but no pod mounts it), "unlinked" (the device behind it
	// is not in the array inventory).
	Health string
	Site   string // clusters at this data center
}

// pvBackend names the array behind a PV: the CSI driver, or for static FC
// PVs the array that owns the device (powermax, powerflex, fc for any other
// FC array, ontap for Trident (ontap-san: NVMe namespace or LUN; ontap-nas:
// an NFS FlexVol), other for other file and unknown drivers).
const pvBackend = `CASE
  WHEN p.driver LIKE '%vastdata%' THEN 'vast'
  WHEN p.pflex_volume IS NOT NULL OR p.driver LIKE '%vxflexos%' OR p.driver LIKE '%powerflex%' THEN 'powerflex'
  WHEN p.driver LIKE '%powermax%' OR EXISTS (SELECT 1 FROM pmax_volumes m WHERE m.lun_id = p.lun_id) THEN 'powermax'
  WHEN p.ontap_volume IS NOT NULL OR p.driver LIKE '%trident.netapp.io%' THEN 'ontap'
  WHEN p.driver = 'fc' OR p.lun_id IS NOT NULL THEN 'fc'
  ELSE 'other' END`

// pvNamespace is the namespace part of "namespace/claim".
const pvNamespace = `CASE WHEN instr(COALESCE(p.claim,''), '/') > 0 THEN substr(p.claim, 1, instr(p.claim, '/') - 1) ELSE '' END`

// pvLinked: a PowerMax or FC PV is linked when Unisphere knows the device; a
// PowerFlex PV when the volume is in a PowerFlex inventory; a Trident SAN PV
// always (its namespace or LUN is looked up in Harvest's metrics), and a
// Trident NAS PV always (NFS: there is no LUN to miss).
const pvLinked = `(p.pflex_volume IS NOT NULL OR ` + pvVASTLinked + ` OR p.ontap_volume IS NOT NULL OR (p.driver LIKE '%trident.netapp.io%' AND COALESCE(p.protocol,'') != 'block') OR EXISTS (SELECT 1 FROM pmax_volumes m WHERE m.lun_id = p.lun_id)
  OR (p.lun_id IS NOT NULL AND EXISTS (SELECT 1 FROM luns l WHERE l.id = p.lun_id AND l.host_count > 0)))`

func (f PVFilter) where() (string, []any) {
	var where []string
	var args []any
	if f.Cluster != "" {
		where, args = append(where, "p.cluster = ?"), append(args, f.Cluster)
	}
	if f.Site != "" {
		where, args = append(where, "p.cluster IN (SELECT name FROM object_sites WHERE kind = 'ocp' AND site = ?)"), append(args, f.Site)
	}
	if f.Namespace != "" {
		where, args = append(where, "p.claim LIKE ? ESCAPE '\\'"), append(args, likeEscape(f.Namespace)+"/%")
	}
	if f.Backend != "" {
		where, args = append(where, pvBackend+" = ?"), append(args, f.Backend)
	}
	if f.StorageClass != "" {
		where, args = append(where, "p.storage_class = ?"), append(args, f.StorageClass)
	}
	switch f.Health {
	case "unbound":
		where = append(where, "p.phase IN ('Released','Available','Failed') AND (p.lun_id IS NOT NULL OR p.pflex_volume IS NOT NULL OR (p.ontap_volume IS NOT NULL AND p.protocol = 'block'))")
	case "nopods":
		where = append(where, "p.phase = 'Bound' AND p.pods = 0")
	case "unlinked":
		where = append(where, pvBackend+" != 'other'", "NOT "+pvLinked)
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		like := "%" + likeEscape(strings.ToLower(q)) + "%"
		where = append(where, `(lower(p.name) LIKE ? ESCAPE '\' OR lower(COALESCE(p.claim,'')) LIKE ? ESCAPE '\'
  OR EXISTS (SELECT 1 FROM luns l WHERE l.id = p.lun_id AND l.naa LIKE ? ESCAPE '\')
  OR EXISTS (SELECT 1 FROM ocp_pods o WHERE o.pv = p.id AND lower(o.pod) LIKE ? ESCAPE '\'))`)
		args = append(args, like, like, like, like)
	}
	if len(where) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(where, " AND "), args
}

const pvCols = `p.id, p.cluster, p.name, COALESCE(p.claim,''), ` + pvNamespace + `, COALESCE(p.storage_class,''), COALESCE(p.driver,''),
  COALESCE(p.phase,''), ` + pvBackend + `, ` + pvLinked + `, COALESCE(p.handle,''), COALESCE(p.size_bytes,0), p.pods,
  COALESCE((SELECT group_concat(pod, ', ') FROM (SELECT pod FROM ocp_pods o WHERE o.pv = p.id ORDER BY pod LIMIT 3)),''),
  COALESCE((SELECT naa FROM luns l WHERE l.id = p.lun_id),''),
  COALESCE((SELECT m.array || char(9) || m.dev_id FROM pmax_volumes m WHERE m.lun_id = p.lun_id ORDER BY m.id LIMIT 1),''),
  COALESCE((SELECT min(g.sg) FROM pmax_volumes m JOIN pmax_vol_sgs g ON g.volume = m.id WHERE m.lun_id = p.lun_id),''),
  COALESCE((SELECT f.system || char(9) || f.name || char(9) || COALESCE(f.pool,'') FROM pflex_volumes f WHERE f.id = p.pflex_volume),''),
  CASE WHEN p.protocol = 'block' THEN COALESCE(p.ontap_volume,'') ELSE '' END,
  CASE WHEN COALESCE(p.protocol,'') != 'block' THEN COALESCE(p.ontap_volume,'') ELSE '' END` + pvVASTCols

// pvVASTLinked: a VAST CSI PV is linked when SANset found its volume or directory on a VAST cluster.
const pvVASTLinked = `(p.driver LIKE '%vastdata%' AND EXISTS (SELECT 1 FROM ocp_vast o WHERE o.pv = p.id AND o.cluster IS NOT NULL))`

// pvVASTCols: the VAST cluster, source, kind, volume, path, quota path, why
// and VIP pool of a VAST CSI PV, tab-separated.
const pvVASTCols = `,
  COALESCE((SELECT COALESCE(o.cluster,'') || char(9) || COALESCE(o.source,'') || char(9) || o.kind || char(9) || COALESCE(x.name, o.volume, '') || char(9) ||
    COALESCE(o.view_path, o.path, '') || char(9) || COALESCE(o.quota_path,'') || char(9) || COALESCE(o.why,'') || char(9) || COALESCE(o.vip_pool,'') || char(9) || COALESCE(o.path,'')
    FROM ocp_vast o LEFT JOIN vast_volumes x ON x.id = o.vast_volume WHERE o.pv = p.id),'')`

// pvq fits a PV query to a snapshot built before VAST PVs were read (no
// ocp_vast table): no PV there is linked to VAST.
func (s *Snapshot) pvq(ctx context.Context, q string) string {
	if s.hasTable(ctx, "ocp_vast") {
		return q
	}
	return strings.NewReplacer(pvVASTLinked, "0", pvVASTCols, ", ''").Replace(q)
}

var pvSort = map[string]string{
	"claim":   "COALESCE(p.claim,'') = '', p.claim, p.cluster, p.name",
	"pv":      "p.name, p.cluster",
	"cluster": "p.cluster, p.claim, p.name",
	"size":    "p.size_bytes, p.cluster, p.name",
	"pods":    "p.pods, p.cluster, p.name",
	"phase":   "p.phase, p.cluster, p.name",
	"class":   "p.storage_class, p.cluster, p.name",
}

// ListPVs returns one page of OpenShift PVs and the total that match.
func (s *Snapshot) ListPVs(ctx context.Context, f PVFilter, p Page) ([]PVRow, int, error) {
	p = p.clamp()
	w, args := f.where()
	total, err := s.countPVs(ctx, w, args)
	if err != nil {
		return nil, 0, err
	}
	ob := orderBy(p.Sort, pvSort, pvSort["claim"])
	if strings.HasPrefix(p.Sort, "-") {
		// Descending on the first key only; ties stay in name order.
		if col, ok := pvSort[strings.TrimPrefix(p.Sort, "-")]; ok {
			first, rest, _ := strings.Cut(col, ", ")
			ob = first + " DESC, " + rest
		}
	}
	// The page's ids first, then the correlated columns for those rows only
	// (as ListLUNs): sorting with them would compute them for every PV.
	ids, err := s.int64s(ctx, s.pvq(ctx, "SELECT p.id FROM ocp_pvs p"+w+" ORDER BY "+ob+" LIMIT ? OFFSET ?"), append(args, p.Limit, p.Offset)...)
	if err != nil || len(ids) == 0 {
		return nil, total, err
	}
	in := make([]any, len(ids))
	pos := make(map[int64]int, len(ids))
	for i, id := range ids {
		in[i], pos[id] = id, i
	}
	rows, got, err := s.pvRows(ctx, "SELECT "+pvCols+" FROM ocp_pvs p WHERE p.id IN (?"+strings.Repeat(",?", len(ids)-1)+")", in...)
	if err != nil {
		return nil, 0, err
	}
	out := make([]PVRow, len(ids))
	for i, r := range rows {
		out[pos[got[i]]] = r
	}
	return out, total, nil
}

func (s *Snapshot) countPVs(ctx context.Context, w string, args []any) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, s.pvq(ctx, "SELECT count(*) FROM ocp_pvs p"+w), args...).Scan(&n)
	return n, err
}

// PVKey is one PV and the key its latency is read by: "array/storage group"
// for PowerMax, "system/volume" for PowerFlex, empty when there is none.
type PVKey struct {
	ID            int64
	Group, Volume string
	ONTAP         string // Trident FlexVol (ontap-san)
	VAST          string // VASTStatKey of a linked VAST CSI PV
}

// VASTStatKey is the key a VAST PV's numbers are read by: "<source>|v|<volume>"
// for a block volume, "<source>|p|<view path>" for a directory (its view's numbers).
func VASTStatKey(source, kind, volume, view string) string {
	if source == "" {
		return ""
	}
	if kind == "block" {
		return source + "|v|" + volume
	}
	if view == "" {
		return ""
	}
	return source + "|p|" + view
}

// PVKeys lists every PV that matches f, in claim order, with its latency key,
// so the API can order them by latency without reading every row.
func (s *Snapshot) PVKeys(ctx context.Context, f PVFilter) ([]PVKey, error) {
	w, args := f.where()
	rows, err := s.db.QueryContext(ctx, s.pvq(ctx, `SELECT p.id,
  COALESCE((SELECT m.array || '/' || min(g.sg) FROM pmax_volumes m JOIN pmax_vol_sgs g ON g.volume = m.id WHERE m.lun_id = p.lun_id),''),
  COALESCE((SELECT fv.system || '/' || fv.name FROM pflex_volumes fv WHERE fv.id = p.pflex_volume),''),
  CASE WHEN p.protocol = 'block' THEN COALESCE(p.ontap_volume,'') ELSE '' END`+pvVASTCols+`
FROM ocp_pvs p`+w+" ORDER BY "+pvSort["claim"]), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PVKey
	for rows.Next() {
		var k PVKey
		var vs string
		if err := rows.Scan(&k.ID, &k.Group, &k.Volume, &k.ONTAP, &vs); err != nil {
			return nil, err
		}
		if f := strings.Split(vs, "\t"); len(f) == 9 {
			k.VAST = VASTStatKey(f[1], f[2], f[3], f[4])
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// PVsByID returns the given PVs in the given order.
func (s *Snapshot) PVsByID(ctx context.Context, ids []int64) ([]PVRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, got, err := s.pvRows(ctx, "SELECT "+pvCols+" FROM ocp_pvs p WHERE p.id IN ("+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+")", args...)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]PVRow, len(rows))
	for i, r := range rows {
		byID[got[i]] = r
	}
	out := make([]PVRow, 0, len(ids))
	for _, id := range ids {
		if r, ok := byID[id]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// pvRows scans pvCols rows and returns them with their ids.
func (s *Snapshot) pvRows(ctx context.Context, q string, args ...any) ([]PVRow, []int64, error) {
	rows, err := s.db.QueryContext(ctx, s.pvq(ctx, q), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []PVRow
	var ids []int64
	for rows.Next() {
		var r PVRow
		var id int64
		var dev, pf, vs string
		if err := rows.Scan(&id, &r.Cluster, &r.PV, &r.Claim, &r.Namespace, &r.StorageClass, &r.Driver, &r.Phase, &r.Backend, &r.Linked,
			&r.Handle, &r.SizeBytes, &r.Pods, &r.PodNames, &r.NAA, &dev, &r.Group, &pf, &r.ONTAPVolume, &r.NASVolume, &vs); err != nil {
			return nil, nil, err
		}
		if f := strings.Split(vs, "\t"); len(f) == 9 {
			r.VAST = &PVVAST{Cluster: f[0], Source: f[1], Kind: f[2], Volume: f[3], View: f[4], Quota: f[5], Why: f[6], VIPPool: f[7], Path: f[8]}
			if r.VAST.Cluster == "" && r.Why == "" {
				r.Why = cmpOr(f[6], "not found on a VAST cluster SANset reads")
			}
		}
		r.Array, r.Device, _ = strings.Cut(dev, "\t")
		if pf != "" {
			parts := strings.SplitN(pf, "\t", 3)
			r.PFSystem, r.PFVolume, r.PFPool = parts[0], parts[1], parts[2]
		}
		out = append(out, r)
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	var known *ocpArrays
	for i := range out {
		if !out[i].Linked && out[i].Backend != "other" {
			if known == nil {
				known = s.ocpArrays(ctx)
			}
			out[i].Why = pvWhy(out[i], known)
		}
	}
	return out, ids, nil
}

// OCPCluster is one OpenShift cluster's volumes, for the page's cards.
type OCPCluster struct {
	Name, Collected string
	Site            string // its data center (docs/sites.md)
	PVs, Bound      int
	Unbound         int // Released, Available or Failed, still holding a device
	NoPods          int // bound, no pod mounts it
	Unlinked        int // block PV whose device is not in the array inventory
	Pods            int // pods that mount a PV
	Namespaces      int
	SizeBytes       int64
	Backends        map[string]int
	BackendBytes    map[string]int64
	// Result and Reason: how the collector's last cycle for this cluster
	// ended and why (set by the API from the live source result, not stored).
	Result string `json:",omitempty"`
	Reason string `json:",omitempty"`
}

// OCPUnread is a configured cluster this snapshot does not count as read:
// never read, or its inventory older than OCPMaxAge. Reason (set by the
// API) is why the collector cannot read it now.
type OCPUnread struct {
	Name, Why string
	Result    string `json:",omitempty"`
	Reason    string `json:",omitempty"`
}

// OCPNamespace is the capacity one namespace claims (its owner, in practice).
type OCPNamespace struct {
	Cluster, Namespace string
	PVs                int
	SizeBytes          int64
}

// ocpNamespacesPerCluster: the largest namespaces kept per cluster, so a picked cluster lists its own.
const ocpNamespacesPerCluster = 10

// OCPSummary heads the OpenShift volumes page.
type OCPSummary struct {
	Clusters       []OCPCluster
	Namespaces     []OCPNamespace // largest first, up to ocpNamespacesPerCluster of each cluster (the page picks one cluster or the top of all)
	StorageClasses []NameCount
	// Unread: configured clusters missing from (or stale in) this snapshot.
	Unread []OCPUnread `json:",omitempty"`
}

// NameCount is a filter choice and how many rows it has.
type NameCount struct {
	Name string
	N    int
}

// OpenShift summarises the OpenShift volumes per cluster.
func (s *Snapshot) OpenShift(ctx context.Context) (*OCPSummary, error) {
	out := &OCPSummary{}
	rows, err := s.db.QueryContext(ctx, s.pvq(ctx, `SELECT c.name, c.collected, count(p.id),
  COALESCE(sum(p.phase = 'Bound'),0),
  COALESCE(sum(p.phase IN ('Released','Available','Failed') AND (p.lun_id IS NOT NULL OR p.pflex_volume IS NOT NULL OR (p.ontap_volume IS NOT NULL AND p.protocol = 'block'))),0),
  COALESCE(sum(p.phase = 'Bound' AND p.pods = 0),0),
  COALESCE(sum(`+pvBackend+` != 'other' AND NOT `+pvLinked+`),0),
  (SELECT count(DISTINCT o.pod) FROM ocp_pods o JOIN ocp_pvs q ON q.id = o.pv WHERE q.cluster = c.name),
  count(DISTINCT CASE WHEN COALESCE(p.claim,'') != '' THEN `+pvNamespace+` END),
  COALESCE(sum(p.size_bytes),0)
FROM ocp_clusters c LEFT JOIN ocp_pvs p ON p.cluster = c.name GROUP BY c.name ORDER BY c.name`))
	if err != nil {
		return nil, err
	}
	idx := map[string]int{}
	for rows.Next() {
		c := OCPCluster{Backends: map[string]int{}, BackendBytes: map[string]int64{}}
		if err := rows.Scan(&c.Name, &c.Collected, &c.PVs, &c.Bound, &c.Unbound, &c.NoPods, &c.Unlinked, &c.Pods, &c.Namespaces, &c.SizeBytes); err != nil {
			rows.Close()
			return nil, err
		}
		idx[c.Name] = len(out.Clusters)
		out.Clusters = append(out.Clusters, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sites := s.SiteMap(ctx, SiteOCP)
	for i := range out.Clusters {
		out.Clusters[i].Site = sites[out.Clusters[i].Name]
	}
	rows, err = s.db.QueryContext(ctx, "SELECT p.cluster, "+pvBackend+" AS b, count(*), COALESCE(sum(p.size_bytes),0) FROM ocp_pvs p GROUP BY p.cluster, b")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var cl, b string
		var n int
		var sz int64
		if err := rows.Scan(&cl, &b, &n, &sz); err != nil {
			rows.Close()
			return nil, err
		}
		if i, ok := idx[cl]; ok {
			out.Clusters[i].Backends[b], out.Clusters[i].BackendBytes[b] = n, sz
		}
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT cluster, ns, n, sz FROM (SELECT cluster, ns, n, sz, row_number() OVER (PARTITION BY cluster ORDER BY sz DESC, ns) AS rn
FROM (SELECT p.cluster AS cluster, `+pvNamespace+` AS ns, count(*) AS n, COALESCE(sum(p.size_bytes),0) AS sz FROM ocp_pvs p WHERE COALESCE(p.claim,'') != '' GROUP BY p.cluster, ns)) WHERE rn <= `+strconv.Itoa(ocpNamespacesPerCluster)+` ORDER BY sz DESC, cluster, ns`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var n OCPNamespace
		if err := rows.Scan(&n.Cluster, &n.Namespace, &n.PVs, &n.SizeBytes); err != nil {
			rows.Close()
			return nil, err
		}
		out.Namespaces = append(out.Namespaces, n)
	}
	rows.Close()
	if err := s.each(ctx, "SELECT name, why FROM ocp_unread ORDER BY name", func(rs *sql.Rows) error {
		var u OCPUnread
		if err := rs.Scan(&u.Name, &u.Why); err != nil {
			return err
		}
		out.Unread = append(out.Unread, u)
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = s.db.QueryContext(ctx, "SELECT COALESCE(storage_class,''), count(*) FROM ocp_pvs GROUP BY 1 ORDER BY 2 DESC, 1")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c NameCount
		if err := rows.Scan(&c.Name, &c.N); err != nil {
			return nil, err
		}
		if c.Name != "" {
			out.StorageClasses = append(out.StorageClasses, c)
		}
	}
	return out, rows.Err()
}

// PVLink is one PV with what holds it on the arrays: its PowerMax storage
// groups (array/sg), PowerFlex volume (system/name) or Trident FlexVol.
type PVLink struct {
	Cluster, Claim, Namespace string
	SizeBytes                 int64
	Groups                    []string
	PFVolume, PFPool          string
	ONTAPVolume               string
}

// PVLinks lists every PV with a claim and its array objects (capacity
// surge attribution and PVC fullness): one pass over ocp_pvs. A claim
// deleted and made again under the same name leaves the old PV Released
// (reclaim policy Retain) with the same claimRef: per claim the Bound PV
// comes last, so a map keyed by claim keeps the one the claim uses now.
func (s *Snapshot) PVLinks(ctx context.Context) ([]PVLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.cluster, COALESCE(p.claim,''), `+pvNamespace+`, COALESCE(p.size_bytes,0),
  COALESCE((SELECT group_concat(m.array || '/' || g.sg, char(10)) FROM pmax_volumes m JOIN pmax_vol_sgs g ON g.volume = m.id WHERE m.lun_id = p.lun_id),''),
  COALESCE((SELECT fv.system || '/' || fv.name FROM pflex_volumes fv WHERE fv.id = p.pflex_volume),''),
  COALESCE((SELECT fv.pool FROM pflex_volumes fv WHERE fv.id = p.pflex_volume),''),
  COALESCE(p.ontap_volume,'')
FROM ocp_pvs p WHERE COALESCE(p.claim,'') != ''
ORDER BY p.cluster, p.claim, p.phase = 'Bound', p.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PVLink
	for rows.Next() {
		var l PVLink
		var groups string
		if err := rows.Scan(&l.Cluster, &l.Claim, &l.Namespace, &l.SizeBytes, &groups, &l.PFVolume, &l.PFPool, &l.ONTAPVolume); err != nil {
			return nil, err
		}
		if groups != "" {
			l.Groups = strings.Split(groups, "\n")
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
