package powerflex

// Pool settings and SDS maintenance type that make a pool slow or at risk
// (docs/diagnosis.md pf-rebuild-unthrottled, pf-sds-maintenance; docs/checks.md
// pflex_rebuild_disabled, pflex_pool_critical, pflex_sds_instant_maint).
// All from answers SANset already gets, no new call:
//
//   - StoragePool list (GET /api/types/StoragePool/instances, hourly):
//     rebuildEnabled, rebalanceEnabled, rebuildIoPriorityPolicy,
//     rebalanceIoPriorityPolicy, capacityAlertHighThreshold,
//     capacityAlertCriticalThreshold, capacityUsageState (goscaleio
//     types/v1 StoragePool). 5.x pools may leave them out: nil = not known.
//   - The pool health statistics call (hourly): netCapacityInUseInKb and
//     netUnusedCapacityInKb, for the used % against the thresholds.
//   - Sds list (hourly): maintenanceType next to maintenanceState.

import (
	"encoding/json"
	"math"
	"strings"
)

// PoolSettings is what the pool list says about rebuild, rebalance and space alerts.
type PoolSettings struct {
	RebuildEnabled   *bool  `json:"rebuild_enabled,omitempty"`
	RebalanceEnabled *bool  `json:"rebalance_enabled,omitempty"`
	RebuildPolicy    string `json:"rebuild_policy,omitempty"`   // unlimited, limitNumOfConcurrentIos, favorAppIos, dynamicBwThrottling
	RebalancePolicy  string `json:"rebalance_policy,omitempty"` // same words
	// CapHighPct, CapCritPct: capacity alert thresholds, % of usable (PowerFlex defaults 80 and 90); nil = not sent.
	CapHighPct *int `json:"cap_high_pct,omitempty"`
	CapCritPct *int `json:"cap_crit_pct,omitempty"`
	// CapState: capacityUsageState as PowerFlex judges it (Normal, High, Critical, Full); "" = not sent.
	CapState string `json:"cap_state,omitempty"`
}

// wirePoolSettings are the pool list's fields as the gateway sends them
// (booleans and numbers may come as strings; null and absent read as not sent).
type wirePoolSettings struct {
	RebuildOn   *lbool `json:"rebuildEnabled"`
	RebalanceOn *lbool `json:"rebalanceEnabled"`
	RebuildPol  string `json:"rebuildIoPriorityPolicy"`
	RebalPol    string `json:"rebalanceIoPriorityPolicy"`
	CapHigh     lnum   `json:"capacityAlertHighThreshold"`
	CapCrit     lnum   `json:"capacityAlertCriticalThreshold"`
	CapState    string `json:"capacityUsageState"`
}

// settings reads them; nil when the gateway sent none.
func (w wirePoolSettings) settings() *PoolSettings {
	s := &PoolSettings{RebuildPolicy: strings.TrimSpace(w.RebuildPol), RebalancePolicy: strings.TrimSpace(w.RebalPol), CapState: strings.TrimSpace(w.CapState)}
	if w.RebuildOn != nil {
		v := w.RebuildOn.V
		s.RebuildEnabled = &v
	}
	if w.RebalanceOn != nil {
		v := w.RebalanceOn.V
		s.RebalanceEnabled = &v
	}
	pct := func(n lnum) *int {
		if !n.OK || n.V <= 0 || n.V > 100 {
			return nil
		}
		v := int(math.Round(n.V))
		return &v
	}
	s.CapHighPct, s.CapCritPct = pct(w.CapHigh), pct(w.CapCrit)
	if *s == (PoolSettings{}) {
		return nil
	}
	return s
}

// netUsedPct: usable space in use, % (one decimal), from the statistics
// properties; nil when either number is missing or the pool is empty.
func netUsedPct(props map[string]json.RawMessage) *float64 {
	used, ok1 := num(props["netCapacityInUseInKb"])
	free, ok2 := num(props["netUnusedCapacityInKb"])
	if !ok1 || !ok2 || used < 0 || free < 0 || used+free <= 0 {
		return nil
	}
	v := math.Round(1000*used/(used+free)) / 10
	return &v
}

// PolicyUnlimited says whether a rebuild or rebalance I/O priority policy
// puts no limit on that traffic ("unlimited"; Dell KB 000186547 has it set
// so for upgrades only).
func PolicyUnlimited(p string) bool {
	return strings.EqualFold(strings.TrimSpace(p), "unlimited")
}

// SDSInstantMaintenance says whether an SDS is in (or entering) Instant
// Maintenance Mode: its data has one copy until it is back. A maintenance
// state with no maintenanceType sent counts too (3.0-3.5 have only instant
// maintenance). Protected maintenance keeps two copies: false.
func SDSInstantMaintenance(state, typ string) bool {
	if !SDSInMaintenance(state) || strings.Contains(strings.ToLower(state), "abort") {
		return false
	}
	t := strings.ToLower(strings.TrimSpace(typ))
	return !strings.Contains(t, "protected")
}

// CapStateBad: PowerFlex's own capacity state past its critical line.
func CapStateBad(state string) bool {
	l := strings.ToLower(strings.TrimSpace(state))
	return strings.Contains(l, "critical") || l == "full"
}

// CapStateHigh: past the high line, not the critical one.
func CapStateHigh(state string) bool {
	return strings.EqualFold(strings.TrimSpace(state), "high")
}
