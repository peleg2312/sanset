package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Switch config backup (docs/config-backup.md). The collector keeps a
// masked copy of each switch's running config per day; every build diffs
// each day against the one before and keeps the diffs (30 days) and the
// newest copy per switch, for the switch page, the golden and twin
// compares, and What changed (kind config).
//
// These tables were added without a schema bump: an API that reads a
// snapshot without them shows "no config copies yet" (HasConfigs).
const configsSchema = `
CREATE TABLE switch_config_copies (switch TEXT NOT NULL, day TEXT NOT NULL, at TEXT NOT NULL, lines INTEGER NOT NULL,
  PRIMARY KEY (switch, day)) WITHOUT ROWID;
-- One row per day whose copy differs from the copy before it. items, sections, ports, zones: JSON arrays.
CREATE TABLE switch_config_diffs (switch TEXT NOT NULL, day TEXT NOT NULL, at TEXT NOT NULL, since TEXT NOT NULL,
  prev_day TEXT NOT NULL, added INTEGER NOT NULL, removed INTEGER NOT NULL, summary TEXT NOT NULL, items TEXT NOT NULL,
  sections TEXT NOT NULL, ports TEXT NOT NULL, zones TEXT NOT NULL, diff TEXT NOT NULL, PRIMARY KEY (switch, day)) WITHOUT ROWID;
CREATE INDEX switch_config_diffs_at ON switch_config_diffs(at);
-- The newest masked copy of each switch (golden and twin compares).
CREATE TABLE switch_config_latest (switch TEXT PRIMARY KEY, fabric TEXT NOT NULL, day TEXT NOT NULL, at TEXT NOT NULL, text TEXT NOT NULL);
`

// ChangeConfig: a switch's running config changed from one daily copy to the next.
const ChangeConfig = "config"

func cfgJSONList(l []string) string {
	if l == nil {
		l = []string{}
	}
	b, _ := json.Marshal(l)
	return string(b)
}

