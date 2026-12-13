package api

// The inventory overlay of a simulated game (gameday.Scenario Inv and
// Changes): the practice view reads the live snapshot through temporary
// views (topology.OpenShadowed) that remove a zone member, mark an HBA's
// paths dead, change a device's path policy or queue depth, take a
// port-channel member, a LIF or an SDS down, add an SDS, or add rows to the
// change history. The snapshot file is never written and nobody else sees
// the views: they live on the practice view's own connections.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/topology"
)

// gameSnaps opens the game's view of the live snapshot: a Snapshots of its
// own holding the shadowed snapshot. The caller closes it with closeGameSnaps.
func (s *Server) gameSnaps(g GameRun, sc gameday.Scenario) (*Snapshots, error) {
	c := s.Snaps.cur.Load()
	if c == nil {
		return nil, s.Snaps.noSnapshot()
	}
	if c.path == "" {
		return nil, errors.New("the snapshot has no file")
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	b := &invBuild{ctx: ctx, t: ref.Snap, tables: map[string]*shadow{}}
	for _, r := range gameday.FillInv(sc.Inv, g.Vars) {
		if err := b.rule(r); err != nil {
			return nil, fmt.Errorf("%s: %w", r.Kind, err)
		}
	}
	if err := b.changes(gameday.FillChanges(sc.Changes, g.Vars), g.Start.Add(-gameday.SimLead)); err != nil {
		return nil, fmt.Errorf("changes: %w", err)
	}
	if err := b.mpFlush(); err != nil {
		return nil, err
	}
	views := map[string]string{}
	for t, sh := range b.tables {
		if v := sh.view(t); v != "" {
			views[t] = v
		}
	}
	snap, err := topology.OpenShadowed(c.path, views)
	if err != nil {
		return nil, err
	}
	out := &Snapshots{Dir: s.Snaps.Dir}
	n := &current{snap: snap, sha: c.sha + "+game-" + g.ID, path: c.path, at: c.at}
	out.open = map[*topology.Snapshot]*current{snap: n}
	out.cur.Store(n)
	return out, nil
}

// baseSHA: the live snapshot a game's view was built over ("" when none).
func gameSnapsBase(p *Snapshots) string {
	if p == nil {
		return ""
	}
	c := p.cur.Load()
	if c == nil {
		return ""
	}
	sha, _, _ := strings.Cut(c.sha, "+game-")
	return sha
}

// closeGameSnaps closes a game's view once the requests still reading it
// are done (a few minutes: a page's reads are long over by then).
func closeGameSnaps(p *Snapshots) {
	if p == nil {
		return
	}
	c := p.cur.Load()
	if c == nil {
		return
	}
	time.AfterFunc(3*time.Minute, func() { c.snap.Close() })
}

// shadow is what a game changes in one table: column values set where a
// condition holds, rows dropped, rows added.
type shadow struct {
	cols []string
	set  map[string]string // column -> SQL expression over the real row
	drop []string          // conditions of rows to leave out
	add  [][]any           // rows to add, in cols order
}

func (sh *shadow) setWhere(cond, col, expr string) {
	if !slices.Contains(sh.cols, col) {
		return
	}
	prev := cmp.Or(sh.set[col], quoteIdent(col))
	sh.set[col] = "CASE WHEN " + cond + " THEN " + expr + " ELSE " + prev + " END"
}

// view is the SELECT standing in for table t ("" when nothing changes).
func (sh *shadow) view(t string) string {
	if len(sh.set) == 0 && len(sh.drop) == 0 && len(sh.add) == 0 {
		return ""
	}
	sel := make([]string, len(sh.cols))
	for i, c := range sh.cols {
		if e, ok := sh.set[c]; ok {
			sel[i] = e + " AS " + quoteIdent(c)
		} else {
			sel[i] = quoteIdent(c)
		}
	}
	q := "SELECT " + strings.Join(sel, ", ") + " FROM main." + t
	if len(sh.drop) > 0 {
		q += " WHERE NOT ((" + strings.Join(sh.drop, ") OR (") + "))"
	}
	if len(sh.add) > 0 {
		rows := make([]string, len(sh.add))
		for i, r := range sh.add {
			vals := make([]string, len(r))
			for j, v := range r {
				vals[j] = lit(v)
			}
			rows[i] = "(" + strings.Join(vals, ", ") + ")"
		}
		q += " UNION ALL VALUES " + strings.Join(rows, ", ")
	}
	return q
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// lit is v as an SQL literal.
func lit(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case []byte:
		return lit(string(x))
	case bool:
		if x {
			return "1"
		}
		return "0"
	}
	return lit(fmt.Sprint(v))
}

func litList[T any](vs []T) string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = lit(v)
	}
	return "(" + strings.Join(out, ", ") + ")"
}

