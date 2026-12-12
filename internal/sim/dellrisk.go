package sim

// PowerFlex pool settings, SDS maintenance type and mapping limits in
// sansim (internal/sources/powerflex/risk.go, docs/diagnosis.md
// pf-volume-limit, pf-rebuild-unthrottled, pf-sds-maintenance; docs/checks.md
// pflex_rebuild_disabled, pflex_pool_critical, pflex_sds_instant_maint):
//
//   - every pool sends rebuildEnabled, rebalanceEnabled, the I/O priority
//     policies (Dell's defaults), capacityAlertHigh/CriticalThreshold (80, 90)
//     and capacityUsageState from its used share (pflexPoolKb);
//   - SDSs send maintenanceType; the one SDS dellgaps.go puts in
//     maintenance on system 0 is in protected maintenance.
//
// Faults (each changes what the gateway reports, nothing else; combine with
// -day bad where the VM must also be slow):
//
//	powerflex-volume-limit        system 0's volume 1: every mapping limitIops 1000, the volume at 97% of 1000 x its mappings, latency 8 ms
//	powerflex-rebuild-unthrottled the bad day's rebuilding 4.x system: rebuildIoPriorityPolicy unlimited
//	powerflex-rebuild-disabled    system 0's pool: rebuildEnabled false
//	powerflex-sds-maintenance     system 0's SDS in maintenance is in instant maintenance
//
// Added by wrapping the gateway's answers (pfRisk), like pfGaps; no new call.

import (
	"net/http"
	"strings"
)

const (
	FaultPFVolumeLimit = "powerflex-volume-limit"
	FaultPFRebuildUnl  = "powerflex-rebuild-unthrottled"
	FaultPFRebuildOff  = "powerflex-rebuild-disabled"
	FaultPFSDSMaint    = "powerflex-sds-maintenance"
	pfSimLimitIOPS     = 1000
)

func init() {
	FaultModes = append(FaultModes, FaultPFVolumeLimit, FaultPFRebuildUnl, FaultPFRebuildOff, FaultPFSDSMaint)
}

// pfRebuildUnlSystem: the first rebuilding (idx%4 == 2) system on the 4.x/3.x API.
func (e *Estate) pfRebuildUnlSystem() int {
	for i := 2; i < e.Scale.PowerFlex; i += 4 {
		if !e.PFIsGen2(i) {
			return i
		}
	}
	return -1
}

// pfRisk wraps system idx's gateway with the fields and faults above.
func (e *Estate) pfRisk(idx int, h http.Handler) http.Handler {
	return rewrite(h, func(p string) bool {
		switch p {
		case "/api/types/StoragePool/instances", "/api/types/Sds/instances":
			return true
		case "/api/types/Volume/instances", "/api/instances/querySelectedStatistics", "/api/types/Volume/instances/action/querySelectedStatistics":
			return idx == 0 && e.Fault(FaultPFVolumeLimit)
		}
		return false
	}, func(r *http.Request, v any) any {
		switch r.URL.Path {
		case "/api/types/StoragePool/instances":
			for _, x := range asList(v) {
				if m, ok := x.(map[string]any); ok {
					e.pfPoolSettings(idx, m)
				}
			}
		case "/api/types/Sds/instances":
			for _, x := range asList(v) {
				if m, ok := x.(map[string]any); ok {
					m["maintenanceType"] = "NoMaintenance"
					if st, _ := m["maintenanceState"].(string); st != "" && st != "NoMaintenance" {
						m["maintenanceType"] = "ProtectedMaintenance"
						if idx == 0 && e.Fault(FaultPFSDSMaint) {
							m["maintenanceType"] = "InstantMaintenance"
						}
					}
				}
			}
		case "/api/types/Volume/instances":
			for _, x := range asList(v) {
				m, ok := x.(map[string]any)
				if !ok || m["id"] != PFVolumeID(idx, 1) {
					continue
				}
				maps, _ := m["mappedSdcInfo"].([]any)
				for _, mp := range maps {
					if mm, ok := mp.(map[string]any); ok {
						mm["limitIops"], mm["limitBwInMbps"] = pfSimLimitIOPS, 0
						delete(mm, "bandwidthLimitInKbps")
					}
				}
			}
		case "/api/instances/querySelectedStatistics":
			if all, ok := v.(map[string]any); ok {
				if vols, ok := all["Volume"].(map[string]any); ok {
					e.pfLimitStats(idx, vols)
				}
			}
		default: // the per-type form: id -> props
			if vols, ok := v.(map[string]any); ok {
				e.pfLimitStats(idx, vols)
			}
		}
		return v
	})
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// pfPoolSettings adds the pool list's settings fields.
func (e *Estate) pfPoolSettings(idx int, m map[string]any) {
	m["rebuildEnabled"], m["rebalanceEnabled"] = true, true
	m["rebuildIoPriorityPolicy"], m["rebalanceIoPriorityPolicy"] = "limitNumOfConcurrentIos", "favorAppIos"
	m["capacityAlertHighThreshold"], m["capacityAlertCriticalThreshold"] = 80, 90
	id, _ := m["id"].(string)
	used, _ := pflexPoolKb(idx, id, "netCapacityInUseInKb")
	free, _ := pflexPoolKb(idx, id, "netUnusedCapacityInKb")
	state := "Normal"
	if used+free > 0 {
		switch pct := 100 * float64(used) / float64(used+free); {
		case pct >= 90:
			state = "Critical"
		case pct >= 80:
			state = "High"
		}
	}
	m["capacityUsageState"] = state
	if idx == 0 && e.Fault(FaultPFRebuildOff) {
		m["rebuildEnabled"] = false
	}
	if idx == e.pfRebuildUnlSystem() && e.Fault(FaultPFRebuildUnl) {
		m["rebuildIoPriorityPolicy"] = "unlimited"
	}
	if idx%3 == 0 { // a 3.6 gateway sends some of them as strings
		m["rebuildEnabled"] = strings.ToLower(strings.TrimSpace(toStr(m["rebuildEnabled"])))
	}
}

func toStr(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "true"
		}
		return "false"
	case string:
		return x
	}
	return ""
}

// pfLimitStats puts volume 1 at 97% of its limit on every mapping (read and
// write share it) with 8 ms latency.
func (e *Estate) pfLimitStats(idx int, vols map[string]any) {
	props, ok := vols[PFVolumeID(idx, 1)].(map[string]any)
	if !ok {
		return
	}
	n := 1 + len(e.pfESXiMaps(idx, 1, ""))                 // the Linux SDC and the ESXi ones
	per := int64(float64(pfSimLimitIOPS*n) * 0.97 / 2 * 5) // numOccured per 5-second window, per direction
	for p := range props {
		switch {
		case p == "userDataReadBwc" || p == "userDataWriteBwc":
			props[p] = map[string]any{"numOccured": per, "numSeconds": 5, "totalWeightInKb": per * 8}
		case strings.HasSuffix(p, "Latency"):
			props[p] = map[string]any{"numOccured": per, "numSeconds": 5, "totalWeightInKb": per * 8000}
		}
	}
}
