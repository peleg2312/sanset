package topology

// Dell extras the hourly inventories already carry (no new source call):
// PowerMax SRDF mode per storage group, PowerFlex MDM cluster state, SDS
// maintenance and version, disk error state. Read by the Dell setup checks
// (checks_dell.go), the health scores and the PowerFlex pages. A snapshot
// built before these tables has none of them: readers treat a missing table
// as "not read".

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

const dellSchema = `
CREATE TABLE IF NOT EXISTS pmax_sg_rdf (array TEXT NOT NULL, sg TEXT NOT NULL, rdf_group INTEGER NOT NULL, mode TEXT NOT NULL,
  PRIMARY KEY (array, sg, rdf_group)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS pmax_rdf_read (array TEXT PRIMARY KEY) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS pflex_mdm (source TEXT PRIMARY KEY, system TEXT NOT NULL, state TEXT NOT NULL, mode TEXT NOT NULL,
  good_nodes INTEGER, good_replicas INTEGER, versions TEXT NOT NULL, read_at TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS pflex_sds_more (source TEXT NOT NULL, sds_id TEXT NOT NULL, maintenance TEXT NOT NULL, version TEXT NOT NULL,
  PRIMARY KEY (source, sds_id)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS pflex_dev_state (source TEXT NOT NULL, dev_id TEXT NOT NULL, name TEXT NOT NULL, sds_id TEXT NOT NULL, pool_id TEXT NOT NULL,
  error_state TEXT NOT NULL, state TEXT NOT NULL, PRIMARY KEY (source, dev_id)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS pflex_pool_more (source TEXT NOT NULL, pool_id TEXT NOT NULL, rebuild_on INTEGER, rebalance_on INTEGER,
  rebuild_policy TEXT NOT NULL, rebalance_policy TEXT NOT NULL, cap_high INTEGER, cap_crit INTEGER, cap_state TEXT NOT NULL, used_pct REAL,
  PRIMARY KEY (source, pool_id)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS pflex_sds_mtype (source TEXT NOT NULL, sds_id TEXT NOT NULL, mtype TEXT NOT NULL, PRIMARY KEY (source, sds_id)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS pmax_metro (array TEXT NOT NULL, sg TEXT NOT NULL, rdf_group INTEGER NOT NULL, remote_array TEXT NOT NULL,
  state TEXT NOT NULL, risk TEXT NOT NULL, PRIMARY KEY (array, sg, rdf_group)) WITHOUT ROWID;
`

// buildDellExtras fills the tables above. Call before runChecks.
func buildDellExtras(w *writer, in Inputs) {
	for _, q := range strings.Split(strings.TrimSpace(dellSchema), ";") {
		if q = strings.TrimSpace(q); q != "" {
			w.exec(q)
		}
	}
	for _, inv := range in.PowerMax {
		for _, a := range inv.Arrays {
			if len(a.RDF) > 0 {
				w.exec("INSERT OR IGNORE INTO pmax_rdf_read(array) VALUES(?)", a.Array)
			}
			for _, r := range a.RDF {
				w.exec("INSERT OR IGNORE INTO pmax_sg_rdf(array,sg,rdf_group,mode) VALUES(?,?,?,?)", a.Array, r.SG, r.Group, r.Mode)
			}
			for _, m := range a.Metro { // SRDF/Metro bias and witness (checks pmax_metro_*)
				w.exec("INSERT OR IGNORE INTO pmax_metro(array,sg,rdf_group,remote_array,state,risk) VALUES(?,?,?,?,?,?)", a.Array, m.SG, m.Group, m.RemoteArray, m.State, m.Risk)
			}
		}
	}
	for _, inv := range in.PowerFlex {
		if m := inv.MDM; m != nil {
			var good, rep any
			if m.GoodNodes != nil {
				good = *m.GoodNodes
			}
			if m.GoodReplicas != nil {
				rep = *m.GoodReplicas
			}
			w.exec("INSERT OR IGNORE INTO pflex_mdm(source,system,state,mode,good_nodes,good_replicas,versions,read_at) VALUES(?,?,?,?,?,?,?,?)",
				inv.Name, inv.System, m.State, m.Mode, good, rep, strings.Join(m.Versions, ", "), inv.Collected.UTC().Format("2006-01-02T15:04:05Z"))
		}
		for _, s := range inv.SDSs {
			if s.Maintenance != "" || s.Version != "" {
				w.exec("INSERT OR IGNORE INTO pflex_sds_more(source,sds_id,maintenance,version) VALUES(?,?,?,?)", inv.Name, s.ID, s.Maintenance, s.Version)
			}
		}
		buildPFRisk(w, inv) // pool settings, SDS maintenance type (dell_risk.go)
		for _, d := range inv.Devices {
			if d.ErrorState != "" || d.State != "" {
				w.exec("INSERT OR IGNORE INTO pflex_dev_state(source,dev_id,name,sds_id,pool_id,error_state,state) VALUES(?,?,?,?,?,?,?)",
					inv.Name, d.ID, cmp.Or(d.Name, d.ID), d.SDSID, d.PoolID, d.ErrorState, d.State)
			}
		}
	}
}