// invBuild turns a game's inventory rules into table shadows.
type invBuild struct {
	ctx    context.Context
	t      *topology.Snapshot
	tables map[string]*shadow
	// mp: per host, per LUN, the multipathing edits in order (applied in mpFlush).
	mp      map[int64]map[int64][]mpEdit
	nextNeg int64
}

// mpEdit changes one LUN's multipath profile on one host.
type mpEdit struct {
	set  func(p *mpProfile)
	dead map[int64]bool // idx of esx_its whose paths are now dead
	// kill: some of the LUN's paths die (dead holds which, when the
	// snapshot has the ESXi path detail; else one HBA's share).
	kill bool
}

type mpProfile struct {
	psp, rrIOPS, qdepth any
}

func (b *invBuild) table(t string) (*shadow, error) {
	if sh := b.tables[t]; sh != nil {
		return sh, nil
	}
	cols, err := b.t.TableColumns(b.ctx, t)
	if err != nil {
		return nil, err
	}
	if len(cols) == 0 {
		return nil, fmt.Errorf("the snapshot has no table %s", t)
	}
	sh := &shadow{cols: cols, set: map[string]string{}}
	b.tables[t] = sh
	return sh, nil
}

func (b *invBuild) rows(q string, args ...any) ([]map[string]any, error) {
	return b.t.Rows(b.ctx, q, args...)
}

func need(a map[string]string, keys ...string) error {
	for _, k := range keys {
		if a[k] == "" {
			return fmt.Errorf("needs %s", k)
		}
	}
	return nil
}

