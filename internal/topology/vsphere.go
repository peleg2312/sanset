package topology

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// vSphere facts (docs/vsphere-facts.md): datastore space as vSphere sees it
// (free, thin overcommit), VMFS version and UNMAP, each VM's virtual disks
// (scsiX:Y, thin/thick, RDM mode, sharing) and each host's ESXi release with
// its LUN and path count against the configuration maximum. Everything
// comes from the vCenter export SANset already reads; a kuparashit export
// without these fields leaves them NULL ("not read").
//
// The tables are new without a schema bump: an older snapshot has none, and
// the readers below answer "not read" for it.

// VSphereLimits are the thresholds of the datastore and config-max checks
// (config vsphere.*). Zero values take the defaults.
type VSphereLimits struct {
	DSWarnPct, DSCritPct float64 // datastore used %, default 85 and 95
	OvercommitPct        float64 // provisioned / capacity %, default 150
	MaxLUNs, MaxPaths    int     // per host; 0 = by ESXi release (esxMax)
}

// VSphereLimitsFrom is the build's form of config collector.vsphere.
func VSphereLimitsFrom(v config.VSphere) VSphereLimits {
	return VSphereLimits{DSWarnPct: v.DSWarnPct, DSCritPct: v.DSCritPct, OvercommitPct: v.OvercommitPct, MaxLUNs: v.EsxMaxLUNs, MaxPaths: v.EsxMaxPaths}
}

// Defaults of VSphereLimits.
const (
	DefaultDSWarnPct     = 85
	DefaultDSCritPct     = 95
	DefaultOvercommitPct = 150
)

// Norm fills the defaults.
func (l VSphereLimits) Norm() VSphereLimits {
	if l.DSWarnPct <= 0 {
		l.DSWarnPct = DefaultDSWarnPct
	}
	if l.DSCritPct <= 0 {
		l.DSCritPct = DefaultDSCritPct
	}
	if l.OvercommitPct <= 0 {
		l.OvercommitPct = DefaultOvercommitPct
	}
	return l
}

// esxMax is the ESXi configuration maximum per host (LUNs or NVMe
// namespaces, and paths) of a release. 6.7, 7.0 and 8.0: 1,024 and 4,096
// (VMware Configuration Maximums). 8.0 U3 and 9.0 are taken as the same until
// checked on site (configmax.broadcom.com); config vsphere.esx_max_luns and
// esx_max_paths override every release.
func esxMax(release string, l VSphereLimits) (luns, paths int, note string) {
	luns, paths = 1024, 4096
	switch {
	case strings.HasPrefix(release, "9."):
		note = "9.0 maximum taken as 8.0's (check on site)"
	case strings.HasPrefix(release, "8.0U3"):
		note = "8.0 U3 maximum taken as 8.0's (check on site)"
	case release == "":
		note = "ESXi version not read: 7.0/8.0 maximum assumed"
	}
	if l.MaxLUNs > 0 {
		luns, note = l.MaxLUNs, "set in config (vsphere.esx_max_luns)"
	}
	if l.MaxPaths > 0 {
		paths = l.MaxPaths
		if note == "" || !strings.HasPrefix(note, "set in config") {
			note = "set in config (vsphere.esx_max_paths)"
		}
	}
	return luns, paths, note
}

// ESXiRelease reads an ESXi version as SANset shows it ("8.0U3", "7.0U3",
// "8.0") and its build number, from "8.0.3-24022510", "8.0.3" + build,
// "ESXi 8.0U3c" or "VMware ESXi 7.0.3 build-21424296".
func ESXiRelease(v string) (release, build string) {
	s := strings.TrimSpace(v)
	low := strings.ToLower(s)
	for _, p := range []string{"vmware esxi", "esxi"} {
		if strings.HasPrefix(low, p) {
			s, low = strings.TrimSpace(s[len(p):]), strings.TrimSpace(low[len(p):])
		}
	}
	if i := strings.Index(low, "build-"); i >= 0 {
		build = strings.TrimSpace(s[i+6:])
		s = strings.TrimSpace(s[:i])
	} else if a, b, ok := strings.Cut(s, "-"); ok {
		s, build = a, b
	}
	if strings.ContainsAny(s, "Uu") { // 8.0U3c: already a release
		return strings.ToUpper(s[:1]) + s[1:], build
	}
	p := strings.Split(s, ".")
	if len(p) < 2 {
		return s, build
	}
	rel := p[0] + "." + p[1]
	if len(p) >= 3 {
		if u, err := strconv.Atoi(p[2]); err == nil && u > 0 {
			rel += "U" + p[2]
		}
	}
	return rel, build
}

