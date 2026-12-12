package demo

import (
	"fmt"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// pfRecovering are the case pools of the ESXi PowerFlex system that sit in
// protection domain PD-B, the one that is rebuilding (sds-07 to sds-12):
// those with a rebuild running or degraded data.
func (e *Estate) pfRecovering() map[string]bool {
	out := map[string]bool{}
	for _, p := range e.PFPools {
		if p.System == pfSystem && (p.RebuildMBs > 0 || p.Deg > 0) {
			out[p.Name] = true
		}
	}
	return out
}

// pfNodes gives every PowerFlex system its protection domains, SDSs, disks
// and pool health, for the SDS-down impact: PD-A is healthy (one SDS down is
// survivable), PD-B of the ESXi system holds the rebuild and degraded case
// pools (check first). Six SDSs per domain, one 1 TiB disk per pool each,
// 20% spare: just over one SDS.
func (e *Estate) pfNodes() {
	pfRecovering := e.pfRecovering()
	health := map[string]PFPool{}
	for i, p := range e.PFPools {
		if p.System == pfSystem && pfRecovering[p.Name] {
			e.PFPools[i].SDSBase = 6
		}
		health[p.System+"/"+p.Name] = e.PFPools[i]
	}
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
			// Raw is what the pool's usable capacity (the metrics' pool
			// capacity) needs: two copies plus the spare, on 6 SDSs with
			// pfDisksPerSDS disks each (WP8 F84: raw was 6 TB under 253 TB usable).
			raw := PFPoolRawBytes(inv.System, p.Name)
			diskKb := raw / (6 * pfDisksPerSDS) / 1024
			inv.Pools[i].Health = &powerflex.PoolHealth{RawBytes: 6 * pfDisksPerSDS * diskKb * 1024, DegradedBytes: int64(h.Deg * (1 << 30)), RebuildBps: int64(h.RebuildMBs * (1 << 20))}
			for s := 1; s <= 6; s++ {
				for d := 0; d < pfDisksPerSDS; d++ {
					inv.Devices = append(inv.Devices, powerflex.Device{ID: fmt.Sprintf("%s-%s-d%02d-%d", inv.SystemID, p.ID, base+s, d), Name: fmt.Sprintf("/dev/nvme%dn1", d),
						SDSID: fmt.Sprintf("%s-sds%02d", inv.SystemID, base+s), PoolID: p.ID, MaxKb: diskKb})
				}
			}
		}
	}
}

// pfDisksPerSDS: the disks each demo SDS gives a pool.
const pfDisksPerSDS = 8

// pfSpare is the demo pools' spare share (sparePercentage 20).
const pfSpare = 0.2

// PFPoolUsableBytes is a demo PowerFlex pool's usable (one copy, after the
// spare) capacity: sanset_powerflex_pool_capacity_bytes.
func PFPoolUsableBytes(system, pool string) float64 {
	return (100 + 200*frac(system+pool)) * (1 << 40)
}

// PFPoolRawBytes is the raw capacity behind it: both copies of the 2-copy
// mesh and the spare (usable = raw x (1 - spare) / 2, collector poolCapacity).
func PFPoolRawBytes(system, pool string) int64 {
	return int64(PFPoolUsableBytes(system, pool) * 2 / (1 - pfSpare))
}