func (b *invBuild) rule(r gameday.InvRule) error {
	a := r.Args
	switch r.Kind {
	case gameday.InvZoneMemberRemoved:
		if err := need(a, "zone", "wwpn"); err != nil {
			return err
		}
		ids, err := b.ints(`SELECT id FROM zones WHERE name = ?`, a["zone"])
		if err != nil || len(ids) == 0 {
			return cmp.Or(err, fmt.Errorf("no zone %s", a["zone"]))
		}
		w := gameWWPN(a["wwpn"])
		for _, t := range []string{"zone_members", "zone_refs"} {
			sh, err := b.table(t)
			if err != nil {
				if t == "zone_refs" {
					continue
				}
				return err
			}
			sh.drop = append(sh.drop, "zone_id IN "+litList(ids)+" AND lower(wwpn) = "+lit(w))
		}
		return nil
	case gameday.InvInitiatorUnmasked:
		if err := need(a, "wwpn"); err != nil {
			return err
		}
		w := lit(strings.ReplaceAll(gameWWPN(a["wwpn"]), ":", ""))
		for t, col := range map[string]string{"ontap_igroups": "initiator", "pmax_ig_wwpns": "wwpn"} {
			if !b.t.HasTable(b.ctx, t) {
				continue
			}
			sh, err := b.table(t)
			if err != nil {
				return err
			}
			sh.drop = append(sh.drop, "replace(lower("+col+"), ':', '') = "+w)
		}
		return nil
	case gameday.InvPathDead:
		if err := need(a, "host"); err != nil {
			return err
		}
		if a["hba"] == "" && a["wwpn"] == "" {
			return errors.New("needs hba or wwpn")
		}
		cond := "hba = " + lit(a["hba"])
		if a["wwpn"] != "" {
			cond = "lower(hba_wwpn) = " + lit(gameWWPN(a["wwpn"]))
		}
		return b.pathsDead(a["host"], a["vc"], a["naa"], cond)
	case gameday.InvPSP, gameday.InvDQLEN:
		if err := need(a, "host", "value"); err != nil {
			return err
		}
		val := a["value"]
		e := mpEdit{set: func(p *mpProfile) {
			if r.Kind == gameday.InvPSP {
				p.psp = val
				if !strings.Contains(strings.ToUpper(val), "RR") {
					p.rrIOPS = nil
				}
				return
			}
			if n, err := strconv.ParseInt(val, 10, 64); err == nil {
				p.qdepth = n
			}
		}}
		return b.mpOn(a["host"], a["vc"], a["naa"], e)
	case gameday.InvPCMemberDown:
		if err := need(a, "switch", "member"); err != nil {
			return err
		}
		sw, m := a["switch"], a["member"]
		at := "switch = " + lit(sw) + " AND "
		if sh, err := b.table("port_channel_members"); err == nil {
			sh.setWhere(at+"member = "+lit(m), "state", lit("down"))
		}
		if sh, err := b.table("switch_ports"); err == nil {
			sh.setWhere(at+"port = "+lit(m), "state", lit("down"))
		}
		// The FI uplink that logged in there: its UCS state, its login, and
		// its port-channel's speed.
		up, err := b.rows(`SELECT u.domain, u.fi, u.port, u.pc, lower(u.wwpn) AS wwpn FROM ucs_uplinks u
 JOIN fabric_logins l ON lower(l.wwpn) = lower(u.wwpn) WHERE l.switch = ? AND l.port = ?`, sw, m)
		if err == nil && len(up) == 0 {
			up = b.fpcUplink(sw, m) // an F port-channel: the uplinks logged in on the channel
		}
		if err != nil || len(up) == 0 {
			return nil // no UCS behind it: the MDS side alone
		}
		var wwpns []string
		for _, u := range up {
			wwpns = append(wwpns, rowStr(u, "wwpn"))
			key := "domain = " + lit(rowStr(u, "domain")) + " AND fi = " + lit(rowStr(u, "fi"))
			if sh, err := b.table("ucs_uplinks"); err == nil {
				sh.setWhere(key+" AND port = "+lit(rowStr(u, "port")), "state", lit("down"))
			}
			if pc := rowStr(u, "pc"); pc != "" {
				sp, _ := b.ints(`SELECT speed FROM ucs_uplink_info WHERE domain = ? AND fi = ? AND port = ?`, rowStr(u, "domain"), rowStr(u, "fi"), rowStr(u, "port"))
				if sh, err := b.table("ucs_pcs"); err == nil && len(sp) > 0 && sp[0] > 0 {
					sh.setWhere(key+" AND pc = "+lit(pc), "speed", "max(speed - "+lit(sp[0])+", 0)")
				}
			}
		}
		if sh, err := b.table("fabric_logins"); err == nil {
			sh.drop = append(sh.drop, at+"port = "+lit(m)+" AND lower(wwpn) IN "+litList(wwpns))
		}
		return nil
	case gameday.InvLIFDown:
		if err := need(a, "cluster", "lif"); err != nil {
			return err
		}
		sh, err := b.table("ontap_lifs")
		if err != nil {
			return err
		}
		sh.setWhere("cluster = "+lit(a["cluster"])+" AND name = "+lit(a["lif"]), "state", lit("down"))
		ws, err := b.strs(`SELECT lower(wwpn) FROM ontap_lifs WHERE cluster = ? AND name = ?`, a["cluster"], a["lif"])
		if err != nil || len(ws) == 0 {
			return cmp.Or(err, fmt.Errorf("no LIF %s", a["lif"]))
		}
		// A down LIF is logged out of the fabric (its FDISC login goes; the
		// switch port stays up for the node port's other LIFs), so every
		// route to it and every host's paths through it read dead, not only
		// the game host's.
		if fl, err := b.table("fabric_logins"); err == nil {
			fl.drop = append(fl.drop, "lower(wwpn) IN "+litList(ws))
		}
		hosts, err := b.rows(`SELECT DISTINCT h.name AS host, c.name AS vc FROM esx_its e JOIN hosts h ON h.id = e.host_id JOIN vcenters c ON c.id = h.vc_id
 WHERE lower(e.target_wwpn) IN ` + litList(ws) + ` ORDER BY h.name LIMIT 400`)
		if err != nil {
			return err
		}
		if a["host"] != "" && !slices.ContainsFunc(hosts, func(r map[string]any) bool { return rowStr(r, "host") == a["host"] }) {
			hosts = append(hosts, map[string]any{"host": a["host"], "vc": a["vc"]})
		}
		for _, h := range hosts {
			if err := b.pathsDead(rowStr(h, "host"), rowStr(h, "vc"), a["naa"], "lower(target_wwpn) IN "+litList(ws)); err != nil && rowStr(h, "host") == a["host"] {
				return err
			}
		}
		return nil
	case gameday.InvSDSDown:
		if err := need(a, "system", "sds"); err != nil {
			return err
		}
		sh, err := b.table("pflex_sds")
		if err != nil {
			return err
		}
		c := "system = " + lit(a["system"]) + " AND (name = " + lit(a["sds"]) + " OR sds_id = " + lit(a["sds"]) + ")"
		sh.setWhere(c, "state", lit("Disconnected"))
		sh.setWhere(c, "mdm_conn", lit("Disconnected"))
		return nil
	case gameday.InvSDCDown:
		if err := need(a, "host"); err != nil {
			return err
		}
		h, err := b.hostID(a["host"], a["vc"])
		if err != nil {
			return err
		}
		sh, err := b.table("pflex_sdcs")
		if err != nil {
			return err
		}
		sh.setWhere("host_id = "+lit(h)+" AND ("+lit(a["system"])+" = '' OR system = "+lit(a["system"])+")", "state", lit("Disconnected"))
		return nil
	case gameday.InvSDSAdded:
		if err := need(a, "system", "sds"); err != nil {
			return err
		}
		like, err := b.rows(`SELECT * FROM pflex_sds WHERE system = ? AND (? = '' OR name = ? OR sds_id = ?) ORDER BY name LIMIT 1`, a["system"], a["like"], a["like"], a["like"])
		if err != nil || len(like) == 0 {
			return cmp.Or(err, fmt.Errorf("no SDS in %s", a["system"]))
		}
		sh, err := b.table("pflex_sds")
		if err != nil {
			return err
		}
		id := "game-" + a["sds"]
		row := make([]any, len(sh.cols))
		for i, c := range sh.cols {
			row[i] = like[0][c]
		}
		set := func(c string, v any) {
			if i := slices.Index(sh.cols, c); i >= 0 {
				row[i] = v
			}
		}
		set("sds_id", id)
		set("name", a["sds"])
		set("state", "Normal")
		set("mdm_conn", "Connected")
		sh.add = append(sh.add, row)
		pools, err := b.rows(`SELECT * FROM pflex_sds_pools WHERE source = ? AND sds_id = ?`, like[0]["source"], like[0]["sds_id"])
		if err == nil && len(pools) > 0 {
			if ps, err := b.table("pflex_sds_pools"); err == nil {
				for _, p := range pools {
					r := make([]any, len(ps.cols))
					for i, c := range ps.cols {
						r[i] = p[c]
						if c == "sds_id" {
							r[i] = id
						}
					}
					ps.add = append(ps.add, r)
				}
			}
		}
		return nil
	}
	return fmt.Errorf("unknown kind %q (gameday.InvKinds)", r.Kind)
}