// buildVSphere writes ds_space, vm_disks, host_esx and vsphere_meta.
func buildVSphere(w *writer, exports []*kuparashit.Export, lim VSphereLimits) {
	lim = lim.Norm()
	for _, q := range []string{
		`CREATE TABLE ds_space (ds_id INTEGER PRIMARY KEY, free_bytes INTEGER, uncommitted INTEGER,
  vmfs_version TEXT NOT NULL, vmfs_major INTEGER, unmap TEXT NOT NULL, unmap_gran_kb INTEGER)`,
		`CREATE TABLE vm_disks (vm_id INTEGER NOT NULL, idx INTEGER NOT NULL, unit TEXT NOT NULL, datastore TEXT NOT NULL, size_kb INTEGER,
  provision TEXT NOT NULL, rdm TEXT NOT NULL, rdm_mode TEXT NOT NULL, sharing TEXT NOT NULL, bus_sharing TEXT NOT NULL, mode TEXT NOT NULL,
  PRIMARY KEY (vm_id, idx)) WITHOUT ROWID`,
		`CREATE TABLE host_esx (host_id INTEGER PRIMARY KEY, version TEXT NOT NULL, release TEXT NOT NULL, build TEXT NOT NULL,
  luns INTEGER NOT NULL, paths INTEGER, lun_max INTEGER NOT NULL, path_max INTEGER NOT NULL, note TEXT NOT NULL)`,
		`CREATE INDEX host_esx_release ON host_esx(release)`,
		`CREATE TABLE vsphere_meta (k TEXT PRIMARY KEY, v REAL NOT NULL) WITHOUT ROWID`,
	} {
		w.exec(q)
	}
	for k, v := range map[string]float64{"ds_warn": lim.DSWarnPct / 100, "ds_crit": lim.DSCritPct / 100, "overcommit": lim.OvercommitPct / 100} {
		w.exec("INSERT INTO vsphere_meta(k,v) VALUES(?,?)", k, v)
	}
	ids := func(q string) map[string]int64 {
		out := map[string]int64{}
		for _, r := range w.read(q, 3) {
			id, _ := strconv.ParseInt(r[0], 10, 64)
			out[r[1]+"/"+r[2]] = id
		}
		return out
	}
	dsIDs := ids("SELECT d.id, c.name, d.name FROM datastores d JOIN vcenters c ON c.id = d.vc_id")
	hostIDs := ids("SELECT h.id, c.name, h.name FROM hosts h JOIN vcenters c ON c.id = h.vc_id")
	var vmIDs map[string]int64
	for _, e := range exports {
		for _, name := range sortedKeys(e.DS) {
			d := e.DS[name]
			id, ok := dsIDs[ref(e.VC, name)]
			if !ok || (d.Free == nil && d.VMFSVersion == "" && d.VMFSMajor == 0 && d.UnmapPriority == "") {
				continue
			}
			w.exec("INSERT INTO ds_space(ds_id,free_bytes,uncommitted,vmfs_version,vmfs_major,unmap,unmap_gran_kb) VALUES(?,?,?,?,?,?,?)",
				id, ptrOrNil(d.Free), ptrOrNil(d.Uncommitted), d.VMFSVersion, posOrNil(d.VMFSMajor), d.UnmapPriority, posOrNil(d.UnmapGranKB))
		}
		for _, name := range sortedKeys(e.ESX) {
			h := e.ESX[name]
			id, ok := hostIDs[ref(e.VC, name)]
			if !ok {
				continue
			}
			rel, build := ESXiRelease(h.Build)
			paths, known := 0, len(h.LUNs) > 0
			for i := range h.LUNs {
				pi := h.PathOf(i)
				n := pi.TotalPaths()
				if !pi.Known() || n < 0 {
					known = false
					break
				}
				paths += n
			}
			var p any
			if known {
				p = paths
			} else if len(h.LUNs) == 0 {
				p = 0
			}
			lm, pm, note := esxMax(rel, lim)
			w.exec("INSERT INTO host_esx(host_id,version,release,build,luns,paths,lun_max,path_max,note) VALUES(?,?,?,?,?,?,?,?,?)",
				id, h.Build, rel, build, len(h.LUNs), p, lm, pm, note)
		}
		for _, name := range sortedKeys(e.VMs) {
			v := e.VMs[name]
			if len(v.VDisks) == 0 {
				continue
			}
			if vmIDs == nil {
				vmIDs = ids("SELECT v.id, c.name, v.name FROM vms v JOIN vcenters c ON c.id = v.vc_id")
			}
			id, ok := vmIDs[ref(e.VC, name)]
			if !ok {
				continue
			}
			for i, d := range v.VDisks {
				w.exec("INSERT INTO vm_disks(vm_id,idx,unit,datastore,size_kb,provision,rdm,rdm_mode,sharing,bus_sharing,mode) VALUES(?,?,?,?,?,?,?,?,?,?,?)",
					id, i, d.Unit, d.Datastore, posOrNil(d.SizeKB), d.Provision, d.RDM, d.RDMMode, d.Sharing, d.BusSharing, d.Mode)
			}
		}
	}
}

