package demo

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// idleVolumes adds the Reclaim page's "No I/O for 30 days" cases: storage
// that holds space but has had no I/O for a month, and some that has been
// quiet only since it was created a few days ago (too new to judge).
//
//	PowerMax  SG_MIGR_2023 (+ child SG_MIGR_2023_DATA)  3 x 2 TiB, still masked to a GEN cluster
//	PowerMax  SG_ORA_TEST_RDM                            2 x 1 TiB, an RDM of one VM
//	PowerMax  SG_DR_TEST                                 new, idle: too new
//	PowerFlex vol_old_sql_dump                           4 TiB, mapped to no SDC (ESXi system, else the first OpenShift one)
//	PowerFlex vol_new_staging                            new, idle: too new
//	NetApp    vol_legacy_erp / legacy_erp_lun01          1 TiB LUN, seen by nobody
//	NetApp    vol_old_share                              NAS volume, 2 TiB
//	NetApp    vol_ora_dr_mirror                          SnapMirror destination: idle by design, not listed
func (e *Estate) idleVolumes() {
	if e.Young == nil {
		e.Young = map[string]bool{}
	}
	if len(e.Inputs.PowerMax) == 0 || len(e.Arrays) < 6 {
		return
	}
	arr := func(id string) *unisphere.ArrayInventory {
		for _, inv := range e.Inputs.PowerMax {
			for i := range inv.Arrays {
				if inv.Arrays[i].Array == id {
					return &inv.Arrays[i]
				}
			}
		}
		return nil
	}
	seq := 0
	dev := func(array string, size int64, sgs ...string) string {
		seq++
		id := fmt.Sprintf("%05X", 0xE0000+seq)
		naa := pmaxNAA(array, id, fmt.Sprintf("naa.60000970000%s5330%s", array[len(array)-7:], strings.ToLower(fmt.Sprintf("%010X", 0xE0000+seq))))
		ai := arr(array)
		ai.Volumes = append(ai.Volumes, unisphere.Volume{ID: id, NAA: naa, SizeBytes: size, SGs: sgs})
		return naa
	}
	group := func(array, name string) {
		e.Groups = append(e.Groups, GroupInfo{Array: array, Name: name, Base: 0.3}) // IOPS 0
	}

	// A migration's old group, still masked to the hosts of a GEN cluster.
	a := e.Arrays[3]
	var migr []string
	for i := 0; i < 3; i++ {
		migr = append(migr, dev(a, 2<<40, "SG_MIGR_2023", "SG_MIGR_2023_DATA"))
	}
	group(a, "SG_MIGR_2023")
	group(a, "SG_MIGR_2023_DATA")
	if ex := e.Exports; len(ex) > 0 {
		for _, x := range ex {
			var names []string
			for n, h := range x.ESX {
				if strings.HasPrefix(h.Cluster, "GEN") {
					names = append(names, n)
				}
			}
			if len(names) == 0 {
				continue
			}
			sort.Strings(names)
			cl := x.ESX[names[0]].Cluster
			for _, n := range names {
				if h := x.ESX[n]; h.Cluster == cl {
					h.LUNs = append(h.LUNs, migr...)
					x.ESX[n] = h
				}
			}
			break
		}
	}

	// A test RDM nobody reads: one VM still has it.
	b := e.Arrays[5]
	rdm := []string{dev(b, 1<<40, "SG_ORA_TEST_RDM"), dev(b, 1<<40, "SG_ORA_TEST_RDM")}
	group(b, "SG_ORA_TEST_RDM")
	if e.idleNAA == nil {
		e.idleNAA = map[string]bool{}
	}
	for _, n := range rdm {
		e.idleNAA[strings.ToLower(n)] = true // the VM sends it nothing (vmload.go)
	}
	inCase := map[string]bool{}
	for _, sc := range e.Scenarios {
		inCase[sc.VC+"/"+sc.VM] = true
	}
	for _, x := range e.Exports {
		var names []string
		for n, v := range x.VMs {
			if genVM.MatchString(n) && v.Hostname != "" && !inCase[x.VC+"/"+n] { // a plain GEN VM, not a diagnosis case
				names = append(names, n)
			}
		}
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		v := x.VMs[names[0]]
		v.NAAs = append(v.NAAs, rdm...)
		x.VMs[names[0]] = v
		h := x.ESX[v.Hostname]
		h.LUNs = append(h.LUNs, rdm...)
		x.ESX[v.Hostname] = h
		break
	}

	// Created last week for a DR test, not used yet: too new to judge.
	dev(b, 512<<30, "SG_DR_TEST")
	group(b, "SG_DR_TEST")
	e.Young["SG_DR_TEST"] = true

	// PowerFlex: an old dump volume mapped nowhere, and a new staging volume.
	// On the ESXi system when the estate has one, else the first OpenShift one.
	pf := e.pfInv
	if pf == nil || len(pf.Pools) == 0 || !slices.Contains(e.Inputs.PowerFlex, pf) {
		pf = nil
		if len(e.Inputs.PowerFlex) > 0 {
			pf = e.Inputs.PowerFlex[0]
		}
	}
	if pf != nil && len(pf.Pools) > 0 {
		for _, v := range []struct {
			name  string
			size  int64
			young bool
		}{{"vol_old_sql_dump", 4 << 40, false}, {"vol_new_staging", 1 << 40, true}} {
			pf.Volumes = append(pf.Volumes, powerflex.Volume{ID: fmt.Sprintf("%08x%08x", h32("idle"), h32(v.name)), Name: v.name,
				SizeInKb: v.size >> 10, PoolID: pf.Pools[0].ID, VolumeType: "ThinProvisioned"})
			e.PFCaseVols = append(e.PFCaseVols, PFVolume{System: pf.System, Pool: pf.Pools[0].Name, Name: v.name, Base: 0.3})
			e.Young[v.name] = v.young
		}
	}

	// NetApp: a LUN of a retired ERP and an old NAS share.
	nav := func(name string, v NAVol, luns ...int64) {
		v.Cluster, v.SVM, v.Volume, v.Type, v.AutosizeMode, v.Policy, v.Idle = "ntap-02", "svm_app", name, "rw", "off", "default", true
		v.Node = []string{"ntap-02-01", "ntap-02-02"}[h32(name)%2]
		v.Aggr = "aggr1_" + strings.TrimPrefix(v.Node, "ntap-02-")
		for i, s := range luns {
			v.LUNs = append(v.LUNs, NASizeLUN{fmt.Sprintf("%s_lun%02d", strings.TrimPrefix(name, "vol_"), i+1), s, s * 7 / 10})
		}
		e.NAVols = append(e.NAVols, v)
	}
	nav("vol_legacy_erp", NAVol{Size: 1200 << 30}, 1<<40)
	nav("vol_old_share", NAVol{Size: 2 << 40, Used: 1300 << 30})
	for i := range e.NAVols {
		if e.NAVols[i].Type == "dp" {
			e.NAVols[i].Idle = true // a SnapMirror destination gets no client I/O
		}
	}
}

var genVM = regexp.MustCompile(`^app-\d{4}$`)

// naSerial is the demo's ONTAP serial (hex) for a LUN, as lun_labels{serial_hex} has it.
func naSerial(lun string) string { return fmt.Sprintf("%x", fmt.Sprintf("80Kd%08X", h32(lun))) }