// hostID finds a host by name (and vCenter, when given).
func (b *invBuild) hostID(host, vc string) (int64, error) {
	ids, err := b.ints(`SELECT h.id FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE h.name = ? AND (? = '' OR c.name = ?) ORDER BY h.id LIMIT 1`, host, vc, vc)
	if err != nil || len(ids) == 0 {
		return 0, cmp.Or(err, fmt.Errorf("no host %s", host))
	}
	return ids[0], nil
}

// pathsDead marks the host's ESXi paths whose esx_its row matches cond
// dead: the I-T pair's counts, and each LUN's path states and counts.
func (b *invBuild) pathsDead(host, vc, naa, cond string) error {
	h, err := b.hostID(host, vc)
	if err != nil {
		return err
	}
	dead := map[int64]bool{}
	if idx, err := b.ints(`SELECT idx FROM esx_its WHERE host_id = ? AND `+cond, h); err == nil {
		for _, i := range idx {
			dead[i] = true
		}
		if sh, err := b.table("esx_its"); err == nil && len(idx) > 0 {
			on := "host_id = " + lit(h) + " AND idx IN " + litList(idx)
			sh.setWhere(on, "dead", "active + standby + dead")
			sh.setWhere(on, "active", "0")
			sh.setWhere(on, "standby", "0")
		}
	}
	return b.mpOn(host, vc, naa, mpEdit{dead: dead, kill: true})
}

// mpOn queues an edit of the host's LUNs' multipathing (one LUN with naa).
func (b *invBuild) mpOn(host, vc, naa string, e mpEdit) error {
	h, err := b.hostID(host, vc)
	if err != nil {
		return err
	}
	q := `SELECT hl.lun_id FROM host_luns hl WHERE hl.host_id = ? AND hl.mp IS NOT NULL`
	args := []any{h}
	if naa != "" {
		q += ` AND hl.lun_id IN (SELECT id FROM luns WHERE naa = ?)`
		args = append(args, naa)
	}
	luns, err := b.ints(q, args...)
	if err != nil {
		return err
	}
	if len(luns) == 0 {
		return nil // the export has no multipathing for it: nothing to show
	}
	if b.mp == nil {
		b.mp = map[int64]map[int64][]mpEdit{}
	}
	if b.mp[h] == nil {
		b.mp[h] = map[int64][]mpEdit{}
	}
	for _, l := range luns {
		b.mp[h][l] = append(b.mp[h][l], e)
	}
	return nil
}

