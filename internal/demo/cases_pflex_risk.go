package demo

// PowerFlex settings and maintenance, SRDF/Metro witness (internal/api/
// diagnose_pflex_risk.go, internal/topology/checks_dell_risk.go):
//
//	pf-volume-limit         its volume's mapping caps its host at the volume's usual IOPS (cases.go pfLimit)
//	pf-rebuild-unthrottled  its pool rebuilds (PD-B) with rebuildIoPriorityPolicy unlimited
//	pf-sds-maintenance      its pool on a protection domain of its own (PD-M, sds-13 to sds-18), sds-15 in instant maintenance
//
// Every pool sends Dell's default policies and 80/90 % capacity lines. Health
// check plants, on pools and groups no case uses: rebuild off on one OpenShift
// pool, the fullest other pool past a critical line set lower, SRDF/Metro pairs
// on bias (no witness) and with a lost witness.

import (
	"fmt"
	"math"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

const pfMaintSDS = "sds-15" // the SDS in instant maintenance (PD-M)

// pfCasePool: the pool of the PowerFlex case with this code ("" = none).
func (e *Estate) pfCasePool(code string) string {
	for _, cv := range e.PFCaseVols {
		if cv.Case == code {
			return cv.Pool
		}
	}
	return ""
}

// pfRiskCases plants the settings (after pfNodes and dellGapCases).
func (e *Estate) pfRiskCases() {
	unl, maint := e.pfCasePool("pf-rebuild-unthrottled"), e.pfCasePool("pf-sds-maintenance")
	casePools := map[string]bool{}
	for _, cv := range e.PFCaseVols {
		casePools[cv.System+"/"+cv.Pool] = true
	}
	type cand struct {
		inv *powerflex.Inventory
		i   int
		pct float64
	}
	var fullest *cand
	rebuildOff := false
	for _, inv := range e.Inputs.PowerFlex {
		for i := range inv.Pools {
			p := &inv.Pools[i]
			on, high, crit := true, 80, 90
			used := math.Round(1000*(0.4+0.4*frac(p.Name+inv.System+"u"))) / 10
			st := &powerflex.PoolSettings{RebuildEnabled: &on, RebalanceEnabled: &on, RebuildPolicy: "limitNumOfConcurrentIos",
				RebalancePolicy: "favorAppIos", CapHighPct: &high, CapCritPct: &crit, CapState: "Normal"}
			if used >= 80 {
				st.CapState = "High"
			}
			if inv.System == pfSystem && p.Name == unl {
				st.RebuildPolicy = "unlimited"
			}
			if !casePools[inv.System+"/"+p.Name] && inv.System != pfSystem {
				if !rebuildOff {
					off := false
					st.RebuildEnabled, rebuildOff = &off, true // left off after maintenance
				} else if fullest == nil || used > fullest.pct {
					fullest = &cand{inv, i, used}
				}
			}
			p.Settings = st
			if p.Health == nil {
				p.Health = &powerflex.PoolHealth{}
			}
			p.Health.UsedPct = &used
		}
	}
	if fullest != nil { // a critical line set at 85% of what the pool holds now
		p := &fullest.inv.Pools[fullest.i]
		crit, high := int(math.Floor(fullest.pct))-3, int(math.Floor(fullest.pct))-13
		p.Settings.CapCritPct, p.Settings.CapHighPct, p.Settings.CapState = &crit, &high, "Critical"
	}
	for _, inv := range e.Inputs.PowerFlex {
		for i := range inv.SDSs {
			s := &inv.SDSs[i]
			s.MaintenanceType = "NoMaintenance"
			if powerflex.SDSInMaintenance(s.Maintenance) {
				s.MaintenanceType = "ProtectedMaintenance" // the firmware upgrade (dellgaps.go): two copies kept
			}
		}
		if inv.System == pfSystem && maint != "" {
			e.pfMaintDomain(inv, maint)
		}
	}
	e.metroCases()
}

// pfMaintDomain moves the case pool to protection domain PD-M with six SDSs
// of its own, one of them in instant maintenance.
func (e *Estate) pfMaintDomain(inv *powerflex.Inventory, pool string) {
	pid := ""
	for i := range inv.Pools {
		if inv.Pools[i].Name == pool {
			inv.Pools[i].PDID, pid = "pdm", inv.Pools[i].ID
		}
	}
	if pid == "" {
		return
	}
	inv.PDs = append(inv.PDs, powerflex.ProtectionDomain{ID: "pdm", Name: "PD-M", State: "Active"})
	const base = 12
	ver := "R4_6.0.0"
	for s := 1; s <= 6; s++ {
		x := powerflex.SDS{ID: fmt.Sprintf("%s-sds%02d", inv.SystemID, base+s), Name: fmt.Sprintf("sds-%02d", base+s), PDID: "pdm",
			State: "Normal", MDMConn: "Connected", Maintenance: "NoMaintenance", MaintenanceType: "NoMaintenance", Version: ver}
		if x.Name == pfMaintSDS {
			x.Maintenance, x.MaintenanceType = "InMaintenance", "InstantMaintenance"
		}
		inv.SDSs = append(inv.SDSs, x)
	}
	for i := range inv.Devices {
		d := &inv.Devices[i]
		if d.PoolID != pid {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(d.SDSID[strings.LastIndex(d.SDSID, "-sds")+4:], "%d", &n); err == nil {
			d.SDSID = fmt.Sprintf("%s-sds%02d", inv.SystemID, base+n)
		}
	}
	for i := range e.PFPools {
		if e.PFPools[i].System == pfSystem && e.PFPools[i].Name == pool {
			e.PFPools[i].SDSBase = base
		}
	}
}

// metroCases: SRDF/Metro pairs on bias, on the second and third arrays'
// first masked storage groups (no case uses their RDF groups 40 and 41).
func (e *Estate) metroCases() {
	plant := map[string]unisphere.MetroPair{}
	if len(e.Arrays) > 3 {
		plant[e.Arrays[1]] = unisphere.MetroPair{Group: 40, RemoteArray: e.Arrays[2], State: "ActiveBias", Risk: "witness-lost"}
		plant[e.Arrays[3]] = unisphere.MetroPair{Group: 41, RemoteArray: e.Arrays[2], State: "ActiveBias", Risk: "bias"}
	}
	for _, inv := range e.Inputs.PowerMax {
		for ai := range inv.Arrays {
			a := &inv.Arrays[ai]
			m, ok := plant[a.Array]
			if !ok || a.Masking == nil || len(a.Masking.Views) == 0 {
				continue
			}
			m.SG = a.Masking.Views[0].SG
			a.Metro = append(a.Metro, m)
		}
	}
}
