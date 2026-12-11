package demo

import (
	"fmt"
	"slices"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// Reclaim cases (docs/capacity.md). None of them may show as safe:
//
//	0FF01, 0FF02 on the first array      in no storage group, no host    -> check first (SRDF read per SG)
//	an orphan in SG_EXCH_02              hosts see it, SRDF suspended    -> replicated
//	an orphan with an OpenShift PV       hosts see it, PV erp/legacy-0   -> OpenShift, not unused
//	vol_old_migration and its snapshot   PowerFlex, mapped nowhere       -> check first (replication not read, snapshot)
//	DS shared by two vCenters            VMs in one, empty in the other  -> not a candidate
//	DS_SHARED_EMPTY in two vCenters      empty in both                   -> one candidate, sized once
//
// Every PowerMax device and ESXi PowerFlex volume also gets the space it
// holds (allocated), so the page leads with the space that comes back.
func (e *Estate) reclaimCases() {
	arr := map[string]*unisphere.ArrayInventory{}
	for _, inv := range e.Inputs.PowerMax {
		for i := range inv.Arrays {
			arr[inv.Arrays[i].Array] = &inv.Arrays[i]
		}
	}
	seq := 0
	newDev := func(array, sg string, size int64, name string) string {
		seq++
		id := fmt.Sprintf("0FF%02X", seq)
		naa := pmaxNAA(array, id, fmt.Sprintf("naa.60000970000%s5377%010x", array[len(array)-7:], seq))
		v := unisphere.Volume{ID: id, Name: name, NAA: naa, SizeBytes: size}
		if sg != "" {
			v.SGs = []string{sg}
		}
		arr[array].Volumes = append(arr[array].Volumes, v)
		return naa
	}
	see := func(ex *kuparashit.Export, host, naa string) {
		h := ex.ESX[host]
		h.LUNs = append(h.LUNs, naa)
		ex.ESX[host] = h
	}
	if len(e.Arrays) == 0 || len(e.Exports) == 0 {
		return
	}
	a0 := e.Arrays[0]
	newDev(a0, "", 50<<30, "")
	newDev(a0, "", 200<<30, "old_db_clone")

	// Hosts by the storage groups of the devices they see.
	sgOf := map[string]string{}
	for a, ai := range arr {
		for _, v := range ai.Volumes {
			if len(v.SGs) > 0 {
				sgOf[v.NAA] = a + "/" + v.SGs[0]
			}
		}
	}
	hostsOf := func(sg string) (*kuparashit.Export, []string) {
		for _, ex := range e.Exports {
			var hs []string
			for _, h := range sortedKeys(ex.ESX) {
				for _, n := range ex.ESX[h].LUNs {
					if strings.HasSuffix(sgOf[n], "/"+sg) {
						hs = append(hs, h)
						break
					}
				}
			}
			if len(hs) > 0 {
				return ex, hs
			}
		}
		return nil, nil
	}
	if ex, hs := hostsOf("SG_EXCH_02"); ex != nil {
		a := ""
		for _, s := range e.SRDF {
			if s.SG == "SG_EXCH_02" {
				a = s.Array
			}
		}
		if a != "" {
			naa := newDev(a, "SG_EXCH_02", 500<<30, "exch_old_log")
			for _, h := range hs {
				see(ex, h, naa)
			}
		}
	}
	// An orphan that OpenShift uses: the bare-metal nodes share the group.
	if len(e.Inputs.OpenShift) > 0 {
		ex := e.Exports[0]
		h := sortedKeys(ex.ESX)[0]
		a := ""
		for _, n := range ex.ESX[h].LUNs {
			if s := sgOf[n]; s != "" {
				a = s[:strings.Index(s, "/")]
				break
			}
		}
		if a != "" {
			naa := newDev(a, "SG_ERP_LEGACY", 300<<30, "erp_legacy")
			see(ex, h, naa)
			inv := e.Inputs.OpenShift[0]
			inv.PVs = append(inv.PVs, ocp.PV{Name: "pv-erp-legacy-0", Claim: "erp/legacy-0", StorageClass: "fc-static", Driver: "fc",
				SizeBytes: 300 << 30, Phase: "Bound", NAA: naa, Pods: []string{"erp/legacy-db-0"}})
		}
	}

	// Datastores on one device in two vCenters.
	if len(e.Exports) > 1 {
		x, y := e.Exports[0], e.Exports[1]
		hx, hy := sortedKeys(x.ESX)[0], sortedKeys(y.ESX)[0]
		used := ""
		for _, n := range sortedKeys(x.VMs) {
			if d := x.VMs[n].Datastore; d != "" && x.DS[d].NAA != "" {
				used = d
				break
			}
		}
		if used != "" {
			naa := x.DS[used].NAA
			y.DS[used+"_"+x.VC] = datastore(naa, int64(x.DS[used].Size))
			see(y, hy, naa)
		}
		naa := newDev(a0, "SG_SHARED_DS", 2<<40, "DS_SHARED_EMPTY")
		x.DS["DS_SHARED_EMPTY"] = datastore(naa, 2<<40)
		y.DS["DS_SHARED_EMPTY"] = datastore(naa, 2<<40)
		see(x, hx, naa)
		see(y, hy, naa)
	}

	// Allocated space: 10% to 80% of each device.
	for _, ai := range arr {
		for i := range ai.Volumes {
			v := &ai.Volumes[i]
			b := v.SizeBytes * int64(10+h32(v.NAA)%71) / 100
			v.AllocBytes = &b
		}
	}
	// PowerFlex: a volume left from a migration and its snapshot, both mapped
	// nowhere; each ESXi volume alone in its VTree, so its space is known.
	pf := e.pfInv
	if !slices.Contains(e.Inputs.PowerFlex, pf) {
		pf = nil
		if len(e.Inputs.PowerFlex) > 0 {
			pf = e.Inputs.PowerFlex[0]
		}
	}
	if pf != nil && len(pf.Pools) > 0 {
		for i := range pf.Volumes {
			v := &pf.Volumes[i]
			v.VTree = "77" + v.ID[2:]
			b := v.SizeInKb * 1024 * int64(20+h32(v.ID)%60) / 100
			v.AllocBytes = &b
		}
		base := fmt.Sprintf("%08x%08x", h32("esx"), h32("old_migration"))
		snap := fmt.Sprintf("%08x%08x", h32("esx"), h32("old_migration_snap1"))
		pf.Volumes = append(pf.Volumes,
			powerflex.Volume{ID: base, Name: "vol_old_migration", SizeInKb: 2 << 30, PoolID: pf.Pools[0].ID, VolumeType: "ThinProvisioned", VTree: "77" + base[2:]},
			powerflex.Volume{ID: snap, Name: "vol_old_migration_snap1", SizeInKb: 2 << 30, PoolID: pf.Pools[0].ID, VolumeType: "Snapshot", Ancestor: base, VTree: "77" + base[2:]})
		// Fault: a volume ESXi hosts still see whose SDC mappings were
		// removed by mistake. A risk, not free space.
		if len(e.Exports) > 0 && len(e.Exports[0].ESX) > 0 {
			lost := fmt.Sprintf("%08x%08x", h32("esx"), h32("lost_mapping"))
			pf.Volumes = append(pf.Volumes, powerflex.Volume{ID: lost, Name: "vol_lost_mapping", SizeInKb: 1 << 30, PoolID: pf.Pools[0].ID, VolumeType: "ThinProvisioned", VTree: "77" + lost[2:]})
			ex := e.Exports[0]
			name := sortedKeys(ex.ESX)[0]
			h := ex.ESX[name]
			h.LUNs = append(h.LUNs, "eui."+pf.SystemID+lost)
			ex.ESX[name] = h
		}
	}
}