var reIT = regexp.MustCompile(`(\d+)([A-Z])`)

// mpFlush writes the queued multipath edits: one new profile per distinct
// result (negative ids), host_luns pointing at it.
func (b *invBuild) mpFlush() error {
	if len(b.mp) == 0 {
		return nil
	}
	prof, err := b.table("mp_profiles")
	if err != nil {
		return err
	}
	its, _ := b.table("mp_its") // older snapshots have none
	hl, err := b.table("host_luns")
	if err != nil {
		return err
	}
	for _, h := range slices.Sorted(maps.Keys(b.mp)) {
		luns := b.mp[h]
		ids := slices.Sorted(maps.Keys(luns))
		rows, err := b.rows(`SELECT hl.lun_id, p.*, COALESCE(mi.it, '') AS it_str,
 (SELECT count(*) FROM hbas WHERE host_id = hl.host_id) AS hba_n
 FROM host_luns hl JOIN mp_profiles p ON p.id = hl.mp LEFT JOIN mp_its mi ON mi.mp = hl.mp
 WHERE hl.host_id = ? AND hl.lun_id IN `+litList(ids), h)
		if err != nil && its == nil { // no mp_its table
			rows, err = b.rows(`SELECT hl.lun_id, p.*, '' AS it_str, (SELECT count(*) FROM hbas WHERE host_id = hl.host_id) AS hba_n
 FROM host_luns hl JOIN mp_profiles p ON p.id = hl.mp WHERE hl.host_id = ? AND hl.lun_id IN `+litList(ids), h)
		}
		if err != nil {
			return err
		}
		byResult := map[string]int64{} // profile row text -> new id
		var whens []string
		group := map[int64][]int64{} // new id -> luns
		for _, r := range rows {
			lun := rowInt(r, "lun_id")
			p := map[string]any{}
			for _, c := range prof.cols {
				p[c] = r[c]
			}
			it := rowStr(r, "it_str")
			hbaN := max(rowInt(r, "hba_n"), 1)
			for _, e := range luns[lun] {
				if e.set != nil {
					mp := mpProfile{psp: p["psp"], rrIOPS: p["rr_iops"], qdepth: p["qdepth"]}
					e.set(&mp)
					p["psp"], p["rr_iops"], p["qdepth"] = mp.psp, mp.rrIOPS, mp.qdepth
				}
				if e.kill {
					it = deadPaths(p, it, e.dead, hbaN)
				}
			}
			row := make([]any, len(prof.cols))
			for i, c := range prof.cols {
				row[i] = p[c]
			}
			key := fmt.Sprint(row[1:]) + "|" + it
			id, ok := byResult[key]
			if !ok {
				b.nextNeg--
				id = b.nextNeg
				byResult[key] = id
				row[slices.Index(prof.cols, "id")] = id
				prof.add = append(prof.add, row)
				if its != nil && it != "" {
					its.add = append(its.add, []any{id, it})
				}
			}
			group[id] = append(group[id], lun)
		}
		for _, id := range slices.Sorted(maps.Keys(group)) {
			whens = append(whens, "WHEN lun_id IN "+litList(group[id])+" THEN "+lit(id))
		}
		if len(whens) > 0 {
			hl.setWhere("host_id = "+lit(h), "mp", "CASE "+strings.Join(whens, " ")+" ELSE mp END")
		}
	}
	return nil
}

// deadPaths marks the paths of the dead I-T pairs dead in a profile p and
// its path string it; without a path string, the HBA's share of the
// active paths (1 of hbaN) goes dead.
func deadPaths(p map[string]any, it string, dead map[int64]bool, hbaN int64) string {
	if it != "" {
		var b strings.Builder
		var a, s, d int64
		for _, m := range reIT.FindAllStringSubmatch(it, -1) {
			idx, _ := strconv.ParseInt(m[1], 10, 64)
			st := m[2]
			if dead[idx] && st != "O" {
				st = "D"
			}
			switch st {
			case "A":
				a++
			case "S":
				s++
			case "D":
				d++
			}
			b.WriteString(m[1] + st)
		}
		p["active"], p["standby"], p["dead"] = a, s, d
		return b.String()
	}
	act, _ := p["active"].(int64)
	dd, _ := p["dead"].(int64)
	k := max(act/hbaN, 1)
	if act == 0 {
		return ""
	}
	p["active"], p["dead"] = act-k, dd+k
	return ""
}

func anyInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

func (b *invBuild) ints(q string, args ...any) ([]int64, error) {
	rows, err := b.rows(q, args...)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, r := range rows {
		for _, v := range r {
			out = append(out, anyInt(v))
		}
	}
	return out, nil
}

func (b *invBuild) strs(q string, args ...any) ([]string, error) {
	rows, err := b.rows(q, args...)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		for _, v := range r {
			out = append(out, fmt.Sprint(v))
		}
	}
	return out, nil
}

// changes adds the game's rows to the change history, from base (the
// overlay's start) on.
func (b *invBuild) changes(rows []gameday.ChangeRow, base time.Time) error {
	if len(rows) == 0 {
		return nil
	}
	ch, err := b.table("changes")
	if err != nil {
		return err
	}
	refs, err := b.table("change_refs")
	if err != nil {
		return err
	}
	ids, err := b.ints(`SELECT COALESCE(max(id), 0) FROM changes`)
	if err != nil {
		return err
	}
	next := int64(0)
	if len(ids) > 0 {
		next = ids[0]
	}
	for _, r := range rows {
		next++
		at := base.Add(r.At).UTC().Format(time.RFC3339)
		row := make([]any, len(ch.cols))
		for i, c := range ch.cols {
			row[i] = map[string]any{"id": next, "at": at, "since": at, "kind": r.Kind, "action": cmp.Or(r.Action, "changed"), "object": r.Object, "detail": r.Detail}[c]
		}
		ch.add = append(ch.add, row)
		for _, ref := range r.Refs {
			rr := make([]any, len(refs.cols))
			for i, c := range refs.cols {
				rr[i] = map[string]any{"ref": ref, "change_id": next}[c]
			}
			refs.add = append(refs.add, rr)
		}
	}
	return nil
}

// gameWWPN is a WWPN as the snapshot keeps it: lower case, with colons.
func gameWWPN(w string) string {
	w = strings.ToLower(strings.TrimSpace(w))
	h := strings.ReplaceAll(w, ":", "")
	if len(h) != 16 {
		return w
	}
	var b strings.Builder
	for i := 0; i < 16; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}

// fpcUplink: the FI uplink at the other end of member m of an F
// port-channel on switch sw. In NPV the FI's uplinks log in on the
// channel, not on their member, so the member's place among the channel's
// members (by port number) names the uplink at the same place among the
// FI's uplinks of that channel (by port). Nil when sw/m is no member of a
// channel an FI logged in on.
func (b *invBuild) fpcUplink(sw, m string) []map[string]any {
	ch, err := b.strs(`SELECT channel FROM port_channel_members WHERE switch = ? AND member = ?`, sw, m)
	if err != nil || len(ch) == 0 {
		return nil
	}
	members, err := b.strs(`SELECT member FROM port_channel_members WHERE switch = ? AND channel = ?`, sw, ch[0])
	if err != nil {
		return nil
	}
	slices.SortFunc(members, portCmp)
	at := slices.Index(members, m)
	up, err := b.rows(`SELECT DISTINCT u.domain, u.fi, u.port, u.pc, lower(u.wwpn) AS wwpn FROM ucs_uplinks u
 JOIN fabric_logins l ON lower(l.wwpn) = lower(u.wwpn) WHERE l.switch = ? AND l.port = ?`, sw, ch[0])
	if err != nil || at < 0 || len(up) == 0 {
		return nil
	}
	slices.SortFunc(up, func(a, c map[string]any) int { return portCmp(rowStr(a, "port"), rowStr(c, "port")) })
	if at >= len(up) {
		return nil
	}
	return up[at : at+1]
}

// portCmp orders port names by their numbers (fc1/2 before fc1/10).
func portCmp(a, c string) int {
	num := func(s string) []int {
		var out []int
		n, in := 0, false
		for _, r := range s {
			if r >= '0' && r <= '9' {
				n, in = n*10+int(r-'0'), true
				continue
			}
			if in {
				out = append(out, n)
			}
			n, in = 0, false
		}
		if in {
			out = append(out, n)
		}
		return out
	}
	if x := slices.Compare(num(a), num(c)); x != 0 {
		return x
	}
	return strings.Compare(a, c)
}