func ptrOrNil(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func posOrNil[T int | int32 | int64](n T) any {
	if n <= 0 {
		return nil
	}
	return n
}

// vsNeeds counts what the vSphere checks need, for the "needs" test of runChecks.
func (w *writer) vsNeeds() map[string]int {
	out := map[string]int{}
	for k, q := range map[string]string{
		"vs:free":  "SELECT count(*) FROM ds_space WHERE free_bytes IS NOT NULL",
		"vs:unc":   "SELECT count(*) FROM ds_space WHERE uncommitted IS NOT NULL",
		"vs:vmfs":  "SELECT count(*) FROM ds_space WHERE vmfs_major IS NOT NULL",
		"vs:unmap": "SELECT count(*) FROM ds_space WHERE unmap <> ''",
	} {
		var n int
		if w.err == nil {
			w.err = w.tx.QueryRowContext(w.ctx, q).Scan(&n)
		}
		out[k] = n
	}
	return out
}

// vsNeedNote says what a vSphere check misses.
var vsNeedNote = map[string]string{
	"vs:free":  "not read: datastore free space comes from a vCenter source (the kuparashit export has none)",
	"vs:unc":   "not read: thin provisioning (summary.uncommitted) comes from a vCenter source",
	"vs:vmfs":  "not read: the VMFS version comes from a vCenter source",
	"vs:unmap": "not read: UNMAP settings come from a vCenter source",
}

// DSSpace is one datastore's space and VMFS facts as vSphere reports them.
// Pointers are nil when not read.
type DSSpace struct {
	Free, Uncommitted *int64
	VMFSVersion       string
	VMFSMajor         *int64
	Unmap             string // none | low | medium | high; "" = not read
	UnmapGranKB       *int64
}

// Provisioned is capacity - free + uncommitted; nil when not read.
func (d DSSpace) Provisioned(size int64) *int64 {
	if d.Free == nil || d.Uncommitted == nil || size <= 0 {
		return nil
	}
	p := size - *d.Free + *d.Uncommitted
	return &p
}

// DSSpaceAll reads every datastore's facts by "vc/name"; empty for an
// older snapshot.
func (s *Snapshot) DSSpaceAll(ctx context.Context) (map[string]DSSpace, error) {
	out := map[string]DSSpace{}
	if !s.hasTable(ctx, "ds_space") {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.name, d.name, x.free_bytes, x.uncommitted, x.vmfs_version, x.vmfs_major, x.unmap, x.unmap_gran_kb
FROM ds_space x JOIN datastores d ON d.id = x.ds_id JOIN vcenters c ON c.id = d.vc_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var vc, name string
		var x DSSpace
		var free, unc, maj, gran sql.NullInt64
		if err := rows.Scan(&vc, &name, &free, &unc, &x.VMFSVersion, &maj, &x.Unmap, &gran); err != nil {
			return nil, err
		}
		x.Free, x.Uncommitted, x.VMFSMajor, x.UnmapGranKB = nullPtr(free), nullPtr(unc), nullPtr(maj), nullPtr(gran)
		out[vc+"/"+name] = x
	}
	return out, rows.Err()
}

// DSSpaceOf reads one datastore's facts; ok false when not read.
func (s *Snapshot) DSSpaceOf(ctx context.Context, dsID int64) (DSSpace, bool) {
	var x DSSpace
	if !s.hasTable(ctx, "ds_space") {
		return x, false
	}
	var free, unc, maj, gran sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT free_bytes, uncommitted, vmfs_version, vmfs_major, unmap, unmap_gran_kb FROM ds_space WHERE ds_id = ?`, dsID).
		Scan(&free, &unc, &x.VMFSVersion, &maj, &x.Unmap, &gran)
	if err != nil {
		return x, false
	}
	x.Free, x.Uncommitted, x.VMFSMajor, x.UnmapGranKB = nullPtr(free), nullPtr(unc), nullPtr(maj), nullPtr(gran)
	return x, true
}

func nullPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

// VSphereLimitsOf reads the thresholds the snapshot was built with (defaults for an older one).
func (s *Snapshot) VSphereLimitsOf(ctx context.Context) VSphereLimits {
	l := VSphereLimits{}.Norm()
	if !s.hasTable(ctx, "vsphere_meta") {
		return l
	}
	rows, err := s.db.QueryContext(ctx, "SELECT k, v FROM vsphere_meta")
	if err != nil {
		return l
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var v float64
		if rows.Scan(&k, &v) != nil {
			continue
		}
		switch k {
		case "ds_warn":
			l.DSWarnPct = v * 100
		case "ds_crit":
			l.DSCritPct = v * 100
		case "overcommit":
			l.OvercommitPct = v * 100
		}
	}
	return l
}

// VDiskRow is one virtual disk of a VM.
type VDiskRow struct {
	Unit, Datastore           string
	SizeKB                    *int64
	Provision, RDM, RDMMode   string
	Sharing, BusSharing, Mode string
}

// VMDisks reads a VM's virtual disks; read false when the snapshot has none
// for it (a kuparashit-only vCenter, or an older snapshot).
func (s *Snapshot) VMDisks(ctx context.Context, vc, vm string) (out []VDiskRow, read bool, err error) {
	if !s.hasTable(ctx, "vm_disks") {
		return nil, false, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT x.unit, x.datastore, x.size_kb, x.provision, x.rdm, x.rdm_mode, x.sharing, x.bus_sharing, x.mode
FROM vm_disks x JOIN vms v ON v.id = x.vm_id JOIN vcenters c ON c.id = v.vc_id WHERE c.name = ? AND v.name = ? ORDER BY x.idx`, vc, vm)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var r VDiskRow
		var kb sql.NullInt64
		if err := rows.Scan(&r.Unit, &r.Datastore, &kb, &r.Provision, &r.RDM, &r.RDMMode, &r.Sharing, &r.BusSharing, &r.Mode); err != nil {
			return nil, false, err
		}
		r.SizeKB = nullPtr(kb)
		out = append(out, r)
	}
	return out, len(out) > 0, rows.Err()
}

