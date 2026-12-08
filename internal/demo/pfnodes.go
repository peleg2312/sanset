package demo

import (
	"fmt"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// pfRecovering are the case pools of the ESXi PowerFlex system that sit in
// protection domain PD-B, the one that is rebuilding (sds-07 to sds-12).
var pfRecovering = map[string]bool{"SP_REBUILD": true, "SP_DEGRADED": true}

// pfNodes gives every PowerFlex system its protection domains, SDSs, disks
// and pool health, for the SDS-down impact: PD-A is healthy (one SDS down is
// survivable), PD-B of the ESXi system holds the rebuild and degraded case
// pools (check first). Six SDSs per domain, one 1 TiB disk per pool each,
// 20% spare: just over one SDS.
func (e *Estate) pfNodes() {
	health := map[string]PFPool{}
	for i, p := range e.PFPools {
		if p.System == pfSystem && pfRecovering[p.Name] {
			e.PFPools[i].SDSBase = 6
		}
		health[p.System+"/"+p.Name] = e.PFPools[i]
	}
	const diskKb = int64(1) << 30 // 1 TiB
	for _, inv := range e.Inputs.PowerFlex {
		if len(inv.PDs) > 0 {
			continue
		}
		inv.PDs = []powerflex.ProtectionDomain{{ID: "pda", Name: "PD-A", State: "Active"}}
		recover := false
		for _, p := range inv.Pools {
			recover = recover || (inv.System == pfSystem && pfRecovering[p.Name])
		}
		if recover {
			inv.PDs = append(inv.PDs, powerflex.ProtectionDomain{ID: "pdb", Name: "PD-B", State: "Active"})
		}
		for _, pd := range inv.PDs {
			base := 0
			if pd.ID == "pdb" {
				base = 6
			}
			for s := 1; s <= 6; s++ {
				inv.SDSs = append(inv.SDSs, powerflex.SDS{ID: fmt.Sprintf("%s-sds%02d", inv.SystemID, base+s), Name: fmt.Sprintf("sds-%02d", base+s),
					PDID: pd.ID, State: "Normal", MDMConn: "Connected"})
			}
		}
		for i, p := range inv.Pools {
			pd, base := "pda", 0
			if inv.System == pfSystem && pfRecovering[p.Name] {
				pd, base = "pdb", 6
			}
			h := health[inv.System+"/"+p.Name]
			inv.Pools[i].PDID, inv.Pools[i].SparePct = pd, 20
			inv.Pools[i].Health = &powerflex.PoolHealth{RawBytes: 6 * diskKb * 1024, DegradedBytes: int64(h.Deg * (1 << 30)), RebuildBps: int64(h.RebuildMBs * (1 << 20))}
			for s := 1; s <= 6; s++ {
				inv.Devices = append(inv.Devices, powerflex.Device{ID: fmt.Sprintf("%s-%s-d%02d", inv.SystemID, p.ID, base+s), Name: "/dev/nvme0n1",
					SDSID: fmt.Sprintf("%s-sds%02d", inv.SystemID, base+s), PoolID: p.ID, MaxKb: diskKb})
			}
		}
	}
}
