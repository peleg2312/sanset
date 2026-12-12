package topology

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"
)

// Change is one recorded change. It happened between Since and At (the two builds).
type Change struct {
	ID                                      int64
	At, Since, Kind, Action, Object, Detail string
	Refs                                    []string
	// Gone are the refs (LUNs) no longer in the map: an unpresented or
	// deleted LUN has no page any more, so the UI names it without a link.
	Gone []string `json:",omitempty"`
}

// ChangeQuery filters the history. Empty fields match everything.
type ChangeQuery struct {
	Refs  []string // any of these objects is touched ("vm:vc/name", see changesSchema)
	Kinds []string
	From  string // RFC 3339, at or after
	To    string // RFC 3339, at or before
	Q     string // text in the object or detail
	// PathOnly: changes to the objects themselves, for "what changed on its
	// path": not SANset's own knowledge clearing or appearing (an HBA login
	// not known while a switch is unread, cleared once it is read at
	// startup), which touches every host but changes nothing on any path.
	PathOnly bool
}

// ChangePage is one page of history, newest first.
type ChangePage struct {
	Rows  []Change
	Total int
	// Kinds counts every matching change per kind, ignoring the Kinds filter, for filter chips.
	Kinds map[string]int
	// From is the start of recorded history (the first build, or the keep window).
	From string
}

