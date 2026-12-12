package topology

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/vcenter/vcevents"
)

// Change history ("what changed, and when").
//
// Each build compares the new snapshot with the one it replaces and appends
// one row per change to the changes table: zoning, logins, port state,
// masking seen from the hosts, storage group members, device sizes, RDMs,
// VM moves, PowerFlex mappings, UCS vHBAs and new or cleared problems. The
// history of the old file is copied forward, so every snapshot carries the
// last ChangeKeepDays of it and API replicas need nothing else.
//
// A change is known to have happened between two builds: Since is the old
// build's time, At the new one's. Objects of a source that is missing from
// either build (switch not polled, vCenter export missing) are not compared,
// so a source outage never reads as thousands of removals; the source itself
// is reported as no longer polled.

const (
	// ChangeKeepDays is how long history is kept.
	ChangeKeepDays = 90
	// changeMaxRows caps the whole history; the oldest rows go first.
	changeMaxRows = 250_000
	// changeMaxPerKind caps the rows one kind adds per build; the rest is one summary row.
	changeMaxPerKind = 500
	// changeMaxNames is how many names a grouped row lists in its detail.
	changeMaxNames = 12
)

const changesSchema = `
CREATE TABLE changes (
  id INTEGER PRIMARY KEY, at TEXT NOT NULL, since TEXT NOT NULL,
  kind TEXT NOT NULL, action TEXT NOT NULL, object TEXT NOT NULL, detail TEXT NOT NULL);
CREATE INDEX changes_at ON changes(at, id);
CREATE INDEX changes_kind ON changes(kind, at);
-- Objects a change touches ("vm:vc/name", "host:vc/name", "lun:naa", "wwpn:..", "switch:..",
-- "port:switch/port", "sg:array/sg", "ds:vc/name", "array:..", "fabric:A", "pflex:system/volume", "ocp:cluster").
CREATE TABLE change_refs (ref TEXT NOT NULL, change_id INTEGER NOT NULL, PRIMARY KEY (ref, change_id)) WITHOUT ROWID;
CREATE INDEX change_refs_change ON change_refs(change_id);
`

// Change kinds.
const (
	ChangeVM        = "vm"        // VM added, removed, moved to another host or datastore
	ChangeHost      = "host"      // ESXi host added, removed, moved to another cluster
	ChangeMasking   = "masking"   // a device became visible / invisible to hosts
	ChangeRDM       = "rdm"       // RDM added to / removed from a VM
	ChangeDatastore = "datastore" // datastore added, removed, grown
	ChangeZone      = "zone"      // zone created, deleted, members added / removed
	ChangeLogin     = "login"     // a WWPN logged in to / out of a switch port
	ChangePort      = "port"      // switch port state or speed changed
	ChangeSG        = "sg"        // PowerMax devices added to / removed from a storage group
	ChangeDevice    = "device"    // PowerMax device created, deleted, expanded
	ChangePowerFlex = "powerflex" // PowerFlex volume mapped / unmapped, expanded
	ChangeOpenShift = "openshift" // PVs created / deleted
	ChangeUCS       = "ucs"       // vHBA moved to another FI or profile; FC uplink state
	ChangeProblem   = "problem"   // a problem SANset flags appeared or cleared
	ChangeSource    = "source"    // a source started or stopped reporting
	ChangeEMS       = "ems"       // an ONTAP EMS event (Harvest), at the event's own time
	// ChangeVersion ("version", versions.go): software or firmware version of an array, switch, system, domain or host
)

// ChangeKinds lists every kind in display order.
var ChangeKinds = []string{ChangeLogin, ChangePort, ChangeZone, ChangeMasking, ChangeSG, ChangeDevice, ChangeRDM,
	ChangeDatastore, ChangeVM, ChangeHost, ChangePowerFlex, ChangeOpenShift, ChangeUCS, ChangeEMS, ChangeVCEvent, ChangeVersion, ChangeConfig, ChangeProblem, ChangeSource,
	ChangePortChannel}

type changeRow struct {
	kind, action, object, detail string
	refs                         []string
	at                           string // "" : the build's time (EMS events carry their own)
}

// changeLog collects the rows of one build and enforces the per-kind cap.
type changeLog struct {
	rows  []changeRow
	count map[string]int
	extra map[string]int
}

func (l *changeLog) add(kind, action, object, detail string, refs ...string) {
	if l.count == nil {
		l.count, l.extra = map[string]int{}, map[string]int{}
	}
	if l.count[kind] >= changeMaxPerKind {
		l.extra[kind]++
		return
	}
	l.count[kind]++
	l.rows = append(l.rows, changeRow{kind: kind, action: action, object: object, detail: detail, refs: refs})
}

func (l *changeLog) finish() {
	for _, k := range sortedKeys(l.extra) {
		l.rows = append(l.rows, changeRow{kind: k, action: "more", object: fmt.Sprintf("%d more", l.extra[k]),
			detail: fmt.Sprintf("%d more %s changes in this build than are listed one by one", l.extra[k], k)})
	}
}