// HostESXi is a host's ESXi release and its LUN and path count against the
// configuration maximum.
type HostESXi struct {
	Version, Release, Build string // as given, "8.0U3", "24022510"; "" = not read
	LUNs                    int
	Paths                   *int // nil = path counts not in the export
	MaxLUNs, MaxPaths       int
	LimitNote               string `json:",omitempty"` // how the maximum was chosen, when it is not the published one
	// State: ok | near (85% of a maximum or more) | over.
	State string
}

// esxState is ok, near or over for a count against its maximum.
func esxState(luns int, paths *int, maxL, maxP int) string {
	st := "ok"
	check := func(n, m int) {
		switch {
		case m <= 0:
		case n > m:
			st = "over"
		case float64(n) >= 0.85*float64(m) && st != "over":
			st = "near"
		}
	}
	check(luns, maxL)
	if paths != nil {
		check(*paths, maxP)
	}
	return st
}

// HostESXiOf reads one host's ESXi facts; nil for an older snapshot.
func (s *Snapshot) HostESXiOf(ctx context.Context, vc, host string) (*HostESXi, error) {
	if !s.hasTable(ctx, "host_esx") {
		return nil, nil
	}
	var x HostESXi
	var p sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT e.version, e.release, e.build, e.luns, e.paths, e.lun_max, e.path_max, e.note
FROM host_esx e JOIN hosts h ON h.id = e.host_id JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ?`, vc, host).
		Scan(&x.Version, &x.Release, &x.Build, &x.LUNs, &p, &x.MaxLUNs, &x.MaxPaths, &x.LimitNote)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if p.Valid {
		n := int(p.Int64)
		x.Paths = &n
	}
	x.State = esxState(x.LUNs, x.Paths, x.MaxLUNs, x.MaxPaths)
	return &x, nil
}

// HostReleases reads the ESXi release of hosts by "vc/name" (for a list page).
func (s *Snapshot) HostReleases(ctx context.Context, keys [][2]string) (map[string]HostESXi, error) {
	out := map[string]HostESXi{}
	if len(keys) == 0 || !s.hasTable(ctx, "host_esx") {
		return out, nil
	}
	var cond []string
	var args []any
	for _, k := range keys {
		cond = append(cond, "(c.name = ? AND h.name = ?)")
		args = append(args, k[0], k[1])
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.name, h.name, e.version, e.release, e.build, e.luns, e.paths, e.lun_max, e.path_max
FROM host_esx e JOIN hosts h ON h.id = e.host_id JOIN vcenters c ON c.id = h.vc_id WHERE `+strings.Join(cond, " OR "), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var vc, name string
		var x HostESXi
		var p sql.NullInt64
		if err := rows.Scan(&vc, &name, &x.Version, &x.Release, &x.Build, &x.LUNs, &p, &x.MaxLUNs, &x.MaxPaths); err != nil {
			return nil, err
		}
		if p.Valid {
			n := int(p.Int64)
			x.Paths = &n
		}
		x.State = esxState(x.LUNs, x.Paths, x.MaxLUNs, x.MaxPaths)
		out[vc+"/"+name] = x
	}
	return out, rows.Err()
}