// PFMDM is one PowerFlex system's MDM cluster state.
type PFMDM struct {
	Source, System, State, Mode, Versions, ReadAt string
	GoodNodes, GoodReplicas                       *int
}

// PFSDSState is one SDS with its maintenance state and version.
type PFSDSState struct {
	Source, System, ID, Name, PD, FaultSet, State, Maintenance, Version string
}

// PFDiskState is one disk whose error state SANset read.
type PFDiskState struct {
	Source, System, ID, Name, SDS, Pool, ErrorState, State string
}

// DellState is what the PowerFlex pages and the health scores read.
type DellState struct {
	MDM   []PFMDM
	SDS   []PFSDSState // every SDS (Maintenance "" = not sent)
	Disks []PFDiskState
	// Read: the snapshot has the tables (false: built before them).
	Read bool
}

// DellState reads the MDM, SDS and disk states, for one system ("" = all).
func (s *Snapshot) DellState(ctx context.Context, system string) (*DellState, error) {
	out := &DellState{}
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='pflex_mdm'").Scan(&n); err != nil || n == 0 {
		return out, err
	}
	out.Read = true
	rows, err := s.Rows(ctx, `SELECT source, system, state, mode, good_nodes, good_replicas, versions, read_at FROM pflex_mdm
 WHERE ?1 = '' OR system = ?1 ORDER BY system`, system)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		m := PFMDM{Source: dstr(r["source"]), System: dstr(r["system"]), State: dstr(r["state"]), Mode: dstr(r["mode"]), Versions: dstr(r["versions"]), ReadAt: dstr(r["read_at"])}
		m.GoodNodes, m.GoodReplicas = dintp(r["good_nodes"]), dintp(r["good_replicas"])
		out.MDM = append(out.MDM, m)
	}
	rows, err = s.Rows(ctx, `SELECT d.source, d.system, d.sds_id, d.name, COALESCE(p.name, d.pd_id, '') AS pd, COALESCE(d.fault_set,'') AS fs, COALESCE(d.state,'') AS state,
 COALESCE(m.maintenance,'') AS maint, COALESCE(m.version,'') AS version
 FROM pflex_sds d LEFT JOIN pflex_sds_more m ON m.source = d.source AND m.sds_id = d.sds_id
 LEFT JOIN pflex_pds p ON p.source = d.source AND p.pd_id = d.pd_id
 WHERE ?1 = '' OR d.system = ?1 ORDER BY d.system, d.name`, system)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out.SDS = append(out.SDS, PFSDSState{Source: dstr(r["source"]), System: dstr(r["system"]), ID: dstr(r["sds_id"]), Name: dstr(r["name"]), PD: dstr(r["pd"]),
			FaultSet: dstr(r["fs"]), State: dstr(r["state"]), Maintenance: dstr(r["maint"]), Version: dstr(r["version"])})
	}
	rows, err = s.Rows(ctx, `SELECT x.source, COALESCE(d.system, '') AS system, x.dev_id, x.name, COALESCE(d.name, x.sds_id) AS sds, COALESCE(p.name, x.pool_id) AS pool, x.error_state, x.state
 FROM pflex_dev_state x LEFT JOIN pflex_sds d ON d.source = x.source AND d.sds_id = x.sds_id
 LEFT JOIN pflex_pools p ON p.source = x.source AND p.pool_id = x.pool_id
 WHERE ?1 = '' OR d.system = ?1 ORDER BY 2, 5, 4`, system)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out.Disks = append(out.Disks, PFDiskState{Source: dstr(r["source"]), System: dstr(r["system"]), ID: dstr(r["dev_id"]), Name: dstr(r["name"]), SDS: dstr(r["sds"]),
			Pool: dstr(r["pool"]), ErrorState: dstr(r["error_state"]), State: dstr(r["state"])})
	}
	return out, nil
}

func dstr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []byte:
		return string(t)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func dintp(v any) *int {
	switch t := v.(type) {
	case int64:
		n := int(t)
		return &n
	case float64:
		n := int(t)
		return &n
	}
	return nil
}

// pfDellImpact reads, for one PowerFlex source, the SDSs in a maintenance
// mode (id -> state) and the MDM cluster state when it is clearly bad.
// Missing tables (older snapshot) or unread fields give nothing.
func (s *Snapshot) pfDellImpact(ctx context.Context, source string) (maint map[string]string, mdmBad string) {
	maint = map[string]string{}
	rows, err := s.db.QueryContext(ctx, "SELECT sds_id, maintenance FROM pflex_sds_more WHERE source = ?", source)
	if err == nil {
		for rows.Next() {
			var id, m string
			if rows.Scan(&id, &m) == nil && powerflex.SDSInMaintenance(m) {
				maint[id] = m
			}
		}
		rows.Close()
	}
	var st string
	if s.db.QueryRowContext(ctx, "SELECT COALESCE(state,'') FROM pflex_mdm WHERE source = ?", source).Scan(&st) == nil && powerflex.MDMStateBad(st) {
		mdmBad = st
	}
	return maint, mdmBad
}
