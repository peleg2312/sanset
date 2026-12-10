package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
)

// Time machine (docs/time-machine.md): an object's storage path as it was at
// a past time.
//
// The change table is written for people (free text, grouped rows, at most
// 500 rows per kind and build), so it cannot be undone exactly. Each build
// therefore also keeps, per VM, ESXi host and device, the fields of its path
// that changed: obj_history holds one row per object and build with the OLD
// value of every field that changed (a reverse delta). The state at T is the
// current state with the deltas of every build after T undone, newest first.
// Unchanged objects cost nothing; the history is copied forward like the
// change table and kept as long (ChangeKeepDays).
//
// A field is compared only when its source answered in both builds (a
// switch that did not report is not "every HBA logged out"); where that was
// not so, obj_history_gaps says what was not compared and when, so the page
// can say "may have changed, not known".

const objHistorySchema = `
CREATE TABLE IF NOT EXISTS obj_history (ref TEXT NOT NULL, until TEXT NOT NULL, since TEXT NOT NULL, state TEXT NOT NULL,
  PRIMARY KEY (ref, until)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS obj_history_gaps (until TEXT NOT NULL, since TEXT NOT NULL, what TEXT NOT NULL);
`

const (
	// objHistoryMaxPerBuild caps the objects one build records; past it the
	// rest is a gap ("too many changes in one build").
	objHistoryMaxPerBuild = 20_000
	// objHistoryMaxRows caps the whole history; the oldest builds go first.
	objHistoryMaxRows = 400_000
	// fExists is the pseudo-field that says whether the object existed.
	fExists = "exists"
)

// ObjState is an object's path fields: field -> value ("" = none).
type ObjState map[string]string

// objRec is one object's state and the sources its fields come from.
type objRec struct {
	f  ObjState
	vc string // vCenter (VMs, hosts)
	ar string // array source key of a device ("arr:<id>", "ontap:<cluster>", "pf:<system>")
}

// querier is *sql.DB or the snapshot's statement cache.
type querier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

// stateReader reads object states from one schema ("main.", "p." or "").
type stateReader struct {
	ctx context.Context
	db  querier
	s   string
	err error
}

func (r *stateReader) rows(q string, args ...any) [][]string {
	if r.err != nil {
		return nil
	}
	rs, err := r.db.QueryContext(r.ctx, strings.ReplaceAll(q, "{s}", r.s), args...)
	if err != nil {
		r.err = fmt.Errorf("time machine: %w", err)
		return nil
	}
	defer rs.Close()
	cols, _ := rs.Columns()
	var out [][]string
	for rs.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			r.err = err
			return nil
		}
		row := make([]string, len(cols))
		for i, v := range vals {
			row[i] = v.String
		}
		out = append(out, row)
	}
	if err := rs.Err(); err != nil {
		r.err = err
	}
	return out
}

func (r *stateReader) has(table string) bool {
	rows := r.rows("SELECT count(*) FROM {s}sqlite_master WHERE type='table' AND name=?", table)
	return len(rows) == 1 && rows[0][0] != "0"
}

// filter narrows a query to some objects: cond uses the query's aliases.
type filter struct {
	cond string
	args []any
}

func (f *filter) where(and bool) string {
	if f == nil {
		return ""
	}
	if and {
		return " AND " + f.cond
	}
	return " WHERE " + f.cond
}

func (f *filter) a() []any {
	if f == nil {
		return nil
	}
	return f.args
}

