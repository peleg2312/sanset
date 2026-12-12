package topology

// PowerFlex pool settings and SDS maintenance type (the pool and Sds lists'
// extra fields, powerflex/risk.go) for the Dell risk checks
// (checks_dell.go) and the VM diagnosis (pf-rebuild-unthrottled,
// pf-sds-maintenance). No new source call.

import "github.com/peleg2312/sanset/internal/sources/powerflex"

func buildPFRisk(w *writer, inv *powerflex.Inventory) {
	for _, p := range inv.Pools {
		st := p.Settings
		var used any
		if p.Health != nil && p.Health.UsedPct != nil {
			used = *p.Health.UsedPct
		}
		if st == nil && used == nil {
			continue
		}
		if st == nil {
			st = &powerflex.PoolSettings{}
		}
		w.exec("INSERT OR IGNORE INTO pflex_pool_more(source,pool_id,rebuild_on,rebalance_on,rebuild_policy,rebalance_policy,cap_high,cap_crit,cap_state,used_pct) VALUES(?,?,?,?,?,?,?,?,?,?)",
			inv.Name, p.ID, optBool(st.RebuildEnabled), optBool(st.RebalanceEnabled), st.RebuildPolicy, st.RebalancePolicy,
			optInt(st.CapHighPct), optInt(st.CapCritPct), st.CapState, used)
	}
	for _, s := range inv.SDSs {
		if s.MaintenanceType != "" {
			w.exec("INSERT OR IGNORE INTO pflex_sds_mtype(source,sds_id,mtype) VALUES(?,?,?)", inv.Name, s.ID, s.MaintenanceType)
		}
	}
}

func optBool(b *bool) any {
	if b == nil {
		return nil
	}
	if *b {
		return 1
	}
	return 0
}

func optInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}