// recordChanges compares the freshly built db (main) with prev and writes the
// change history into main. db must hold a single connection. A missing prev
// (first build) records nothing but the start of history.
func recordChanges(ctx context.Context, db *sql.DB, prev string, at time.Time, ems []ontap.Event, vce []*vcevents.File) (int, error) {
	nowS := at.UTC().Format(time.RFC3339)
	if prev == "" {
		// No history to compare with (first build, or the previous snapshot
		// could not be read): still keep the ONTAP EMS events, which carry
		// their own time, so a retried build does not drop them.
		if err := setMeta(ctx, db, "changes_from", nowS); err != nil {
			return 0, err
		}
		if err := initObjHistory(ctx, db, nowS); err != nil { // time machine (timemachine.go)
			return 0, err
		}
		cut := at.Add(-ChangeKeepDays * 24 * time.Hour).UTC().Format(time.RFC3339)
		rows, err := emsChanges(ctx, db, ems, cut, nowS)
		if err != nil {
			return 0, fmt.Errorf("ems events: %w", err)
		}
		vrows, err := vcEventChanges(ctx, db, vce, cut, nowS) // vCenter events carry their own time too
		if err != nil {
			return 0, fmt.Errorf("vcenter events: %w", err)
		}
		rows = append(rows, vrows...)
		return len(rows), writeChanges(ctx, db, rows, "", nowS)
	}
	if _, err := db.ExecContext(ctx, "ATTACH DATABASE ? AS p", "file:"+prev+"?mode=ro"); err != nil {
		return 0, fmt.Errorf("attach previous snapshot: %w", err)
	}
	defer db.ExecContext(context.Background(), "DETACH DATABASE p")

	var prevVer, prevAt, from string
	_ = db.QueryRowContext(ctx, "SELECT value FROM p.meta WHERE key='schema_version'").Scan(&prevVer)
	_ = db.QueryRowContext(ctx, "SELECT value FROM p.meta WHERE key='built_at'").Scan(&prevAt)
	_ = db.QueryRowContext(ctx, "SELECT value FROM p.meta WHERE key='changes_from'").Scan(&from)
	if from == "" {
		from = prevAt
	}
	if from == "" {
		from = nowS
	}
	cutoff := at.Add(-ChangeKeepDays * 24 * time.Hour).UTC().Format(time.RFC3339)
	if from < cutoff {
		from = cutoff
	}

	// Carry the old history forward.
	var hasOld int
	_ = db.QueryRowContext(ctx, "SELECT count(*) FROM p.sqlite_master WHERE type='table' AND name='changes'").Scan(&hasOld)
	if hasOld > 0 {
		for _, q := range []string{
			"INSERT INTO changes(id,at,since,kind,action,object,detail) SELECT id,at,since,kind,action,object,detail FROM p.changes WHERE at >= ?",
			"INSERT INTO change_refs(ref,change_id) SELECT r.ref, r.change_id FROM p.change_refs r JOIN changes c ON c.id = r.change_id",
		} {
			args := []any{}
			if strings.Contains(q, "?") {
				args = append(args, cutoff)
			}
			if _, err := db.ExecContext(ctx, q, args...); err != nil {
				return 0, fmt.Errorf("copy history: %w", err)
			}
		}
	}
	if err := setMeta(ctx, db, "changes_from", from); err != nil {
		return 0, err
	}
	if err := carryFirstSeen(ctx, db); err != nil {
		return 0, fmt.Errorf("check findings: %w", err)
	}

	// ONTAP EMS events new since the copied history (they carry their own time).
	emsRows, err := emsChanges(ctx, db, ems, cutoff, nowS)
	if err != nil {
		return 0, fmt.Errorf("ems events: %w", err)
	}
	vcRows, err := vcEventChanges(ctx, db, vce, cutoff, nowS) // vCenter events (vcevents.go), at their own time
	if err != nil {
		return 0, fmt.Errorf("vcenter events: %w", err)
	}
	emsRows = append(emsRows, vcRows...)
	if err := writeChanges(ctx, db, emsRows, prevAt, nowS); err != nil {
		return 0, err
	}

	// Snapshots from before schema 7 lack tables the comparison reads.
	if v := atoi(prevVer); v < 7 || prevAt == "" {
		if err := initObjHistory(ctx, db, nowS); err != nil { // time machine (timemachine.go)
			return 0, err
		}
		return len(emsRows), nil
	}
	d := &differ{ctx: ctx, db: db}
	d.scope()
	var log changeLog
	d.sources(&log)
	d.hosts(&log)
	d.vms(&log)
	d.datastores(&log)
	d.masking(&log)
	d.rdms(&log)
	d.zones(&log)
	d.logins(&log)
	d.ports(&log)
	d.portChannels(&log) // port-channel members joined, left, up, down (changes_pc.go)
	d.storageGroups(&log)
	d.devices(&log)
	d.powerflex(&log)
	d.openshift(&log)
	d.ucs(&log)
	d.problems(&log)
	d.versions(&log)
	recordObjHistory(d, prevAt, nowS, cutoff) // time machine (timemachine.go)
	if d.err != nil {
		return 0, d.err
	}
	log.finish()
	if err := writeChanges(ctx, db, log.rows, prevAt, nowS); err != nil {
		return 0, err
	}
	// Cap the whole history.
	if _, err := db.ExecContext(ctx, `DELETE FROM changes WHERE id <= (SELECT id FROM changes ORDER BY id DESC LIMIT 1 OFFSET ?)`, changeMaxRows); err != nil {
		return 0, err
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM change_refs WHERE change_id NOT IN (SELECT id FROM changes)`); err != nil {
		return 0, err
	}
	return len(log.rows) + len(emsRows), nil
}

func writeChanges(ctx context.Context, db *sql.DB, rows []changeRow, since, at string) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var next int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(max(id),0) FROM changes").Scan(&next); err != nil {
		return err
	}
	ins, err := tx.PrepareContext(ctx, "INSERT INTO changes(id,at,since,kind,action,object,detail) VALUES(?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	insRef, err := tx.PrepareContext(ctx, "INSERT OR IGNORE INTO change_refs(ref,change_id) VALUES(?,?)")
	if err != nil {
		return err
	}
	for _, r := range rows {
		next++
		rAt, rSince := at, since
		if r.at != "" {
			rAt, rSince = r.at, r.at
		}
		if _, err := ins.ExecContext(ctx, next, rAt, rSince, r.kind, r.action, r.object, r.detail); err != nil {
			return err
		}
		for _, ref := range r.refs {
			if ref == "" {
				continue
			}
			if _, err := insRef.ExecContext(ctx, ref, next); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func setMeta(ctx context.Context, db *sql.DB, k, v string) error {
	_, err := db.ExecContext(ctx, "INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)", k, v)
	return err
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// differ runs the comparisons. Queries are written once with {s} for the
// schema ("main." or "p.") and compared with EXCEPT, so the work stays in
// SQLite (1.3M host-device rows at full scale) instead of Go maps.
type differ struct {
	ctx context.Context
	db  *sql.DB
	err error
	// hostOf: wwpn -> "vc/host", from both builds, to name the host behind an HBA.
	hostOf map[string]string
	// sigs: both snapshots carry the list digests, so chg_host, chg_vm and chg_vol narrow the comparisons.
	sigs bool
	// portOf: array target WWPN -> its array and port ("000120000123 FA-1D:4"), and the array ref.
	portOf map[string][2]string
	// same*: both builds hold the same vCenters, switches, PowerFlex systems.
	// When a set differs (a source missing from one build, or new), problems
	// that depend on that source are not compared: a switch that did not
	// report is not thousands of "HBA not logged in" appearing.
	sameVC, sameSW, samePF bool
	zoneFab                string // SQL for a zone's fabric (site + letter when sites are set)
}

func (d *differ) hasColumn(table, col string) bool {
	n := 0
	for _, s := range []string{"main", "p"} {
		for _, r := range d.query("SELECT name FROM pragma_table_info(?, ?)", table, s) {
			if r[0] == col {
				n++
			}
		}
	}
	return n == 2
}

func (d *differ) exec(q string) {
	if d.err != nil {
		return
	}
	if _, err := d.db.ExecContext(d.ctx, q); err != nil {
		d.err = fmt.Errorf("changes: %w\n%s", err, q)
	}
}

// scopeOf picks the narrow temp table when both snapshots carry digests.
func (d *differ) scopeOf(narrow, wide string) string {
	if d.sigs {
		return narrow
	}
	return wide
}

// rows returns q(main) EXCEPT q(p) when added, else q(p) EXCEPT q(main).
func (d *differ) diff(q string, added bool) [][]string {
	a, b := "main.", "p."
	if !added {
		a, b = b, a
	}
	return d.query(strings.ReplaceAll(q, "{s}", a) + "\nEXCEPT\n" + strings.ReplaceAll(q, "{s}", b))
}

func (d *differ) query(q string, args ...any) [][]string {
	if d.err != nil {
		return nil
	}
	rs, err := d.db.QueryContext(d.ctx, q, args...)
	if err != nil {
		d.err = fmt.Errorf("changes: %w\n%s", err, q)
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
			d.err = err
			return nil
		}
		row := make([]string, len(cols))
		for i, v := range vals {
			row[i] = v.String
		}
		out = append(out, row)
	}
	if err := rs.Err(); err != nil {
		d.err = err
	}
	return out
}

// keyed compares rows whose first nkey columns are a key: rows only in the
// new build are added, only in the old one removed, and a key in both with
// other values changed (old, new).
type keyedRow struct{ key, old, new []string }

func (d *differ) keyed(q string, nkey int) (added, removed [][]string, changed []keyedRow) {
	add := d.diff(q, true)
	rem := d.diff(q, false)
	k := func(r []string) string { return strings.Join(r[:nkey], "\x00") }
	remBy := map[string][]string{}
	for _, r := range rem {
		remBy[k(r)] = r
	}
	addKeys := map[string]bool{}
	for _, r := range add {
		addKeys[k(r)] = true
		if o, ok := remBy[k(r)]; ok {
			changed = append(changed, keyedRow{r[:nkey], o[nkey:], r[nkey:]})
			continue
		}
		added = append(added, r)
	}
	for _, r := range rem {
		if !addKeys[k(r)] {
			removed = append(removed, r)
		}
	}
	return added, removed, changed
}

// scope makes temp tables of what both builds polled, so only those are compared.
func (d *differ) scope() {
	// A fabric is site + letter once switches carry a site (schema 22):
	// each site has its own fabrics A and B.
	swFab := "fabric"
	d.zoneFab = "z.fabric"
	if d.hasColumn("switches", "site") && d.hasColumn("zones", "site") {
		swFab, d.zoneFab = siteFabSQL(""), siteFabSQL("z.")
	}
	for _, q := range []string{
		"DROP TABLE IF EXISTS temp.both_vc", "DROP TABLE IF EXISTS temp.both_host", "DROP TABLE IF EXISTS temp.both_vm",
		"DROP TABLE IF EXISTS temp.both_sw", "DROP TABLE IF EXISTS temp.both_zf", "DROP TABLE IF EXISTS temp.both_arr",
		"DROP TABLE IF EXISTS temp.both_pf", "DROP TABLE IF EXISTS temp.both_ocp", "DROP TABLE IF EXISTS temp.both_ucs",
		"DROP TABLE IF EXISTS temp.chg_host", "DROP TABLE IF EXISTS temp.chg_vm", "DROP TABLE IF EXISTS temp.chg_vol",
		"CREATE TEMP TABLE both_vc (name TEXT PRIMARY KEY)",
		"INSERT INTO both_vc SELECT name FROM main.vcenters INTERSECT SELECT name FROM p.vcenters",
		"CREATE TEMP TABLE both_host (vc TEXT, name TEXT, PRIMARY KEY (vc, name))",
		`INSERT INTO both_host SELECT c.name, h.name FROM main.hosts h JOIN main.vcenters c ON c.id = h.vc_id
INTERSECT SELECT c.name, h.name FROM p.hosts h JOIN p.vcenters c ON c.id = h.vc_id`,
		"CREATE TEMP TABLE both_vm (vc TEXT, name TEXT, PRIMARY KEY (vc, name))",
		`INSERT INTO both_vm SELECT c.name, v.name FROM main.vms v JOIN main.vcenters c ON c.id = v.vc_id
INTERSECT SELECT c.name, v.name FROM p.vms v JOIN p.vcenters c ON c.id = v.vc_id`,
		"CREATE TEMP TABLE both_sw (name TEXT PRIMARY KEY)",
		"INSERT INTO both_sw SELECT name FROM main.switches INTERSECT SELECT name FROM p.switches",
		"CREATE TEMP TABLE both_zf (fabric TEXT PRIMARY KEY)",
		// Zones are compared only where the same switches reported them both times:
		// on a site where switches report only their own zones, a missing switch is not a deletion.
		strings.ReplaceAll(`INSERT INTO both_zf SELECT {f} FROM main.switches WHERE zones_read = 1 INTERSECT SELECT {f} FROM p.switches WHERE zones_read = 1
EXCEPT SELECT fabric FROM (SELECT {f} AS fabric, name FROM main.switches WHERE zones_read = 1 EXCEPT SELECT {f}, name FROM p.switches WHERE zones_read = 1)
EXCEPT SELECT fabric FROM (SELECT {f} AS fabric, name FROM p.switches WHERE zones_read = 1 EXCEPT SELECT {f}, name FROM main.switches WHERE zones_read = 1)`, "{f}", swFab),
		"CREATE TEMP TABLE both_arr (array TEXT PRIMARY KEY)",
		"INSERT INTO both_arr SELECT DISTINCT array FROM main.pmax_volumes INTERSECT SELECT DISTINCT array FROM p.pmax_volumes",
		"CREATE TEMP TABLE both_pf (source TEXT PRIMARY KEY)",
		"INSERT INTO both_pf SELECT DISTINCT source FROM main.pflex_volumes INTERSECT SELECT DISTINCT source FROM p.pflex_volumes",
		"CREATE TEMP TABLE both_ocp (name TEXT PRIMARY KEY)",
		"INSERT INTO both_ocp SELECT name FROM main.ocp_clusters INTERSECT SELECT name FROM p.ocp_clusters",
		"CREATE TEMP TABLE both_ucs (domain TEXT PRIMARY KEY)",
		"INSERT INTO both_ucs SELECT DISTINCT domain FROM main.ucs_vhbas INTERSECT SELECT DISTINCT domain FROM p.ucs_vhbas",
	} {
		d.exec(q)
	}
	// Hosts, VMs and devices whose device, RDM or storage group list changed:
	// the big link tables are compared for those only (the full masking
	// comparison is 1.3M rows a side and took ~4 s at site scale). A previous
	// snapshot without the digests (schema 7) compares everything once.
	d.sigs = d.hasColumn("hosts", "luns_sig") && d.hasColumn("vms", "rdm_sig") && d.hasColumn("pmax_volumes", "sgs_sig")
	if d.sigs {
		for _, q := range []string{
			"CREATE TEMP TABLE chg_host (vc TEXT, name TEXT, PRIMARY KEY (vc, name))",
			`INSERT INTO chg_host SELECT c.name, h.name FROM main.hosts h JOIN main.vcenters c ON c.id = h.vc_id
JOIN p.vcenters pc ON pc.name = c.name JOIN p.hosts ph ON ph.vc_id = pc.id AND ph.name = h.name WHERE ph.luns_sig <> h.luns_sig`,
			"CREATE TEMP TABLE chg_vm (vc TEXT, name TEXT, PRIMARY KEY (vc, name))",
			`INSERT INTO chg_vm SELECT c.name, v.name FROM main.vms v JOIN main.vcenters c ON c.id = v.vc_id
JOIN p.vcenters pc ON pc.name = c.name JOIN p.vms pv ON pv.vc_id = pc.id AND pv.name = v.name WHERE pv.rdm_sig <> v.rdm_sig`,
			"CREATE TEMP TABLE chg_vol (array TEXT, dev_id TEXT, PRIMARY KEY (array, dev_id))",
			`INSERT INTO chg_vol SELECT v.array, v.dev_id FROM main.pmax_volumes v LEFT JOIN p.pmax_volumes pv ON pv.array = v.array AND pv.dev_id = v.dev_id
WHERE v.array IN (SELECT array FROM both_arr) AND (pv.dev_id IS NULL OR pv.sgs_sig <> v.sgs_sig)
UNION SELECT pv.array, pv.dev_id FROM p.pmax_volumes pv LEFT JOIN main.pmax_volumes v ON pv.array = v.array AND pv.dev_id = v.dev_id
WHERE pv.array IN (SELECT array FROM both_arr) AND v.dev_id IS NULL`,
		} {
			d.exec(q)
		}
	}
	d.hostOf = map[string]string{}
	for _, s := range []string{"p.", "main."} {
		for _, r := range d.query("SELECT b.wwpn, c.name || '/' || h.name FROM " + s + "hbas b JOIN " + s + "hosts h ON h.id = b.host_id JOIN " + s + "vcenters c ON c.id = h.vc_id") {
			d.hostOf[r[0]] = r[1]
		}
	}
	d.portOf = map[string][2]string{}
	for _, s := range []string{"p.", "main."} {
		for _, r := range d.query("SELECT wwpn, array, port FROM " + s + "pmax_ports") {
			d.portOf[r[0]] = [2]string{r[1] + " " + r[2], "array:" + r[1]}
		}
		if d.hasTable(s, "ontap_lifs") {
			for _, r := range d.query("SELECT wwpn, cluster, svm || ':' || name FROM " + s + "ontap_lifs") {
				d.portOf[r[0]] = [2]string{r[1] + " " + r[2], ""}
			}
		}
	}
	same := func(both, q string) bool {
		var nb, nm, np int
		for _, x := range []struct {
			q string
			n *int
		}{{"SELECT count(*) FROM " + both, &nb}, {strings.ReplaceAll(q, "{s}", "main."), &nm}, {strings.ReplaceAll(q, "{s}", "p."), &np}} {
			if r := d.query(x.q); len(r) == 1 {
				*x.n = int(atoi64(r[0][0]))
			}
		}
		return nb == nm && nb == np
	}
	d.sameVC = same("both_vc", "SELECT count(*) FROM {s}vcenters")
	d.sameSW = same("both_sw", "SELECT count(*) FROM {s}switches")
	d.samePF = same("both_pf", "SELECT count(DISTINCT source) FROM {s}pflex_volumes")
}

func (d *differ) hasTable(schema, name string) bool {
	r := d.query("SELECT count(*) FROM "+schema+"sqlite_master WHERE type='table' AND name=?", name)
	return len(r) == 1 && r[0][0] != "0"
}

// hbaName names a WWPN for a person: "aa:bb:.. (esx-01)" when a host owns
// it, "aa:bb:.. (000120000123 FA-1D:4)" for an array port.
func (d *differ) hbaName(w string) string {
	if h := d.hostOf[w]; h != "" {
		return w + " (" + h[strings.Index(h, "/")+1:] + ")"
	}
	if p, ok := d.portOf[w]; ok {
		return w + " (" + p[0] + ")"
	}
	return w
}

func (d *differ) wwpnRefs(w string) []string {
	refs := []string{"wwpn:" + w}
	if h := d.hostOf[w]; h != "" {
		refs = append(refs, "host:"+h)
	}
	if p := d.portOf[w]; p[1] != "" {
		refs = append(refs, p[1])
	}
	return refs
}

// sources reports sources that started or stopped reporting.
func (d *differ) sources(l *changeLog) {
	for _, s := range []struct{ what, q, ref string }{
		{"vCenter export", "SELECT name FROM {s}vcenters", ""},
		{"switch", "SELECT name FROM {s}switches", "switch:"},
		{"PowerMax array", "SELECT DISTINCT array FROM {s}pmax_volumes", "array:"},
		{"PowerFlex system", "SELECT DISTINCT source FROM {s}pflex_volumes", ""},
		{"OpenShift cluster", "SELECT name FROM {s}ocp_clusters", "ocp:"},
		{"UCS domain", "SELECT DISTINCT domain FROM {s}ucs_vhbas", ""},
	} {
		for _, added := range []bool{true, false} {
			for _, r := range d.diff(s.q, added) {
				act, det := "added", s.what+" "+r[0]+" is now reporting"
				if !added {
					act, det = "removed", s.what+" "+r[0]+" is no longer in the snapshot (not polled, or its last poll failed): its objects were not compared"
				}
				ref := ""
				if s.ref != "" {
					ref = s.ref + r[0]
				}
				l.add(ChangeSource, act, r[0], det, ref)
			}
		}
	}
}

func (d *differ) hosts(l *changeLog) {
	add, rem, chg := d.keyed(`SELECT c.name, h.name, COALESCE(h.cluster,'') FROM {s}hosts h JOIN {s}vcenters c ON c.id = h.vc_id
WHERE c.name IN (SELECT name FROM both_vc)`, 2)
	for _, r := range add {
		l.add(ChangeHost, "added", r[1], fmt.Sprintf("host %s added to cluster %s (%s)", r[1], orDash(r[2]), r[0]), "host:"+r[0]+"/"+r[1])
	}
	for _, r := range rem {
		l.add(ChangeHost, "removed", r[1], fmt.Sprintf("host %s removed from cluster %s (%s)", r[1], orDash(r[2]), r[0]), "host:"+r[0]+"/"+r[1])
	}
	for _, c := range chg {
		l.add(ChangeHost, "moved", c.key[1], fmt.Sprintf("host %s moved from cluster %s to %s (%s)", c.key[1], orDash(c.old[0]), orDash(c.new[0]), c.key[0]), "host:"+c.key[0]+"/"+c.key[1])
	}
}

func (d *differ) vms(l *changeLog) {
	add, rem, chg := d.keyed(`SELECT c.name, v.name, v.host_name, v.ds_name FROM {s}vms v JOIN {s}vcenters c ON c.id = v.vc_id
WHERE c.name IN (SELECT name FROM both_vc)`, 2)
	add, rem = d.crossVCMoves(l, add, rem)
	// Many VMs come and go: group adds and removals per vCenter.
	group := func(rows [][]string, action, verb string) {
		by := map[string][]string{}
		for _, r := range rows {
			by[r[0]] = append(by[r[0]], r[1])
		}
		for _, vc := range sortedKeys(by) {
			names := by[vc]
			refs := make([]string, 0, len(names))
			for _, n := range names {
				refs = append(refs, "vm:"+vc+"/"+n)
			}
			obj := names[0]
			if len(names) > 1 {
				obj = fmt.Sprintf("%d VMs", len(names))
			}
			l.add(ChangeVM, action, obj, fmt.Sprintf("%d VM%s %s in %s: %s", len(names), pluralS(len(names)), verb, vc, list(names)), refs...)
		}
	}
	group(add, "added", "added")
	group(rem, "removed", "removed")
	for _, c := range chg {
		vc, vm := c.key[0], c.key[1]
		refs := []string{"vm:" + vc + "/" + vm}
		if c.old[0] != c.new[0] {
			refs = append(refs, "host:"+vc+"/"+c.old[0], "host:"+vc+"/"+c.new[0])
			l.add(ChangeVM, "moved", vm, fmt.Sprintf("VM %s moved from host %s to %s (%s)", vm, orDash(c.old[0]), orDash(c.new[0]), vc), refs...)
		}
		if c.old[1] != c.new[1] {
			l.add(ChangeVM, "storage moved", vm, fmt.Sprintf("VM %s moved from datastore %s to %s (%s)", vm, orDash(c.old[1]), orDash(c.new[1]), vc),
				"vm:"+vc+"/"+vm, "ds:"+vc+"/"+c.old[1], "ds:"+vc+"/"+c.new[1])
		}
	}
	d.vmDisks(l)
}

// crossVCMoves pairs a VM that left one vCenter with a VM of the same name
// that appeared in another in the same build (a cross-vCenter vMotion): one
// "moved" row instead of a removal and an addition. Names that repeat (left
// or appeared in more than one vCenter) are not paired. Rows are vc, name,
// host, datastore; the unpaired ones are returned.
func (d *differ) crossVCMoves(l *changeLog, add, rem [][]string) ([][]string, [][]string) {
	count := func(rows [][]string) map[string]int {
		n := map[string]int{}
		for _, r := range rows {
			n[r[1]]++
		}
		return n
	}
	na, nr := count(add), count(rem)
	from := map[string][]string{}
	for _, r := range rem {
		if nr[r[1]] == 1 && na[r[1]] == 1 {
			from[r[1]] = r
		}
	}
	if len(from) == 0 {
		return add, rem
	}
	moved := map[string]bool{}
	var restAdd [][]string
	for _, r := range add {
		o, ok := from[r[1]]
		if !ok || o[0] == r[0] {
			restAdd = append(restAdd, r)
			continue
		}
		moved[r[1]] = true
		vm := r[1]
		l.add(ChangeVM, "moved", vm, fmt.Sprintf("VM %s moved from vCenter %s (host %s) to %s (host %s)", vm, o[0], orDash(o[2]), r[0], orDash(r[2])),
			"vm:"+o[0]+"/"+vm, "vm:"+r[0]+"/"+vm, "host:"+o[0]+"/"+o[2], "host:"+r[0]+"/"+r[2])
	}
	var restRem [][]string
	for _, r := range rem {
		if !moved[r[1]] {
			restRem = append(restRem, r)
		}
	}
	return restAdd, restRem
}

// vmDisks reports VMs whose other disks (not the home datastore) moved to,
// or now also use, another datastore: a storage vMotion of data disks.
func (d *differ) vmDisks(l *changeLog) {
	if !d.hasColumn("vm_datastores", "home") {
		return
	}
	q := `SELECT c.name, v.name, s.name FROM {s}vm_datastores x JOIN {s}vms v ON v.id = x.vm_id JOIN {s}vcenters c ON c.id = v.vc_id
JOIN {s}datastores s ON s.id = x.ds_id WHERE x.home = 0 AND (c.name, v.name) IN (SELECT vc, name FROM both_vm)`
	type moves struct{ gone, new []string }
	by := map[string]*moves{}
	for _, added := range []bool{true, false} {
		for _, r := range d.diff(q, added) {
			k := r[0] + "/" + r[1]
			m := by[k]
			if m == nil {
				m = &moves{}
				by[k] = m
			}
			if added {
				m.new = append(m.new, r[2])
			} else {
				m.gone = append(m.gone, r[2])
			}
		}
	}
	for _, k := range sortedKeys(by) {
		m := by[k]
		vc, vm, _ := strings.Cut(k, "/")
		refs := []string{"vm:" + k}
		for _, n := range append(append([]string(nil), m.gone...), m.new...) {
			refs = append(refs, "ds:"+vc+"/"+n)
		}
		var det, act string
		switch {
		case len(m.gone) > 0 && len(m.new) > 0:
			act, det = "disks moved", fmt.Sprintf("disks of VM %s moved from datastore %s to %s (%s)", vm, list(m.gone), list(m.new), vc)
		case len(m.new) > 0:
			act, det = "disk added", fmt.Sprintf("VM %s now also uses datastore %s (%s)", vm, list(m.new), vc)
		default:
			act, det = "disk removed", fmt.Sprintf("VM %s no longer uses datastore %s (%s)", vm, list(m.gone), vc)
		}
		l.add(ChangeVM, act, vm, det, refs...)
	}
}

func (d *differ) datastores(l *changeLog) {
	add, rem, chg := d.keyed(`SELECT c.name, s.name, COALESCE(s.naa,''), COALESCE(s.size_bytes,0) FROM {s}datastores s JOIN {s}vcenters c ON c.id = s.vc_id
WHERE c.name IN (SELECT name FROM both_vc)`, 2)
	for _, r := range add {
		l.add(ChangeDatastore, "added", r[1], fmt.Sprintf("datastore %s added in %s (%s, %s)", r[1], r[0], orDash(r[2]), bytesText(r[3])), "ds:"+r[0]+"/"+r[1], naaRef(r[2]))
	}
	for _, r := range rem {
		l.add(ChangeDatastore, "removed", r[1], fmt.Sprintf("datastore %s removed from %s (was %s)", r[1], r[0], orDash(r[2])), "ds:"+r[0]+"/"+r[1], naaRef(r[2]))
	}
	for _, c := range chg {
		ref := []string{"ds:" + c.key[0] + "/" + c.key[1], naaRef(c.new[0])}
		if c.old[0] != c.new[0] {
			l.add(ChangeDatastore, "LUN changed", c.key[1], fmt.Sprintf("datastore %s (%s) now on %s (was %s)", c.key[1], c.key[0], orDash(c.new[0]), orDash(c.old[0])), append(ref, naaRef(c.old[0]))...)
		}
		if c.old[1] != c.new[1] {
			act := "grown"
			if atoi64(c.new[1]) < atoi64(c.old[1]) {
				act = "shrunk"
			}
			l.add(ChangeDatastore, act, c.key[1], fmt.Sprintf("datastore %s (%s) %s from %s to %s", c.key[1], c.key[0], act, bytesText(c.old[1]), bytesText(c.new[1])), ref...)
		}
	}
}

// masking: a device became visible or invisible to hosts that are in both
// builds (a new host seeing its devices is the host's own change). Grouped per device.
func (d *differ) masking(l *changeLog) {
	q := `SELECT l.naa, c.name, h.name, COALESCE(h.cluster,'') FROM {s}host_luns x JOIN {s}luns l ON l.id = x.lun_id
JOIN {s}hosts h ON h.id = x.host_id JOIN {s}vcenters c ON c.id = h.vc_id
WHERE (c.name, h.name) IN (SELECT vc, name FROM ` + d.scopeOf("chg_host", "both_host") + `)`
	if !d.samePF {
		// A PowerFlex system that is new (or gone) in this build adds (or
		// drops) the SDCs' own devices from the host lists: compare only
		// devices both builds know.
		q += " AND l.naa IN (SELECT naa FROM main.luns) AND l.naa IN (SELECT naa FROM p.luns)"
	}
	for _, added := range []bool{true, false} {
		by := map[string][][]string{}
		for _, r := range d.diff(q, added) {
			by[r[0]] = append(by[r[0]], r)
		}
		for _, naa := range sortedKeys(by) {
			rows := by[naa]
			refs := []string{"lun:" + naa}
			var hosts []string
			clusters := map[string]bool{}
			vcs := map[string]bool{}
			for _, r := range rows {
				refs = append(refs, "host:"+r[1]+"/"+r[2])
				hosts = append(hosts, r[2])
				vcs[r[1]] = true
				if r[3] != "" {
					clusters[r[3]] = true
				}
			}
			act, verb := "presented", "now seen by"
			if !added {
				act, verb = "unpresented", "no longer seen by"
			}
			where := ""
			if len(clusters) > 0 {
				where = "cluster " + strings.Join(sortedKeys(clusters), ", ") + " in "
			}
			if len(vcs) == 1 {
				where = " (" + where + sortedKeys(vcs)[0] + ")"
			} else {
				where = " (" + where + fmt.Sprintf("%d vCenters", len(vcs)) + ")"
			}
			l.add(ChangeMasking, act, naa, fmt.Sprintf("LUN %s %s %d host%s%s: %s", naa, verb, len(hosts), pluralS(len(hosts)), where, list(hosts)), refs...)
		}
	}
}

func (d *differ) rdms(l *changeLog) {
	q := `SELECT c.name, v.name, l.naa FROM {s}vm_rdms r JOIN {s}vms v ON v.id = r.vm_id JOIN {s}vcenters c ON c.id = v.vc_id
JOIN {s}luns l ON l.id = r.lun_id WHERE (c.name, v.name) IN (SELECT vc, name FROM ` + d.scopeOf("chg_vm", "both_vm") + `)`
	for _, added := range []bool{true, false} {
		by := map[string][]string{}
		for _, r := range d.diff(q, added) {
			by[r[0]+"/"+r[1]] = append(by[r[0]+"/"+r[1]], r[2])
		}
		for _, vm := range sortedKeys(by) {
			naas := by[vm]
			refs := []string{"vm:" + vm}
			for _, n := range naas {
				refs = append(refs, "lun:"+n)
			}
			name := vm[strings.Index(vm, "/")+1:]
			act, verb := "added", "added to"
			if !added {
				act, verb = "removed", "removed from"
			}
			l.add(ChangeRDM, act, name, fmt.Sprintf("%d RDM%s %s VM %s (%s): %s", len(naas), pluralS(len(naas)), verb, name, vm[:strings.Index(vm, "/")], list(naas)), refs...)
		}
	}
}

func (d *differ) zones(l *changeLog) {
	zf := d.zoneFab
	members := func(s, fabric, vsan, zone string) []string {
		var out []string
		for _, r := range d.query(`SELECT m.wwpn FROM `+s+`zone_members m JOIN `+s+`zones z ON z.id = m.zone_id
WHERE `+zf+` = ? AND COALESCE(z.vsan,0) = ? AND z.name = ? ORDER BY m.wwpn`, fabric, atoi64(vsan), zone) {
			out = append(out, r[0])
		}
		return out
	}
	zq := `SELECT ` + zf + `, COALESCE(z.vsan,0), z.name FROM {s}zones z WHERE ` + zf + ` IN (SELECT fabric FROM both_zf)`
	newZones := map[string]bool{}
	for _, added := range []bool{true, false} {
		s, act, verb := "main.", "created", "created in"
		if !added {
			s, act, verb = "p.", "deleted", "deleted from"
		}
		for _, r := range d.diff(zq, added) {
			newZones[strings.Join(r, "\x00")] = true
			m := members(s, r[0], r[1], r[2])
			refs := fabricRefs(r[0])
			names := make([]string, 0, len(m))
			for _, w := range m {
				refs = append(refs, d.wwpnRefs(w)...)
				names = append(names, d.hbaName(w))
			}
			l.add(ChangeZone, act, r[2], fmt.Sprintf("zone %s %s fabric %s VSAN %s, %d member%s: %s", r[2], verb, r[0], r[1], len(m), pluralS(len(m)), list(names)), refs...)
		}
	}
	// Members added to or removed from zones in both builds.
	mq := `SELECT ` + zf + `, COALESCE(z.vsan,0), z.name, m.wwpn FROM {s}zone_members m JOIN {s}zones z ON z.id = m.zone_id
WHERE ` + zf + ` IN (SELECT fabric FROM both_zf)`
	for _, added := range []bool{true, false} {
		by := map[string][]string{}
		for _, r := range d.diff(mq, added) {
			k := strings.Join(r[:3], "\x00")
			if newZones[k] {
				continue
			}
			by[k] = append(by[k], r[3])
		}
		for _, k := range sortedKeys(by) {
			p := strings.Split(k, "\x00")
			refs := fabricRefs(p[0])
			var names []string
			for _, w := range by[k] {
				refs = append(refs, d.wwpnRefs(w)...)
				names = append(names, d.hbaName(w))
			}
			act, verb := "members added", "added to"
			if !added {
				act, verb = "members removed", "removed from"
			}
			l.add(ChangeZone, act, p[2], fmt.Sprintf("%s %s zone %s (fabric %s)", list(names), verb, p[2], p[0]), refs...)
		}
	}
}

func (d *differ) logins(l *changeLog) {
	q := `SELECT switch, port, wwpn FROM {s}fabric_logins WHERE switch IN (SELECT name FROM both_sw)`
	// A port spelled another way in the two builds ("fc01/01" before a release
	// that reads port names in the switch's own spelling, "san-port-channel1"
	// and "port-channel1") is the same port: a login that left under one
	// spelling and came back under the other is no change (not thousands of
	// logouts and logins once after an upgrade).
	key := func(r []string) string { return r[0] + "\x00" + r[2] + "\x00" + portNameKey(r[1]) }
	rows := map[bool][][]string{true: d.diff(q, true), false: d.diff(q, false)}
	in := map[bool]map[string]bool{true: {}, false: {}}
	for added, rs := range rows {
		for _, r := range rs {
			in[added][key(r)] = true
		}
	}
	for _, added := range []bool{true, false} {
		for _, r := range rows[added] {
			if in[!added][key(r)] {
				continue
			}
			act, verb := "logged in", "logged in to"
			if !added {
				act, verb = "logged out", "logged out of"
			}
			refs := append(d.wwpnRefs(r[2]), "switch:"+r[0], "port:"+r[0]+"/"+r[1])
			l.add(ChangeLogin, act, d.hbaName(r[2]), fmt.Sprintf("%s %s %s %s", d.hbaName(r[2]), verb, r[0], r[1]), refs...)
		}
	}
}

func (d *differ) ports(l *changeLog) {
	_, _, chg := d.keyed(`SELECT switch, port, COALESCE(state,''), COALESCE(speed,'') FROM {s}switch_ports WHERE switch IN (SELECT name FROM both_sw)`, 2)
	for _, c := range chg {
		sw, port := c.key[0], c.key[1]
		refs := []string{"switch:" + sw, "port:" + sw + "/" + port}
		for _, s := range []string{"main.", "p."} {
			for _, r := range d.query("SELECT wwpn FROM "+s+"fabric_logins WHERE switch = ? AND port = ?", sw, port) {
				refs = append(refs, d.wwpnRefs(r[0])...)
			}
		}
		var what []string
		act := "changed"
		if c.old[0] != c.new[0] {
			what = append(what, fmt.Sprintf("state %s → %s", orDash(c.old[0]), orDash(c.new[0])))
			act = strings.ToLower(c.new[0])
			if act == "" {
				act = "changed"
			}
		}
		if c.old[1] != c.new[1] {
			what = append(what, fmt.Sprintf("speed %s → %s", orDash(c.old[1]), orDash(c.new[1])))
			if len(what) == 1 {
				act = "speed changed"
			}
		}
		l.add(ChangePort, act, sw+" "+port, fmt.Sprintf("%s %s: %s", sw, port, strings.Join(what, ", ")), refs...)
	}
}

func (d *differ) storageGroups(l *changeLog) {
	q := `SELECT v.array, s.sg, v.dev_id, COALESCE(v.naa,'') FROM {s}pmax_vol_sgs s JOIN {s}pmax_volumes v ON v.id = s.volume
WHERE ` + map[bool]string{true: "(v.array, v.dev_id) IN (SELECT array, dev_id FROM chg_vol)", false: "v.array IN (SELECT array FROM both_arr)"}[d.sigs]
	for _, added := range []bool{true, false} {
		by := map[string][][]string{}
		for _, r := range d.diff(q, added) {
			by[r[0]+"/"+r[1]] = append(by[r[0]+"/"+r[1]], r)
		}
		for _, k := range sortedKeys(by) {
			rows := by[k]
			refs := []string{"sg:" + k, "array:" + rows[0][0]}
			var devs []string
			for _, r := range rows {
				devs = append(devs, r[2])
				refs = append(refs, naaRef(r[3]))
			}
			act, verb := "LUNs added", "added to"
			if !added {
				act, verb = "LUNs removed", "removed from"
			}
			l.add(ChangeSG, act, rows[0][0]+" "+rows[0][1], fmt.Sprintf("%d LUN%s %s storage group %s on %s: %s", len(devs), pluralS(len(devs)), verb, rows[0][1], rows[0][0], list(devs)), refs...)
		}
	}
}

func (d *differ) devices(l *changeLog) {
	add, rem, chg := d.keyed(`SELECT array, dev_id, COALESCE(naa,''), COALESCE(size_bytes,0) FROM {s}pmax_volumes WHERE array IN (SELECT array FROM both_arr)`, 2)
	byArr := map[string][]string{}
	for _, r := range add {
		byArr[r[0]] = append(byArr[r[0]], r[1])
	}
	for _, a := range sortedKeys(byArr) {
		l.add(ChangeDevice, "created", a, fmt.Sprintf("%d LUN%s created on %s: %s", len(byArr[a]), pluralS(len(byArr[a])), a, list(byArr[a])), "array:"+a)
	}
	for _, r := range rem {
		l.add(ChangeDevice, "deleted", r[0]+" "+r[1], fmt.Sprintf("LUN %s deleted on %s (%s, %s)", r[1], r[0], orDash(r[2]), bytesText(r[3])), "array:"+r[0], naaRef(r[2]))
	}
	for _, c := range chg {
		if c.old[1] == c.new[1] {
			continue
		}
		act := "expanded"
		if atoi64(c.new[1]) < atoi64(c.old[1]) {
			act = "shrunk"
		}
		l.add(ChangeDevice, act, c.key[0]+" "+c.key[1], fmt.Sprintf("LUN %s on %s %s from %s to %s", c.key[1], c.key[0], act, bytesText(c.old[1]), bytesText(c.new[1])), "array:"+c.key[0], naaRef(c.new[0]))
	}
}

func (d *differ) powerflex(l *changeLog) {
	q := `SELECT v.system, v.name, m.sdc FROM {s}pflex_maps m JOIN {s}pflex_volumes v ON v.id = m.volume WHERE v.source IN (SELECT source FROM both_pf)`
	lunOf := map[string]string{}
	for _, s := range []string{"p.", "main."} {
		for _, r := range d.query("SELECT v.system || '/' || v.name, l.naa FROM " + s + "pflex_volumes v JOIN " + s + "luns l ON l.id = v.lun_id") {
			lunOf[r[0]] = r[1]
		}
	}
	for _, added := range []bool{true, false} {
		by := map[string][]string{}
		for _, r := range d.diff(q, added) {
			by[r[0]+"/"+r[1]] = append(by[r[0]+"/"+r[1]], r[2])
		}
		for _, k := range sortedKeys(by) {
			act, verb := "mapped", "mapped to"
			if !added {
				act, verb = "unmapped", "unmapped from"
			}
			l.add(ChangePowerFlex, act, k, fmt.Sprintf("volume %s %s %d SDC%s: %s", k, verb, len(by[k]), pluralS(len(by[k])), list(by[k])), "pflex:"+k, naaRef(lunOf[k]))
		}
	}
	_, _, chg := d.keyed(`SELECT system, name, COALESCE(size_bytes,0) FROM {s}pflex_volumes WHERE source IN (SELECT source FROM both_pf)`, 2)
	for _, c := range chg {
		k := c.key[0] + "/" + c.key[1]
		l.add(ChangePowerFlex, "expanded", k, fmt.Sprintf("volume %s resized from %s to %s", k, bytesText(c.old[0]), bytesText(c.new[0])), "pflex:"+k, naaRef(lunOf[k]))
	}
}

func (d *differ) openshift(l *changeLog) {
	q := `SELECT cluster, name, COALESCE(claim,'') FROM {s}ocp_pvs WHERE cluster IN (SELECT name FROM both_ocp)`
	for _, added := range []bool{true, false} {
		by := map[string][]string{}
		for _, r := range d.diff(q, added) {
			n := r[2]
			if n == "" {
				n = r[1]
			}
			by[r[0]] = append(by[r[0]], n)
		}
		for _, c := range sortedKeys(by) {
			act := "PVs created"
			if !added {
				act = "PVs deleted"
			}
			l.add(ChangeOpenShift, act, c, fmt.Sprintf("%d PV%s %s on %s: %s", len(by[c]), pluralS(len(by[c])), strings.TrimPrefix(act, "PVs "), c, list(by[c])), "ocp:"+c)
		}
	}
}

func (d *differ) ucs(l *changeLog) {
	_, _, chg := d.keyed(`SELECT wwpn, domain, fi, COALESCE(profile,'') FROM {s}ucs_vhbas WHERE domain IN (SELECT domain FROM both_ucs)`, 1)
	for _, c := range chg {
		w := c.key[0]
		l.add(ChangeUCS, "vHBA moved", d.hbaName(w), fmt.Sprintf("vHBA %s moved from %s FI %s (%s) to %s FI %s (%s)", d.hbaName(w), c.old[0], c.old[1], orDash(c.old[2]), c.new[0], c.new[1], orDash(c.new[2])),
			append(d.wwpnRefs(w), "fi:"+c.new[0]+"/"+c.new[1], "fi:"+c.old[0]+"/"+c.old[1])...)
	}
	_, _, up := d.keyed(`SELECT domain, fi, port, COALESCE(state,'') FROM {s}ucs_uplinks WHERE domain IN (SELECT domain FROM both_ucs)`, 3)
	for _, c := range up {
		l.add(ChangeUCS, "uplink "+strings.ToLower(orDash(c.new[0])), c.key[0]+" "+c.key[1]+" "+c.key[2],
			fmt.Sprintf("FC uplink %s on %s FI %s: %s → %s", c.key[2], c.key[0], c.key[1], orDash(c.old[0]), orDash(c.new[0])), "fi:"+c.key[0]+"/"+c.key[1])
	}
}

// problems reports problems (the issues table) that appeared or cleared on
// objects present in both builds. Many of one kind at once are one row.
func (d *differ) problems(l *changeLog) {
	q := `SELECT kind, COALESCE(vc,''), object, detail FROM {s}issues WHERE ` + d.problemScope()
	for _, added := range []bool{true, false} {
		by := map[string][][]string{}
		for _, r := range d.diff(q, added) {
			by[r[0]] = append(by[r[0]], r)
		}
		act := "appeared"
		if !added {
			act = "cleared"
		}
		for _, kind := range sortedKeys(by) {
			rows := by[kind]
			// SANset's own knowledge (a switch unread): in the history, on no path.
			knowledge := slices.Contains(KnowledgeProblems, kind)
			if len(rows) > 8 {
				detail, refs := problemGroup(kind, act, rows)
				if knowledge {
					refs = nil
				}
				l.add(ChangeProblem, act, issueLabel(kind), detail, refs...)
				continue
			}
			for _, r := range rows {
				obj := r[2]
				if r[1] != "" {
					obj += " in " + r[1]
				}
				ref := issueRef(r[0], r[1], r[2])
				if knowledge {
					ref = ""
				}
				l.add(ChangeProblem, act, r[2], fmt.Sprintf("%s (%s): %s", issueLabel(kind), obj, r[3]), ref)
			}
		}
	}
}

// KnowledgeProblems are problem kinds about what SANset could read, not
// about the estate: they appear and clear with a source (a switch read at
// startup), so they are never a change on an object's path.
var KnowledgeProblems = []string{"hba_login_unknown"}

// Problem kinds that the switches decide (logins, zones), and the ones the
// LUN lists of every vCenter decide (vc is "" on those).
var (
	fabricProblems    = []string{"hba_not_logged_in", "hba_not_zoned", "single_fabric", "zone_member_unresolved"}
	vcLUNProblems     = []string{"lun_conflict", "rdm_no_hosts", "powerflex_unmapped_in_use"}
	powerflexProblems = []string{"powerflex_volume_unmapped", "powerflex_unmapped_in_use"}
)

// problemScope is the WHERE clause that keeps the problems both builds could
// judge: those of a vCenter or OpenShift cluster in both, and no kind whose
// source set changed (a switch, vCenter or PowerFlex system missing from one
// build, or new). An unread vCenter is always compared: it is the problem.
func (d *differ) problemScope() string {
	var skip []string
	if !d.sameSW {
		skip = append(skip, fabricProblems...)
	}
	if !d.sameVC {
		skip = append(skip, vcLUNProblems...)
	}
	if !d.samePF {
		skip = append(skip, powerflexProblems...)
	}
	w := `(kind = 'vcenter_unread' OR COALESCE(vc,'') = ''
  OR (kind = 'pv_unbound' AND vc IN (SELECT name FROM both_ocp))
  OR (kind <> 'pv_unbound' AND vc IN (SELECT name FROM both_vc)))`
	if len(skip) > 0 {
		w += " AND kind NOT IN ('" + strings.Join(skip, "','") + "')"
	}
	return w
}

// issueUnits names what one issue row counts and what object it sits on, for
// kinds where one object can carry several rows (one per HBA, path or datastore).
var issueUnits = map[string][2]string{
	"hba_not_logged_in": {"HBA", "host"}, "hba_not_zoned": {"HBA", "host"},
	"path_host_blind": {"path", "VM"}, "vm_unknown_datastore": {"missing datastore", "VM"},
}

// problemGroup words one grouped problem row (rows are kind, vc, object,
// detail). Objects are listed once each even when they carry several rows,
// and the count says what is counted: "4,651 HBAs on 2,330 hosts cleared".
func problemGroup(kind, act string, rows [][]string) (string, []string) {
	seen := map[string]bool{}
	shown := map[string]bool{}
	var names, refs []string
	for _, r := range rows {
		k := r[1] + "\x00" + r[2]
		if seen[k] {
			continue
		}
		seen[k] = true
		if ref := issueRef(r[0], r[1], r[2]); ref != "" {
			refs = append(refs, ref)
		}
		if !shown[r[2]] {
			shown[r[2]] = true
			names = append(names, r[2])
		}
	}
	n, objs := len(rows), len(seen)
	count := commas(n)
	if objs < n {
		u, ok := issueUnits[kind]
		if !ok {
			u = [2]string{"problem", "object"}
		}
		count = fmt.Sprintf("%s %s%s on %s %s%s", commas(n), u[0], pluralS(n), commas(objs), u[1], pluralS(objs))
	}
	return fmt.Sprintf("%s: %s %s: %s", issueLabel(kind), count, act, list(names)), refs
}

func commas(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// issueLabels name the problem kinds (as the UI's issueText does).
var issueLabels = map[string]string{
	"path_host_blind": "VM path where the host does not see the LUN", "lun_conflict": "LUN that is both a datastore and an RDM",
	"rdm_no_hosts": "Stale RDM", "vm_unknown_host": "VM whose host is missing from the export",
	"vm_unknown_datastore": "VM whose datastore is missing from the export", "datastore_without_naa": "Datastore with no LUN",
	"hba_not_logged_in": "HBA not logged in", "hba_not_zoned": "HBA in no active zone",
	"zone_member_unresolved": "Zone member without a pWWN", "powerflex_volume_unmapped": "PowerFlex volume mapped to no SDC",
	"powerflex_unmapped_in_use": "PowerFlex volume ESXi uses, mapped to no SDC",
	"pv_unbound":                "Released PV still holding a LUN", "single_fabric": "VM on one fabric only",
	"hba_login_unknown": "HBA login not known (switch unread)",
}

func issueLabel(kind string) string {
	if l, ok := issueLabels[kind]; ok {
		return l
	}
	return kind
}

// issueRef names the object an issue is about.
func issueRef(kind, vc, object string) string {
	switch {
	case kind == "lun_conflict" || kind == "rdm_no_hosts" || kind == "powerflex_unmapped_in_use":
		return "lun:" + object
	case strings.HasPrefix(kind, "hba_"):
		return "host:" + vc + "/" + object
	case vc != "" && (strings.HasPrefix(kind, "vm_") || kind == "single_fabric" || kind == "path_host_blind"):
		return "vm:" + vc + "/" + object
	case kind == "pv_unbound":
		return "ocp:" + vc
	}
	return ""
}

func naaRef(naa string) string {
	if naa == "" {
		return ""
	}
	return "lun:" + naa
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// list joins names for a detail line, at most changeMaxNames of them.
func list(names []string) string {
	s := append([]string(nil), names...)
	sort.Strings(s)
	if len(s) > changeMaxNames {
		return strings.Join(s[:changeMaxNames], ", ") + fmt.Sprintf(" and %d more", len(s)-changeMaxNames)
	}
	return strings.Join(s, ", ")
}

func atoi64(s string) int64 {
	var n int64
	fmt.Sscan(s, &n)
	return n
}

func bytesText(s string) string {
	b := float64(atoi64(s))
	switch {
	case b <= 0:
		return "size not known"
	case b >= 1<<40:
		return fmt.Sprintf("%.1f TB", b/(1<<40))
	case b >= 1<<30:
		return fmt.Sprintf("%.0f GB", b/(1<<30))
	default:
		return fmt.Sprintf("%.0f MiB", b/(1<<20))
	}
}

// siteFabSQL is the SQL for a fabric's name: "site/A" when the row has a
// site, else the letter (fabricDom). p is the table alias with its dot.
func siteFabSQL(p string) string {
	return "CASE " + p + "site WHEN '' THEN " + p + "fabric ELSE " + p + "site || '/' || " + p + "fabric END"
}

// fabricRefs are the change refs of a fabric: "fabric:maof/A" and the
// letter alone ("fabric:A"), so a filter on either finds it.
func fabricRefs(f string) []string {
	refs := []string{"fabric:" + f}
	if _, letter, ok := strings.Cut(f, "/"); ok {
		refs = append(refs, "fabric:"+letter)
	}
	return refs
}