func (q ChangeQuery) where(withKinds bool) (string, []any) {
	var conds []string
	var args []any
	if len(q.Refs) > 0 {
		conds = append(conds, "c.id IN (SELECT change_id FROM change_refs WHERE ref IN ("+marks(len(q.Refs))+"))")
		for _, r := range q.Refs {
			args = append(args, r)
		}
	}
	if withKinds && len(q.Kinds) > 0 {
		conds = append(conds, "c.kind IN ("+marks(len(q.Kinds))+")")
		for _, k := range q.Kinds {
			args = append(args, k)
		}
	}
	if q.From != "" {
		conds = append(conds, "c.at >= ?")
		args = append(args, q.From)
	}
	if q.To != "" {
		conds = append(conds, "c.at <= ?")
		args = append(args, q.To)
	}
	if q.PathOnly {
		var ns []string
		for _, k := range KnowledgeProblems {
			for _, l := range []string{k, issueLabel(k)} {
				ns = append(ns, "c.object = ? OR c.detail LIKE ? ESCAPE '\\'")
				args = append(args, l, likeEscape(l)+" (%")
			}
		}
		conds = append(conds, "NOT (c.kind = '"+ChangeProblem+"' AND ("+strings.Join(ns, " OR ")+"))")
	}
	if t := strings.TrimSpace(q.Q); t != "" {
		conds = append(conds, "(c.object LIKE ? ESCAPE '\\' OR c.detail LIKE ? ESCAPE '\\')")
		like := "%" + likeEscape(t) + "%"
		args = append(args, like, like)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func marks(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// Changes returns one page of the change history, newest first.
func (s *Snapshot) Changes(ctx context.Context, q ChangeQuery, p Page) (*ChangePage, error) {
	out := &ChangePage{Kinds: map[string]int{}}
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key='changes_from'").Scan(&out.From)
	// Imported rows (config backups, EMS, events) can be older than the first
	// build: history starts at the earlier of the two.
	var first sql.NullString
	_ = s.db.QueryRowContext(ctx, "SELECT MIN(at) FROM changes").Scan(&first)
	out.From = earlierRFC3339(out.From, first.String)
	w, args := q.where(true)
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM changes c"+w, args...).Scan(&out.Total); err != nil {
		return nil, err
	}
	wk, kargs := q.where(false)
	rows, err := s.db.QueryContext(ctx, "SELECT c.kind, count(*) FROM changes c"+wk+" GROUP BY c.kind", kargs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return nil, err
		}
		out.Kinds[k] = n
	}
	rows.Close()
	limit, offset := p.Limit, p.Offset
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err = s.db.QueryContext(ctx, "SELECT c.id, c.at, c.since, c.kind, c.action, c.object, c.detail FROM changes c"+w+
		" ORDER BY c.at DESC, c.id DESC LIMIT ? OFFSET ?", append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	idx := map[int64]int{}
	for rows.Next() {
		var c Change
		if err := rows.Scan(&c.ID, &c.At, &c.Since, &c.Kind, &c.Action, &c.Object, &c.Detail); err != nil {
			return nil, err
		}
		idx[c.ID] = len(out.Rows)
		out.Rows = append(out.Rows, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out.Rows) == 0 {
		return out, nil
	}
	// Refs: at most maxChangeRefs per change on a page; grouped changes can
	// touch thousands (one for every ESXi host). Each change reads its first
	// refs straight from change_refs_change (change_id, ref) with a LIMIT, so
	// a page costs the refs it shows, not every ref of its changes (a window
	// over all of them was ~2.5 ms per page with one 2,540-host change, and
	// grows with every big change in the 30 days kept).
	for start := 0; start < len(out.Rows); start += refChunk {
		chunk := out.Rows[start:min(start+refChunk, len(out.Rows))]
		parts := make([]string, len(chunk))
		args := make([]any, 0, len(chunk))
		for i, c := range chunk {
			parts[i] = "SELECT * FROM (SELECT change_id, ref FROM change_refs WHERE change_id = ? ORDER BY ref LIMIT " + strconv.Itoa(maxChangeRefs) + ")"
			args = append(args, c.ID)
		}
		rr, err := s.db.QueryContext(ctx, strings.Join(parts, " UNION ALL "), args...)
		if err != nil {
			return nil, err
		}
		for rr.Next() {
			var id int64
			var ref string
			if err := rr.Scan(&id, &ref); err != nil {
				rr.Close()
				return nil, err
			}
			i := idx[id]
			out.Rows[i].Refs = append(out.Rows[i].Refs, ref)
		}
		err = rr.Err()
		rr.Close()
		if err != nil {
			return nil, err
		}
	}
	if err := s.markGone(ctx, out.Rows); err != nil {
		return nil, err
	}
	return out, nil
}

// markGone sets Gone on each change: its LUN refs that the map no longer has.
func (s *Snapshot) markGone(ctx context.Context, rows []Change) error {
	var naas []any
	seen := map[string]bool{}
	for _, c := range rows {
		for _, r := range c.Refs {
			if n, ok := strings.CutPrefix(r, "lun:"); ok && !seen[n] {
				seen[n] = true
				naas = append(naas, n)
			}
		}
	}
	have := map[string]bool{}
	for start := 0; start < len(naas); start += 400 {
		chunk := naas[start:min(start+400, len(naas))]
		rr, err := s.db.QueryContext(ctx, "SELECT naa FROM luns WHERE naa IN ("+marks(len(chunk))+")", chunk...)
		if err != nil {
			return err
		}
		for rr.Next() {
			var n string
			if err := rr.Scan(&n); err != nil {
				rr.Close()
				return err
			}
			have[n] = true
		}
		err = rr.Err()
		rr.Close()
		if err != nil {
			return err
		}
	}
	for i := range rows {
		for _, r := range rows[i].Refs {
			if n, ok := strings.CutPrefix(r, "lun:"); ok && !have[n] {
				rows[i].Gone = append(rows[i].Gone, r)
			}
		}
	}
	return nil
}

// maxChangeRefs is how many refs a change carries on a page; refChunk is how
// many changes one refs query reads (under SQLite's 500-term compound limit).
const (
	maxChangeRefs = 50
	refChunk      = 100
)

// RelatedRefs returns the objects on the storage path of one object, so its
// page can show every change that could have touched it. kind is vm, host,
// lun or switch; key is "vc/name", the NAA or the switch name.
//
// The relation is kept to direct refs, so a page does not list changes that
// only share a switch, a fabric or an array with it. A VM's path: itself, its
// host, its datastore and LUNs, its host's HBAs (WWPNs), the switch ports those
// HBAs and the array ports zoned to them log in to, and the storage groups and
// PowerFlex volumes behind its LUNs. Not the switches, fabrics, FIs or arrays
// as a whole, and not the other WWPNs zoned to the same array ports (a zone or
// a login of another host there is not a change to this VM).
// A host's relation is the same from the host down; a LUN's is the LUN, the
// hosts that see it, its datastores and its storage groups or volume.
func (s *Snapshot) RelatedRefs(ctx context.Context, kind, key string) ([]string, error) {
	set := map[string]bool{kind + ":" + key: true}
	add := func(prefix, q string, args ...any) error {
		rows, err := s.db.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v sql.NullString
			if err := rows.Scan(&v); err != nil {
				return err
			}
			if v.Valid && v.String != "" {
				set[prefix+v.String] = true
			}
		}
		return rows.Err()
	}
	vc, name, _ := strings.Cut(key, "/")
	var steps []struct {
		prefix, q string
		args      []any
	}
	step := func(prefix, q string, args ...any) {
		steps = append(steps, struct {
			prefix, q string
			args      []any
		}{prefix, q, args})
	}
	// Devices first, then HBAs, then the fabric and the arrays behind them.
	switch kind {
	case "vm":
		vmID := `(SELECT v.id FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE c.name = ? AND v.name = ?)`
		step("host:", `SELECT c.name || '/' || v.host_name FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE c.name = ? AND v.name = ? AND v.host_name <> ''`, vc, name)
		step("ds:", `SELECT c.name || '/' || v.ds_name FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE c.name = ? AND v.name = ? AND v.ds_name <> ''`, vc, name)
		step("lun:", `SELECT DISTINCT l.naa FROM vm_paths p JOIN luns l ON l.id = p.lun_id WHERE p.vm_id = `+vmID+
			` UNION SELECT l.naa FROM vm_rdms r JOIN luns l ON l.id = r.lun_id WHERE r.vm_id = `+vmID, vc, name, vc, name)
		step("wwpn:", `SELECT DISTINCT b.wwpn FROM hbas b JOIN vms v ON v.host_id = b.host_id JOIN vcenters c ON c.id = v.vc_id WHERE c.name = ? AND v.name = ?`, vc, name)
	case "host":
		step("lun:", `SELECT l.naa FROM host_luns x JOIN luns l ON l.id = x.lun_id JOIN hosts h ON h.id = x.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE c.name = ? AND h.name = ? AND l.id IN (SELECT lun_id FROM vm_paths WHERE host_id = h.id)`, vc, name)
		step("wwpn:", `SELECT b.wwpn FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ?`, vc, name)
	case "lun":
		step("host:", `SELECT c.name || '/' || h.name FROM host_luns x JOIN luns l ON l.id = x.lun_id JOIN hosts h ON h.id = x.host_id JOIN vcenters c ON c.id = h.vc_id WHERE l.naa = ?`, key)
		step("ds:", `SELECT c.name || '/' || d.name FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id JOIN vcenters c ON c.id = d.vc_id WHERE dd.naa = ?`, key)
	case "switch":
		step("port:", `SELECT switch || '/' || port FROM switch_ports WHERE switch = ?`, key)
	default:
		return []string{kind + ":" + key}, nil
	}
	if kind != "switch" {
		// Array side of the devices.
		lunSet := func() []any {
			var out []any
			for r := range set {
				if strings.HasPrefix(r, "lun:") {
					out = append(out, strings.TrimPrefix(r, "lun:"))
				}
			}
			return out
		}
		for _, st := range steps {
			if err := add(st.prefix, st.q, st.args...); err != nil {
				return nil, err
			}
		}
		steps = nil
		if kind == "lun" {
			set["lun:"+key] = true
		}
		if naas := lunSet(); len(naas) > 0 && len(naas) <= 2000 {
			in := marks(len(naas))
			step("sg:", `SELECT v.array || '/' || s.sg FROM pmax_volumes v JOIN pmax_vol_sgs s ON s.volume = v.id WHERE v.naa IN (`+in+`)`, naas...)
			step("pflex:", `SELECT v.system || '/' || v.name FROM pflex_volumes v JOIN luns l ON l.id = v.lun_id WHERE l.naa IN (`+in+`)`, naas...)
		}
		if kind == "vm" || kind == "host" {
			var wwpns []any
			for r := range set {
				if strings.HasPrefix(r, "wwpn:") {
					wwpns = append(wwpns, strings.TrimPrefix(r, "wwpn:"))
				}
			}
			if len(wwpns) > 0 {
				in := marks(len(wwpns))
				// The switch ports of the host's HBAs, and of the array ports
				// zoned to them (their link state and logins), not the array
				// ports' WWPNs: other hosts' zones and logins name those too.
				step("port:", `SELECT DISTINCT switch || '/' || port FROM fabric_logins WHERE wwpn IN (`+in+`)`, wwpns...)
				zoned := `SELECT DISTINCT m2.wwpn FROM zone_members m JOIN zone_members m2 ON m2.zone_id = m.zone_id WHERE m.wwpn IN (` + in + `) AND m2.wwpn NOT IN (SELECT wwpn FROM initiators)`
				step("port:", `SELECT DISTINCT switch || '/' || port FROM fabric_logins WHERE wwpn IN (`+zoned+`)`, wwpns...)
			}
		}
	}
	for _, st := range steps {
		if err := add(st.prefix, st.q, st.args...); err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(set))
	for r := range set {
		out = append(out, r)
	}
	return out, nil
}

// earlierRFC3339 is the earlier of two RFC 3339 times; an empty or
// unreadable one is skipped.
func earlierRFC3339(a, b string) string {
	ta, ea := time.Parse(time.RFC3339Nano, a)
	tb, eb := time.Parse(time.RFC3339Nano, b)
	switch {
	case ea != nil:
		if eb != nil {
			return a
		}
		return b
	case eb != nil:
		return a
	case tb.Before(ta):
		return b
	}
	return a
}