// tmList joins a set of values sorted, as a field value.
func tmList(set map[string]bool) string {
	out := make([]string, 0, len(set))
	for v := range set {
		if v != "" {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

func addTo(m map[string]map[string]bool, k, v string) {
	s := m[k]
	if s == nil {
		s = map[string]bool{}
		m[k] = s
	}
	s[v] = true
}

// VM fields.
const (
	fHost       = "host"
	fCluster    = "cluster"
	fDatastores = "datastores"
	fDevices    = "devices"
	fRDMs       = "rdms"
	fMissing    = "missing"
	fFabrics    = "fabrics"
	// host
	fHBAs        = "hbas"
	fHostDevices = "device count"
	pLogin       = "login "   // + WWPN: switch port and its state, or "not logged in"
	pFI          = "fi "      // + WWPN: UCS domain and fabric interconnect
	pZones       = "zones "   // + WWPN: active zones
	pTargets     = "targets " // + WWPN: array ports zoned to it
	// device
	fArray    = "array"
	fSize     = "size"
	fSGs      = "storage groups"
	fHosts    = "hosts"
	fHostList = "host list"
)

// vmStates reads VMs (key "vc/name").
func (r *stateReader) vmStates(f *filter) map[string]*objRec {
	out := map[string]*objRec{}
	base := `FROM {s}vms v JOIN {s}vcenters c ON c.id = v.vc_id`
	for _, row := range r.rows(`SELECT c.name, v.name, v.host_name, v.cluster, v.fabrics, v.ds_name `+base+f.where(false), f.a()...) {
		st := ObjState{fExists: "yes", fHost: row[2], fCluster: row[3], fDatastores: row[5]}
		if row[4] != "" {
			st[fFabrics] = row[4]
		}
		out[row[0]+"/"+row[1]] = &objRec{f: st, vc: row[0]}
	}
	ds, dev, rdm, miss := map[string]map[string]bool{}, map[string]map[string]bool{}, map[string]map[string]bool{}, map[string]map[string]bool{}
	if r.has("vm_datastores") {
		for _, row := range r.rows(`SELECT c.name || '/' || v.name, d.name, dd.naa `+base+`
JOIN {s}vm_datastores vd ON vd.vm_id = v.id JOIN {s}datastores d ON d.id = vd.ds_id LEFT JOIN {s}ds_devices dd ON dd.ds_id = d.id`+f.where(false), f.a()...) {
			addTo(ds, row[0], row[1])
			addTo(dev, row[0], row[2])
		}
	} else {
		for _, row := range r.rows(`SELECT c.name || '/' || v.name, d.name, dd.naa `+base+`
JOIN {s}datastores d ON d.id = v.datastore_id LEFT JOIN {s}ds_devices dd ON dd.ds_id = d.id`+f.where(false), f.a()...) {
			addTo(ds, row[0], row[1])
			addTo(dev, row[0], row[2])
		}
	}
	for _, row := range r.rows(`SELECT c.name || '/' || v.name, l.naa `+base+` JOIN {s}vm_rdms x ON x.vm_id = v.id JOIN {s}luns l ON l.id = x.lun_id`+f.where(false), f.a()...) {
		addTo(rdm, row[0], row[1])
	}
	// A device the VM uses that its host does not see (a broken path).
	for _, row := range r.rows(`SELECT c.name || '/' || v.name, l.naa `+base+` JOIN {s}vm_paths p ON p.vm_id = v.id JOIN {s}luns l ON l.id = p.lun_id
WHERE p.host_sees_lun = 0`+f.where(true)+` GROUP BY p.vm_id, p.lun_id`, f.a()...) {
		addTo(miss, row[0], row[1])
	}
	for k, rec := range out {
		if s := ds[k]; len(s) > 0 {
			rec.f[fDatastores] = tmList(s)
		}
		rec.f[fDevices] = tmList(dev[k])
		rec.f[fRDMs] = tmList(rdm[k])
		rec.f[fMissing] = tmList(miss[k])
	}
	return out
}

// hostStates reads ESXi hosts (key "vc/name") with their HBAs' fabric side.
func (r *stateReader) hostStates(f *filter, ports map[string]string) map[string]*objRec {
	out := map[string]*objRec{}
	base := `FROM {s}hosts h JOIN {s}vcenters c ON c.id = h.vc_id`
	for _, row := range r.rows(`SELECT c.name, h.name, h.cluster `+base+f.where(false), f.a()...) {
		out[row[0]+"/"+row[1]] = &objRec{f: ObjState{fExists: "yes", fCluster: row[2]}, vc: row[0]}
	}
	if len(out) == 0 {
		return out
	}
	// Device count per host; one host reads its own rows only.
	for _, row := range r.rows(`SELECT c.name || '/' || h.name, (SELECT count(*) FROM {s}host_luns x WHERE x.host_id = h.id) `+base+f.where(false), f.a()...) {
		if rec := out[row[0]]; rec != nil {
			rec.f[fHostDevices] = row[1]
		}
	}
	hostOf := map[string][]string{} // wwpn -> hosts
	hbas := map[string]map[string]bool{}
	for _, row := range r.rows(`SELECT c.name || '/' || h.name, b.wwpn `+base+` JOIN {s}hbas b ON b.host_id = h.id`+f.where(false), f.a()...) {
		addTo(hbas, row[0], row[1])
		hostOf[row[1]] = append(hostOf[row[1]], row[0])
	}
	for k, rec := range out {
		rec.f[fHBAs] = tmList(hbas[k])
		for w := range hbas[k] {
			rec.f[pLogin+w] = "not logged in"
		}
	}
	// With a filter, the HBA lists below are narrowed to this host's WWPNs.
	wsub := `SELECT b.wwpn ` + base + ` JOIN {s}hbas b ON b.host_id = h.id` + f.where(false)
	set := func(prefix string, vals map[string]map[string]bool) {
		for w, s := range vals {
			for _, h := range hostOf[w] {
				if rec := out[h]; rec != nil {
					rec.f[prefix+w] = tmList(s)
				}
			}
		}
	}
	logins := map[string]map[string]bool{}
	for _, row := range r.rows(`SELECT l.wwpn, l.switch || ' ' || l.port || CASE WHEN COALESCE(p.state,'') <> '' THEN ' (' || p.state || ')' ELSE '' END
FROM {s}fabric_logins l LEFT JOIN {s}switch_ports p ON p.switch = l.switch AND p.port = l.port WHERE l.wwpn IN (`+wsub+`)`, f.a()...) {
		addTo(logins, row[0], row[1])
	}
	set(pLogin, logins)
	fis := map[string]map[string]bool{}
	for _, row := range r.rows(`SELECT wwpn, domain || ' FI ' || fi FROM {s}ucs_vhbas WHERE wwpn IN (`+wsub+`)`, f.a()...) {
		addTo(fis, row[0], row[1])
	}
	set(pFI, fis)
	zones, targets := map[string]map[string]bool{}, map[string]map[string]bool{}
	for _, row := range r.rows(`SELECT m.wwpn, z.name, m2.wwpn FROM {s}zone_members m JOIN {s}zones z ON z.id = m.zone_id
LEFT JOIN {s}zone_members m2 ON m2.zone_id = m.zone_id AND m2.wwpn <> m.wwpn AND m2.wwpn NOT IN (SELECT wwpn FROM {s}initiators)
WHERE m.wwpn IN (`+wsub+`)`, f.a()...) {
		addTo(zones, row[0], row[1])
		if row[2] != "" {
			t := ports[row[2]]
			if t == "" {
				t = row[2]
			}
			addTo(targets, row[0], t)
		}
	}
	set(pZones, zones)
	set(pTargets, targets)
	return out
}

// arrayPorts names array target WWPNs ("000197900123 FA-1D:4").
func (r *stateReader) arrayPorts() map[string]string {
	out := map[string]string{}
	for _, row := range r.rows(`SELECT wwpn, array || ' ' || port FROM {s}pmax_ports`) {
		out[row[0]] = row[1]
	}
	if r.has("ontap_lifs") {
		for _, row := range r.rows(`SELECT wwpn, cluster || ' ' || svm || ':' || name FROM {s}ontap_lifs`) {
			out[row[0]] = row[1]
		}
	}
	return out
}

// lunStates reads devices (key NAA). naas narrows to some devices (nil: all).
// hostList: devices whose full host list is read (nil: all of them); the
// build reads it only for devices whose hosts may have changed (1.3M
// host-device rows at site scale).
func (r *stateReader) lunStates(naas []string, hostList map[string]bool) map[string]*objRec {
	out := map[string]*objRec{}
	var lf, pf *filter
	if naas != nil {
		if len(naas) == 0 {
			return out
		}
		args := make([]any, len(naas))
		for i, n := range naas {
			args[i] = n
		}
		lf = &filter{"l.naa IN (" + marks(len(naas)) + ")", args}
		pf = &filter{"v.naa IN (" + marks(len(naas)) + ")", args}
	}
	get := func(naa string) *objRec {
		rec := out[naa]
		if rec == nil {
			rec = &objRec{f: ObjState{fExists: "yes"}}
			out[naa] = rec
		}
		return rec
	}
	for _, row := range r.rows(`SELECT l.naa, l.host_count, l.rdm_vm_count FROM {s}luns l`+lf.where(false), lf.a()...) {
		rec := get(row[0])
		rec.f[fHosts] = row[1]
		if row[2] != "0" {
			rec.f[fRDMs] = row[2] + " VMs"
		}
	}
	pvol := map[string]string{}
	for _, row := range r.rows(`SELECT v.naa, v.array, v.dev_id, v.size_bytes, v.id FROM {s}pmax_volumes v WHERE v.naa IS NOT NULL`+pf.where(true), pf.a()...) {
		rec := get(row[0])
		rec.ar = "arr:" + row[1]
		rec.f[fArray] = "PowerMax " + row[1] + " device " + row[2]
		if n, _ := strconv.ParseInt(row[3], 10, 64); n > 0 {
			rec.f[fSize] = gib(n)
		}
		rec.f[fSGs] = ""
		pvol[row[4]] = row[0]
	}
	if len(pvol) > 0 {
		sgs := map[string]map[string]bool{}
		for _, row := range r.rows(`SELECT v.naa, s.sg FROM {s}pmax_volumes v JOIN {s}pmax_vol_sgs s ON s.volume = v.id WHERE v.naa IS NOT NULL`+pf.where(true), pf.a()...) {
			addTo(sgs, row[0], row[1])
		}
		for naa, s := range sgs {
			out[naa].f[fSGs] = tmList(s)
		}
	}
	for _, row := range r.rows(`SELECT l.naa, o.cluster, o.svm || '/' || o.volume || '/' || o.name, o.size_bytes FROM {s}ontap_luns o JOIN {s}luns l ON l.id = o.lun_id`+lf.where(false), lf.a()...) {
		rec := get(row[0])
		rec.ar = "ontap:" + row[1]
		rec.f[fArray] = "NetApp " + row[1] + " " + row[2]
		if n, _ := strconv.ParseInt(row[3], 10, 64); n > 0 {
			rec.f[fSize] = gib(n)
		}
	}
	for _, row := range r.rows(`SELECT l.naa, v.system, v.name, v.size_bytes, v.sdc_count FROM {s}pflex_volumes v JOIN {s}luns l ON l.id = v.lun_id`+lf.where(false), lf.a()...) {
		rec := get(row[0])
		rec.ar = "pf:" + row[1]
		rec.f[fArray] = "PowerFlex " + row[1] + " volume " + row[2]
		if n, _ := strconv.ParseInt(row[3], 10, 64); n > 0 {
			rec.f[fSize] = gib(n)
		}
		rec.f["mapped sdcs"] = row[4]
	}
	ds := map[string]map[string]bool{}
	for _, row := range r.rows(`SELECT l.naa, c.name || '/' || d.name FROM {s}ds_devices l JOIN {s}datastores d ON d.id = l.ds_id JOIN {s}vcenters c ON c.id = d.vc_id`+lf.where(false), lf.a()...) {
		addTo(ds, row[0], row[1])
	}
	for naa, rec := range out {
		rec.f[fDatastores] = tmList(ds[naa])
	}
	if hostList == nil || len(hostList) > 0 {
		hl := map[string]map[string]bool{}
		for _, row := range r.rows(`SELECT l.naa, c.name || '/' || h.name FROM {s}luns l JOIN {s}host_luns x ON x.lun_id = l.id
JOIN {s}hosts h ON h.id = x.host_id JOIN {s}vcenters c ON c.id = h.vc_id`+lf.where(false), lf.a()...) {
			addTo(hl, row[0], row[1])
		}
		for naa, rec := range out {
			if hostList == nil || hostList[naa] {
				rec.f[fHostList] = tmList(hl[naa])
			}
		}
	}
	return out
}

// sameSources says which sources answered in both builds, by source key.
type sameSources map[string]bool

// fieldSource is the source a field of an object comes from.
func fieldSource(kind, field string, rec *objRec) string {
	switch kind {
	case "vm":
		if field == fFabrics {
			return "fabric" // from the MDS logins
		}
		return "vc:" + rec.vc
	case "host":
		switch {
		case strings.HasPrefix(field, pLogin), strings.HasPrefix(field, pZones), strings.HasPrefix(field, pTargets):
			return "fabric"
		case strings.HasPrefix(field, pFI):
			return "ucs"
		}
		return "vc:" + rec.vc
	}
	switch field {
	case fArray, fSize, fSGs, "mapped sdcs":
		if rec.ar != "" {
			return rec.ar
		}
	case fHostList:
		return "hostlists"
	}
	return "vc"
}

// existSource is the source that says whether an object exists.
func existSource(kind string, rec *objRec) string {
	if kind == "lun" {
		return "vc"
	}
	return "vc:" + rec.vc
}

// delta is the old values of the fields that changed between two states of
// one object, comparing only fields whose source answered both times. An
// object only in the new build gets {exists: no}; one only in the old build
// gets its whole old state. skipped collects sources not compared.
func delta(kind string, old, cur *objRec, same sameSources, skipped map[string]bool) ObjState {
	switch {
	case old == nil && cur == nil:
		return nil
	case old == nil:
		if src := existSource(kind, cur); !same[src] {
			skipped[src] = true
			return nil
		}
		return ObjState{fExists: "no"}
	case cur == nil:
		if src := existSource(kind, old); !same[src] {
			skipped[src] = true
			return nil
		}
		out := ObjState{}
		for k, v := range old.f {
			out[k] = v
		}
		out[fExists] = "yes"
		return out
	}
	out := ObjState{}
	seen := func(k string, rec *objRec) bool {
		src := fieldSource(kind, k, rec)
		if !same[src] {
			skipped[src] = true
			return false
		}
		return true
	}
	for k, v := range old.f {
		if nv, ok := cur.f[k]; (!ok || !sameValue(k, nv, v)) && seen(k, old) {
			out[k] = v
		}
	}
	for k, nv := range cur.f {
		if _, ok := old.f[k]; !ok && nv != "" && seen(k, cur) {
			out[k] = "" // the field did not exist (a new HBA)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sameValue compares two values of a field; switch ports spelled another
// way by an older release ("fc01/01") are the same port.
func sameValue(field, a, b string) bool {
	if a == b {
		return true
	}
	if !strings.HasPrefix(field, pLogin) {
		return false
	}
	norm := func(v string) string {
		parts := strings.Split(v, ", ")
		for i, p := range parts {
			if sw, rest, ok := strings.Cut(p, " "); ok {
				port, tail, _ := strings.Cut(rest, " ")
				parts[i] = sw + " " + portNameKey(port) + " " + tail
			}
		}
		sort.Strings(parts)
		return strings.Join(parts, ", ")
	}
	return norm(a) == norm(b)
}

// Delta is one recorded change to an object: the old values of the fields
// that changed between the builds at Since and Until.
type Delta struct {
	Until, Since string
	Old          ObjState
}

// Uncertain is a field that changed in a window holding T: the two builds
// around T disagree and the change happened somewhere between them.
type Uncertain struct {
	Field, Since, Until string
}

// ReverseApply returns the state at T from the current state and the
// object's deltas: every delta recorded after T is undone, newest first. A
// delta whose window holds T (Since < T < Until) is undone too (the value
// T's own build saw) and its fields are returned as uncertain. at, Until
// and Since are RFC 3339 UTC, so they compare as strings.
func ReverseApply(cur ObjState, deltas []Delta, at string) (ObjState, []Uncertain) {
	out := ObjState{}
	for k, v := range cur {
		out[k] = v
	}
	ds := append([]Delta(nil), deltas...)
	sort.SliceStable(ds, func(i, j int) bool { return ds[i].Until > ds[j].Until })
	var unsure []Uncertain
	for _, d := range ds {
		if d.Until <= at {
			break
		}
		if d.Old[fExists] == "no" {
			// The object did not exist before this build: nothing else to undo.
			out = ObjState{fExists: "no"}
		} else {
			if out[fExists] == "no" {
				out = ObjState{}
			}
			for k, v := range d.Old {
				if v == "" {
					delete(out, k)
				} else {
					out[k] = v
				}
			}
		}
		if d.Since < at {
			for k := range d.Old {
				unsure = append(unsure, Uncertain{k, d.Since, d.Until})
			}
		}
	}
	if out[fExists] == "" {
		out[fExists] = "yes"
	}
	return out, unsure
}

// initObjHistory starts the per-object history afresh at nowS.
func initObjHistory(ctx context.Context, db *sql.DB, nowS string) error {
	if _, err := db.ExecContext(ctx, objHistorySchema); err != nil {
		return err
	}
	for _, q := range []string{"DELETE FROM obj_history", "DELETE FROM obj_history_gaps"} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return setMeta(ctx, db, "obj_history_from", nowS)
}

// recordObjHistory carries the per-object history forward from the
// previous snapshot (attached as p) and adds this build's deltas. It runs
// after the differ's scope (its both_* tables). A failure leaves the history
// starting now; the build goes on.
func recordObjHistory(d *differ, prevAt, nowS, cutoff string) {
	if d.err != nil {
		return
	}
	ctx, db := d.ctx, d.db
	for _, t := range tmTables {
		if !d.hasTable("p.", t) || !d.hasTable("main.", t) {
			// A snapshot from a release before these tables: the history starts now.
			slog.Info("topology: time machine history starts now (previous snapshot has no " + t + ")")
			if err := initObjHistory(ctx, db, nowS); err != nil {
				d.err = err
			}
			return
		}
	}
	if err := recordObjHistoryErr(d, prevAt, nowS, cutoff); err != nil {
		// Never the change history's failure: the differ's error is cleared.
		d.err = nil
		slog.Warn("topology: time machine history starts afresh", "err", err)
		if err := initObjHistory(ctx, db, nowS); err != nil {
			d.err = err
		}
	}
}

// tmTables are the tables the object states read, in both snapshots.
var tmTables = []string{"vcenters", "vms", "hosts", "hbas", "datastores", "ds_devices", "vm_rdms", "vm_paths", "luns", "host_luns",
	"fabric_logins", "switch_ports", "ucs_vhbas", "zone_members", "zones", "initiators", "pmax_volumes", "pmax_vol_sgs", "pmax_ports",
	"ontap_luns", "pflex_volumes"}

func recordObjHistoryErr(d *differ, prevAt, nowS, cutoff string) error {
	ctx, db := d.ctx, d.db
	if _, err := db.ExecContext(ctx, objHistorySchema); err != nil {
		return err
	}
	from := ""
	if d.hasTable("p.", "obj_history") {
		_ = db.QueryRowContext(ctx, "SELECT value FROM p.meta WHERE key='obj_history_from'").Scan(&from)
		for _, q := range []string{
			"INSERT INTO obj_history SELECT ref, until, since, state FROM p.obj_history WHERE until >= ?",
			"INSERT INTO obj_history_gaps SELECT until, since, what FROM p.obj_history_gaps WHERE until >= ?",
		} {
			if _, err := db.ExecContext(ctx, q, cutoff); err != nil {
				return fmt.Errorf("copy history: %w", err)
			}
		}
	}
	if from == "" {
		// The first build that keeps it: the previous snapshot is the start.
		from = prevAt
	}
	if from < cutoff {
		from = cutoff
	}
	if err := setMeta(ctx, db, "obj_history_from", from); err != nil {
		return err
	}

	same, err := d.sameSources()
	if err != nil {
		return err
	}
	oldR := &stateReader{ctx: ctx, db: db, s: "p."}
	newR := &stateReader{ctx: ctx, db: db, s: "main."}
	oldPorts, newPorts := oldR.arrayPorts(), newR.arrayPorts()
	// Devices whose host list may have changed: those seen by hosts whose
	// device digest changed, or by hosts in only one build.
	var hostList map[string]bool
	if d.sigs {
		hostList = map[string]bool{}
		for _, row := range d.query(`SELECT l.naa FROM main.host_luns x JOIN main.luns l ON l.id = x.lun_id JOIN main.hosts h ON h.id = x.host_id
JOIN main.vcenters c ON c.id = h.vc_id WHERE (c.name, h.name) IN (SELECT vc, name FROM chg_host) OR (c.name, h.name) NOT IN (SELECT vc, name FROM both_host)
UNION SELECT l.naa FROM p.host_luns x JOIN p.luns l ON l.id = x.lun_id JOIN p.hosts h ON h.id = x.host_id
JOIN p.vcenters c ON c.id = h.vc_id WHERE (c.name, h.name) IN (SELECT vc, name FROM chg_host) OR (c.name, h.name) NOT IN (SELECT vc, name FROM both_host)`) {
			hostList[row[0]] = true
		}
		if d.err != nil {
			return d.err
		}
	} else {
		same["hostlists"] = false
		hostList = map[string]bool{}
	}
	type kindStates struct {
		kind     string
		old, cur map[string]*objRec
	}
	// Only objects whose rows differ between the builds are read in full
	// (candidates); the rest cannot have changed.
	vmC, hostC, lunC := d.tmCandidates(hostList)
	if d.err != nil {
		return d.err
	}
	vmF := func(r *stateReader, keys []string) map[string]*objRec {
		return chunked(keys, func(f *filter) map[string]*objRec { return r.vmStates(f) }, "(c.name, v.name)")
	}
	hostF := func(r *stateReader, keys []string, ports map[string]string) map[string]*objRec {
		return chunked(keys, func(f *filter) map[string]*objRec { return r.hostStates(f, ports) }, "(c.name, h.name)")
	}
	lunF := func(r *stateReader, keys []string) map[string]*objRec {
		out := map[string]*objRec{}
		for i := 0; i < len(keys); i += tmChunk {
			for k, v := range r.lunStates(keys[i:min(i+tmChunk, len(keys))], hostList) {
				out[k] = v
			}
		}
		return out
	}
	kinds := []kindStates{
		{"vm", vmF(oldR, vmC), vmF(newR, vmC)},
		{"host", hostF(oldR, hostC, oldPorts), hostF(newR, hostC, newPorts)},
		{"lun", lunF(oldR, lunC), lunF(newR, lunC)},
	}
	if err := cmpErr(oldR.err, newR.err); err != nil {
		return err
	}
	skipped := map[string]bool{}
	type row struct{ ref, state string }
	var rows []row
	dropped := 0
	for _, k := range kinds {
		keys := make([]string, 0, len(k.cur)+len(k.old))
		for key := range k.cur {
			keys = append(keys, key)
		}
		for key := range k.old {
			if k.cur[key] == nil {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			dl := delta(k.kind, k.old[key], k.cur[key], same, skipped)
			if dl == nil {
				continue
			}
			if len(rows) >= objHistoryMaxPerBuild {
				dropped++
				continue
			}
			b, _ := json.Marshal(dl)
			rows = append(rows, row{k.kind + ":" + key, string(b)})
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ins, err := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO obj_history(ref,until,since,state) VALUES(?,?,?,?)")
	if err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := ins.ExecContext(ctx, r.ref, nowS, prevAt, r.state); err != nil {
			return err
		}
	}
	gap := func(what string) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO obj_history_gaps(until,since,what) VALUES(?,?,?)", nowS, prevAt, what)
		return err
	}
	if dropped > 0 {
		if err := gap(fmt.Sprintf("%d objects changed past the %d kept per build", dropped, objHistoryMaxPerBuild)); err != nil {
			return err
		}
	}
	for _, src := range sortedKeys(skipped) {
		if err := gap(gapText(src)); err != nil {
			return err
		}
	}
	// Cap the whole history, oldest builds first.
	if _, err := tx.ExecContext(ctx, `DELETE FROM obj_history WHERE until < (SELECT until FROM obj_history ORDER BY until DESC LIMIT 1 OFFSET ?)`, objHistoryMaxRows); err != nil {
		return err
	}
	return tx.Commit()
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// gapText says in plain words what a skipped source means.
func gapText(src string) string {
	kind, name, _ := strings.Cut(src, ":")
	switch kind {
	case "vc":
		if name == "" {
			return "vCenter exports differed between the builds: device hosts and datastores not compared"
		}
		return "vCenter " + name + " missing from one build: its VMs and hosts not compared"
	case "fabric":
		return "switches differed between the builds: logins and zones not compared"
	case "ucs":
		return "UCS domains differed between the builds: FI of each HBA not compared"
	case "arr":
		return "array " + name + " missing from one build: its devices not compared"
	case "ontap":
		return "NetApp cluster " + name + " missing from one build: its LUNs not compared"
	case "pf":
		return "PowerFlex system " + name + " missing from one build: its volumes not compared"
	case "hostlists":
		return "device host lists not compared (previous snapshot without digests)"
	}
	return src + " not compared"
}

// sameSources lists the sources that answered in both builds.
func (d *differ) sameSources() (sameSources, error) {
	same := sameSources{"vc": d.sameVC, "fabric": d.sameSW, "hostlists": true}
	for _, r := range d.query("SELECT name FROM both_vc") {
		same["vc:"+r[0]] = true
	}
	for _, r := range d.query("SELECT array FROM both_arr") {
		same["arr:"+r[0]] = true
	}
	for _, r := range d.query("SELECT system FROM (SELECT DISTINCT system FROM main.pflex_volumes INTERSECT SELECT DISTINCT system FROM p.pflex_volumes)") {
		same["pf:"+r[0]] = true
	}
	for _, r := range d.query("SELECT cluster FROM (SELECT DISTINCT cluster FROM main.ontap_luns INTERSECT SELECT DISTINCT cluster FROM p.ontap_luns)") {
		same["ontap:"+r[0]] = true
	}
	var nb, nm, np int
	for _, x := range []struct {
		q string
		n *int
	}{
		{"SELECT count(*) FROM both_ucs", &nb},
		{"SELECT count(DISTINCT domain) FROM main.ucs_vhbas", &nm},
		{"SELECT count(DISTINCT domain) FROM p.ucs_vhbas", &np},
	} {
		if r := d.query(x.q); len(r) == 1 {
			*x.n = int(atoi64(r[0][0]))
		}
	}
	same["ucs"] = nb == nm && nb == np
	return same, d.err
}

// tmChunk is how many objects one state query reads.
const tmChunk = 400

// chunked reads the states of keys ("vc/name") in chunks, cols naming the
// key columns of the query.
func chunked(keys []string, read func(f *filter) map[string]*objRec, cols string) map[string]*objRec {
	out := map[string]*objRec{}
	for i := 0; i < len(keys); i += tmChunk {
		chunk := keys[i:min(i+tmChunk, len(keys))]
		args := make([]any, 0, 2*len(chunk))
		for _, k := range chunk {
			vc, name, _ := strings.Cut(k, "/")
			args = append(args, vc, name)
		}
		vals := strings.TrimSuffix(strings.Repeat("(?,?),", len(chunk)), ",")
		for k, v := range read(&filter{cols + " IN (VALUES " + vals + ")", args}) {
			out[k] = v
		}
	}
	return out
}

// tmCandidates lists the VMs, hosts and devices whose rows differ between
// the builds (both directions, compared in SQLite as the differ does):
// only those are read in full.
func (d *differ) tmCandidates(hostList map[string]bool) (vms, hosts, luns []string) {
	both := func(tables ...string) bool {
		for _, t := range tables {
			if !d.hasTable("main.", t) || !d.hasTable("p.", t) {
				return false
			}
		}
		return true
	}
	collect := func(set map[string]bool, nkey int, q string, tables ...string) {
		if !both(tables...) {
			return
		}
		for _, added := range []bool{true, false} {
			for _, r := range d.diff(q, added) {
				set[strings.Join(r[:nkey], "/")] = true
			}
		}
	}
	vm, host, lun := map[string]bool{}, map[string]bool{}, map[string]bool{}
	const vmBase = `FROM {s}vms v JOIN {s}vcenters c ON c.id = v.vc_id`
	collect(vm, 2, `SELECT c.name, v.name, v.host_name, v.cluster, COALESCE(v.fabrics, -1), v.ds_name, v.rdm_sig `+vmBase, "vms")
	collect(vm, 2, `SELECT c.name, v.name, d.name `+vmBase+` JOIN {s}vm_datastores x ON x.vm_id = v.id JOIN {s}datastores d ON d.id = x.ds_id`, "vm_datastores")
	collect(vm, 2, `SELECT DISTINCT c.name, v.name, l.naa `+vmBase+` JOIN {s}vm_paths p ON p.vm_id = v.id JOIN {s}luns l ON l.id = p.lun_id WHERE p.host_sees_lun = 0`, "vm_paths")
	// VMs on a datastore whose devices changed.
	dsChg, dsNAA := map[string]bool{}, map[string]bool{}
	if both("ds_devices") {
		for _, added := range []bool{true, false} {
			for _, r := range d.diff(`SELECT c.name, d.name, dd.naa FROM {s}ds_devices dd JOIN {s}datastores d ON d.id = dd.ds_id JOIN {s}vcenters c ON c.id = d.vc_id`, added) {
				dsChg[r[0]+"/"+r[1]], dsNAA[r[2]] = true, true
			}
		}
	}
	for k := range dsChg {
		vc, ds, _ := strings.Cut(k, "/")
		for _, s := range []string{"main.", "p."} {
			for _, r := range d.query(`SELECT c.name, v.name FROM `+s+`vms v JOIN `+s+`vcenters c ON c.id = v.vc_id
WHERE c.name = ? AND (v.ds_name = ? OR v.id IN (SELECT x.vm_id FROM `+s+`vm_datastores x JOIN `+s+`datastores d ON d.id = x.ds_id WHERE d.name = ? AND d.vc_id = c.id))`, vc, ds, ds) {
				vm[r[0]+"/"+r[1]] = true
			}
		}
	}
	const hbaBase = `FROM {s}hbas b JOIN {s}hosts h ON h.id = b.host_id JOIN {s}vcenters c ON c.id = h.vc_id`
	collect(host, 2, `SELECT c.name, h.name, h.cluster, h.luns_sig FROM {s}hosts h JOIN {s}vcenters c ON c.id = h.vc_id`, "hosts")
	collect(host, 2, `SELECT c.name, h.name, b.wwpn `+hbaBase, "hbas")
	collect(host, 2, `SELECT c.name, h.name, l.switch, l.port, COALESCE(p.state, '') `+hbaBase+` JOIN {s}fabric_logins l ON l.wwpn = b.wwpn
LEFT JOIN {s}switch_ports p ON p.switch = l.switch AND p.port = l.port`, "fabric_logins")
	collect(host, 2, `SELECT c.name, h.name, u.domain, u.fi `+hbaBase+` JOIN {s}ucs_vhbas u ON u.wwpn = b.wwpn`, "ucs_vhbas")
	collect(host, 2, `SELECT c.name, h.name, z.name, COALESCE(m2.wwpn, '') `+hbaBase+` JOIN {s}zone_members m ON m.wwpn = b.wwpn JOIN {s}zones z ON z.id = m.zone_id
LEFT JOIN {s}zone_members m2 ON m2.zone_id = m.zone_id AND m2.wwpn <> m.wwpn AND m2.wwpn NOT IN (SELECT wwpn FROM {s}initiators)`, "zone_members")
	// Big tables with a unique key: joined on it (index lookups) rather than sorted for EXCEPT.
	keyed := func(set map[string]bool, table, q string) {
		if !both(table) {
			return
		}
		for _, x := range [][2]string{{"main.", "p."}, {"p.", "main."}} {
			for _, r := range d.query(strings.NewReplacer("{a}", x[0], "{b}", x[1]).Replace(q)) {
				set[r[0]] = true
			}
		}
	}
	keyed(lun, "luns", `SELECT a.naa FROM {a}luns a LEFT JOIN {b}luns b ON b.naa = a.naa
WHERE b.naa IS NULL OR b.host_count <> a.host_count OR b.datastore_count <> a.datastore_count OR b.rdm_vm_count <> a.rdm_vm_count`)
	keyed(lun, "pmax_volumes", `SELECT a.naa FROM {a}pmax_volumes a LEFT JOIN {b}pmax_volumes b ON b.array = a.array AND b.dev_id = a.dev_id
WHERE a.naa IS NOT NULL AND (b.dev_id IS NULL OR b.naa IS NOT a.naa OR b.size_bytes IS NOT a.size_bytes OR b.sgs_sig <> a.sgs_sig)`)
	collect(lun, 1, `SELECT l.naa, o.cluster, o.svm, o.volume, o.name, o.size_bytes FROM {s}ontap_luns o JOIN {s}luns l ON l.id = o.lun_id`, "ontap_luns")
	collect(lun, 1, `SELECT l.naa, v.system, v.name, v.size_bytes, v.sdc_count FROM {s}pflex_volumes v JOIN {s}luns l ON l.id = v.lun_id`, "pflex_volumes")
	// Devices whose datastore changed (from the datastore comparison above).
	for k := range dsNAA {
		lun[k] = true
	}
	for k := range hostList {
		lun[k] = true
	}
	return sortedKeys(vm), sortedKeys(host), sortedKeys(lun)
}