// buildConfigs writes the copies, the day-to-day diffs and the newest copy.
func buildConfigs(w *writer, hs []*mds.ConfigHistory, fabrics []*mds.Inventory) {
	fab := map[string]string{}
	for _, f := range fabrics {
		fab[f.Switch] = f.Fabric
	}
	for _, h := range hs {
		f := h.Fabric
		if f == "" {
			f = fab[h.Switch]
		}
		var prev *mds.ConfigCopy
		for _, c := range h.Copies {
			w.exec("INSERT OR REPLACE INTO switch_config_copies(switch,day,at,lines) VALUES(?,?,?,?)",
				h.Switch, c.Day(), c.At.UTC().Format(time.RFC3339), strings.Count(c.Text, "\n")+1)
			if prev != nil {
				d := mds.DiffConfigs(prev.Text, c.Text, h.Switch+" "+prev.Day(), h.Switch+" "+c.Day())
				if !d.Empty() {
					w.exec(`INSERT OR REPLACE INTO switch_config_diffs(switch,day,at,since,prev_day,added,removed,summary,items,sections,ports,zones,diff)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, h.Switch, c.Day(), c.At.UTC().Format(time.RFC3339), prev.At.UTC().Format(time.RFC3339), prev.Day(),
						d.Added, d.Removed, d.Summary(), cfgJSONList(d.Items), cfgJSONList(d.Sections), cfgJSONList(d.Ports), cfgJSONList(d.Zones), d.Unified)
				}
			}
			prev = c
		}
		if prev != nil {
			w.exec("INSERT OR REPLACE INTO switch_config_latest(switch,fabric,day,at,text) VALUES(?,?,?,?,?)",
				h.Switch, f, prev.Day(), prev.At.UTC().Format(time.RFC3339), prev.Text)
		}
	}
}

// addConfigChanges adds a What changed row (kind config) for every config
// diff not in the history yet. Each row carries the diff's own times (the
// two copies' read times), so it needs no previous snapshot.
func addConfigChanges(ctx context.Context, db *sql.DB) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT d.switch, COALESCE(l.fabric,''), d.at, d.since, d.summary, d.ports, d.added, d.removed
FROM switch_config_diffs d LEFT JOIN switch_config_latest l ON l.switch = d.switch
WHERE NOT EXISTS (SELECT 1 FROM changes c WHERE c.kind = 'config' AND c.object = d.switch AND c.at = d.at)
ORDER BY d.at, d.switch`)
	if err != nil {
		return 0, err
	}
	type row struct {
		sw, fabric, at, since, summary, ports string
		added, removed                        int
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.sw, &r.fabric, &r.at, &r.since, &r.summary, &r.ports, &r.added, &r.removed); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(todo) == 0 {
		return 0, err
	}
	var cut string
	_ = db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key='built_at'").Scan(&cut)
	if t, err := time.Parse(time.RFC3339, cut); err == nil {
		cut = t.Add(-ChangeKeepDays * 24 * time.Hour).Format(time.RFC3339)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var next int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(max(id),0) FROM changes").Scan(&next); err != nil {
		return 0, err
	}
	n := 0
	for _, r := range todo {
		if r.at < cut {
			continue
		}
		next++
		detail := fmt.Sprintf("%s running config: %s (+%d -%d lines)", r.sw, r.summary, r.added, r.removed)
		if _, err := tx.ExecContext(ctx, "INSERT INTO changes(id,at,since,kind,action,object,detail) VALUES(?,?,?,?,?,?,?)",
			next, r.at, r.since, ChangeConfig, "changed", r.sw, detail); err != nil {
			return 0, err
		}
		refs := []string{"switch:" + r.sw}
		if r.fabric != "" {
			refs = append(refs, "fabric:"+r.fabric)
		}
		var ports []string
		_ = json.Unmarshal([]byte(r.ports), &ports)
		for _, p := range ports {
			refs = append(refs, "port:"+r.sw+"/"+p)
			// Who is logged in there: the change shows on their hosts' and VMs' pages.
			lr, err := tx.QueryContext(ctx, `SELECT fl.wwpn, COALESCE((SELECT c.name || '/' || h.name FROM hbas b JOIN hosts h ON h.id = b.host_id
JOIN vcenters c ON c.id = h.vc_id WHERE b.wwpn = fl.wwpn LIMIT 1), '') FROM fabric_logins fl WHERE fl.switch = ? AND fl.port = ?`, r.sw, p)
			if err != nil {
				return 0, err
			}
			for lr.Next() {
				var wwpn, host string
				if lr.Scan(&wwpn, &host) == nil {
					refs = append(refs, "wwpn:"+wwpn)
					if host != "" {
						refs = append(refs, "host:"+host)
					}
				}
			}
			lr.Close()
		}
		for _, ref := range refs {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO change_refs(ref,change_id) VALUES(?,?)", ref, next); err != nil {
				return 0, err
			}
		}
		n++
	}
	return n, tx.Commit()
}

// ConfigDiffRow is one day's config change of one switch.
type ConfigDiffRow struct {
	Switch   string
	Day      string
	At       string // read time of the newer copy
	Since    string // read time of the copy before
	PrevDay  string
	Added    int
	Removed  int
	Summary  string
	Items    []string
	Sections []string
	Ports    []string
	Zones    []string
	Diff     string `json:",omitempty"` // unified diff; only when asked for
}

// ConfigCopyRow is one kept daily copy.
type ConfigCopyRow struct {
	Day, At string
	Lines   int
}

// HasConfigs reports whether the snapshot carries the config tables (built
// by a SANset that keeps config copies).
func (s *Snapshot) HasConfigs(ctx context.Context) bool {
	var n int
	_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='switch_config_diffs'").Scan(&n)
	return n > 0
}

// ConfigDiffs lists config changes, newest first. sw "" = every switch.
// withDiff adds the unified diff text. since is an RFC 3339 lower bound ("" = all kept).
func (s *Snapshot) ConfigDiffs(ctx context.Context, sw, since string, withDiff bool, limit int) ([]ConfigDiffRow, error) {
	out := []ConfigDiffRow{}
	if !s.HasConfigs(ctx) {
		return out, nil
	}
	if limit <= 0 {
		limit = 1000
	}
	diffCol := "''"
	if withDiff {
		diffCol = "diff"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT switch, day, at, since, prev_day, added, removed, summary, items, sections, ports, zones, `+diffCol+`
FROM switch_config_diffs WHERE (? = '' OR switch = ?) AND at >= ? ORDER BY at DESC, switch LIMIT ?`, sw, sw, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r ConfigDiffRow
		var items, secs, ports, zones string
		if err := rows.Scan(&r.Switch, &r.Day, &r.At, &r.Since, &r.PrevDay, &r.Added, &r.Removed, &r.Summary, &items, &secs, &ports, &zones, &r.Diff); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(items), &r.Items)
		_ = json.Unmarshal([]byte(secs), &r.Sections)
		_ = json.Unmarshal([]byte(ports), &r.Ports)
		_ = json.Unmarshal([]byte(zones), &r.Zones)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ConfigCopies lists a switch's kept copies, newest first.
func (s *Snapshot) ConfigCopies(ctx context.Context, sw string) ([]ConfigCopyRow, error) {
	out := []ConfigCopyRow{}
	if !s.HasConfigs(ctx) {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT day, at, lines FROM switch_config_copies WHERE switch = ? ORDER BY day DESC", sw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r ConfigCopyRow
		if err := rows.Scan(&r.Day, &r.At, &r.Lines); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestConfig is the newest masked copy of one switch.
type LatestConfig struct {
	Switch, Fabric, Day, At, Text string
}

// LatestConfigs returns the newest copy of every switch, by name.
func (s *Snapshot) LatestConfigs(ctx context.Context) (map[string]LatestConfig, error) {
	out := map[string]LatestConfig{}
	if !s.HasConfigs(ctx) {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT switch, fabric, day, at, text FROM switch_config_latest")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l LatestConfig
		if err := rows.Scan(&l.Switch, &l.Fabric, &l.Day, &l.At, &l.Text); err != nil {
			return nil, err
		}
		out[l.Switch] = l
	}
	return out, rows.Err()
}

// ConfigPortLogin is who is logged in on a switch port, with the host that owns the WWPN.
type ConfigPortLogin struct {
	Port, WWPN, Host string
}

// PortLogins lists the logins on the given ports of one switch.
func (s *Snapshot) PortLogins(ctx context.Context, sw string, ports []string) ([]ConfigPortLogin, error) {
	out := []ConfigPortLogin{}
	for _, p := range ports {
		rows, err := s.db.QueryContext(ctx, `SELECT fl.port, fl.wwpn, COALESCE((SELECT c.name || '/' || h.name FROM hbas b JOIN hosts h ON h.id = b.host_id
JOIN vcenters c ON c.id = h.vc_id WHERE b.wwpn = fl.wwpn LIMIT 1), '') FROM fabric_logins fl WHERE fl.switch = ? AND fl.port = ? ORDER BY fl.wwpn`, sw, p)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var l ConfigPortLogin
			if err := rows.Scan(&l.Port, &l.WWPN, &l.Host); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, l)
		}
		rows.Close()
	}
	return out, nil
}

// ZoneHosts lists, per zone name of the given fabric, the hosts whose HBAs are members.
func (s *Snapshot) ZoneHosts(ctx context.Context, fabric string, zones []string) (map[string][]string, error) {
	return s.ZoneHostsAt(ctx, "", fabric, zones)
}

// ZoneHostsAt is ZoneHosts inside one site's fabric (site "" = any site).
func (s *Snapshot) ZoneHostsAt(ctx context.Context, site, fabric string, zones []string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, z := range zones {
		rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT c.name || '/' || h.name FROM zones zn JOIN zone_members m ON m.zone_id = zn.id
JOIN hbas b ON b.wwpn = m.wwpn JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE zn.name = ? AND (? = '' OR zn.fabric = ?) AND (? = '' OR zn.site = ?) ORDER BY 1`, z, fabric, fabric, site, site)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var h string
			if rows.Scan(&h) == nil {
				out[z] = append(out[z], h)
			}
		}
		rows.Close()
	}
	return out, nil
}