// ReleaseMix is how many hosts of a set run each ESXi release and build.
type ReleaseMix struct {
	Release, Build string // "" = not read
	Hosts          int
}

// ClusterReleases reads the release and build mix of one vSphere cluster, most hosts first.
func (s *Snapshot) ClusterReleases(ctx context.Context, vc, cluster string) ([]ReleaseMix, error) {
	if !s.hasTable(ctx, "host_esx") {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(e.release,''), COALESCE(e.build,''), count(*) AS n
FROM hosts h JOIN vcenters c ON c.id = h.vc_id LEFT JOIN host_esx e ON e.host_id = h.id
WHERE c.name = ? AND COALESCE(h.cluster,'') = ? GROUP BY 1, 2 ORDER BY n DESC, 1 DESC, 2 DESC`, vc, cluster)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReleaseMix
	for rows.Next() {
		var r ReleaseMix
		if err := rows.Scan(&r.Release, &r.Build, &r.Hosts); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReleaseText is "8.0U3 build 24022510", "8.0U3" or "not read".
func (r ReleaseMix) Text() string {
	switch {
	case r.Release == "":
		return "not read"
	case r.Build != "":
		return fmt.Sprintf("%s build %s", r.Release, r.Build)
	}
	return r.Release
}

// addDSSpace sets each capacity datastore's vSphere facts.
func (s *Snapshot) addDSSpace(ctx context.Context, ds []CapDatastore) error {
	all, err := s.DSSpaceAll(ctx)
	if err != nil || len(all) == 0 {
		return err
	}
	for i := range ds {
		if x, ok := all[ds[i].VC+"/"+ds[i].Name]; ok {
			ds[i].Space = &x
		}
	}
	return nil
}
