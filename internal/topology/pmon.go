package topology

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// MDS port-monitor policy audit (docs/port-monitor.md), run on every build
// from the newest config copy of each switch (no switch call). The tables
// are created here, without a schema bump: an API reading an older snapshot
// says "not in this snapshot yet" (HasPortMonitor).
const pmonSchema = `
CREATE TABLE IF NOT EXISTS pmon_switches (switch TEXT PRIMARY KEY, fabric TEXT NOT NULL, json TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS pmon_findings (switch TEXT NOT NULL, fabric TEXT NOT NULL, severity TEXT NOT NULL, kind TEXT NOT NULL,
  type TEXT NOT NULL, policy TEXT NOT NULL, counter TEXT NOT NULL, text TEXT NOT NULL, fix TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS pmon_meta (k TEXT PRIMARY KEY, v TEXT NOT NULL);
`

// buildPortMonitor audits the newest config copy of every switch.
func buildPortMonitor(w *writer, hs []*mds.ConfigHistory, fabrics []*mds.Inventory, pc config.PortMonitor) {
	for _, q := range strings.Split(strings.TrimSpace(pmonSchema), ";") {
		if q = strings.TrimSpace(q); q != "" {
			w.exec(q)
		}
	}
	fab := map[string]string{}
	for _, f := range fabrics {
		fab[f.Switch] = f.Fabric
	}
	texts, fabs := map[string]string{}, map[string]string{}
	for _, h := range hs {
		if len(h.Copies) == 0 {
			continue
		}
		f := h.Fabric
		if f == "" {
			f = fab[h.Switch]
		}
		texts[h.Switch], fabs[h.Switch] = h.Copies[len(h.Copies)-1].Text, f
	}
	ref := mds.NewPMonReference(pc)
	refJSON, _ := json.Marshal(ref)
	w.exec("INSERT OR REPLACE INTO pmon_meta(k, v) VALUES('reference', ?)", string(refJSON))
	if len(texts) == 0 || w.err != nil {
		return
	}
	sites := map[string]string{}
	if rows, err := w.tx.QueryContext(w.ctx, "SELECT name, site FROM object_sites WHERE kind = ?", SiteSwitch); err == nil {
		for rows.Next() {
			var n, s string
			if rows.Scan(&n, &s) == nil {
				sites[n] = s
			}
		}
		rows.Close()
	}
	twin := func(sw string) string {
		same := map[string]string{}
		for n, f := range fabs {
			if sites[n] == sites[sw] {
				same[n] = f
			}
		}
		return mds.TwinOf(sw, same)
	}
	for _, s := range mds.AuditPortMonitor(texts, fabs, ref, twin) {
		b, _ := json.Marshal(s)
		w.exec("INSERT OR REPLACE INTO pmon_switches(switch, fabric, json) VALUES(?,?,?)", s.Switch, s.Fabric, string(b))
		for _, f := range s.Findings {
			fix, _ := json.Marshal(f.Fix)
			w.exec("INSERT INTO pmon_findings(switch, fabric, severity, kind, type, policy, counter, text, fix) VALUES(?,?,?,?,?,?,?,?,?)",
				f.Switch, f.Fabric, f.Severity, f.Kind, f.Type, f.Policy, f.Counter, f.Text, string(fix))
		}
	}
}

// HasPortMonitor reports whether the snapshot carries the port-monitor audit.
func (s *Snapshot) HasPortMonitor(ctx context.Context) bool {
	return s.hasTable(ctx, "pmon_switches")
}

// PortMonitorAudit returns every switch's audit (with its findings) and the reference used.
func (s *Snapshot) PortMonitorAudit(ctx context.Context) ([]*mds.PMonSwitch, *mds.PMonReference, error) {
	out := []*mds.PMonSwitch{}
	if !s.HasPortMonitor(ctx) {
		return out, nil, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT json FROM pmon_switches ORDER BY switch")
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var j string
		if err := rows.Scan(&j); err != nil {
			return nil, nil, err
		}
		var sw mds.PMonSwitch
		if err := json.Unmarshal([]byte(j), &sw); err != nil {
			return nil, nil, err
		}
		out = append(out, &sw)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var ref *mds.PMonReference
	var rj string
	if s.db.QueryRowContext(ctx, "SELECT v FROM pmon_meta WHERE k = 'reference'").Scan(&rj) == nil {
		ref = &mds.PMonReference{}
		if json.Unmarshal([]byte(rj), ref) != nil {
			ref = nil
		}
	}
	return out, ref, nil
}

// The health check entry (docs/checks.md): one finding per switch and port
// type with a gap that can hide slow drain (critical or warning audit findings).
var pmonChecks = []Check{
	{ID: "mds_port_monitor", Area: "fabric", Severity: "warn", needs: "pmon",
		Title: "MDS port-monitor policy gap",
		Why: "The port-monitor policy is what makes the switch alert on slow drain, credit loss and link errors. " +
			"A missing policy, a missing counter, a loose threshold or slowport-monitor off lets a slow-drain host go unseen; " +
			"portguard errordisable can shut a port with hosts behind it.",
		Fix: "Open Switch configs > Port monitor: each finding lists the config lines that close it (SANset applies nothing).",
		sql: `SELECT switch || CASE type WHEN '' THEN '' ELSE ' ' || type END, group_concat(text, ' | '), 'switch:' || switch
FROM (SELECT * FROM pmon_findings WHERE severity IN ('crit', 'warn') ORDER BY switch, type, severity, kind, counter)
GROUP BY switch, type`},
}

func init() { Checks = append(Checks, pmonChecks...) }
