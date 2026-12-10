package topology

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
)

// Facets are the options of the list filters (vCenter, array, cluster), each
// counted with the other filters applied: pick an array and the vCenters list
// only those whose hosts see it; pick a vCenter and the arrays list only
// those its hosts use (docs/ui-filters.md).
type Facets struct {
	VCenters []FacetVC
	Arrays   []FacetArray
	Clusters []FacetCluster
}

// FacetVC is one vCenter option: its VMs, hosts and the LUNs its hosts see, under the other filters.
type FacetVC struct {
	Name             string
	VMs, Hosts, LUNs int
}

// FacetArray is one array option (PowerMax, NetApp cluster or PowerFlex
// system) with its LUNs and the VMs whose paths reach it, under the other filters.
type FacetArray struct {
	Name, Platform string
	LUNs, VMs      int
}

// FacetCluster is one compute cluster option and its VMs and hosts under the other filters.
type FacetCluster struct {
	VC, Name   string
	VMs, Hosts int
}

// FacetFilter is the filters the options are counted under ("" = any).
type FacetFilter struct{ VC, Array, Cluster, Site string }

// FacetTable is the vCenter x cluster x array counts of one snapshot, built
// once (one pass over vm_paths and one over host_luns) and then filtered in
// memory for every combination of filters.
type FacetTable struct {
	arrays []FacetArray // name and platform; LUNs unused
	cells  []facetCell
	luns   map[lunCellKey]int
}

// facetCell is one compute cluster of one vCenter ("" cluster: VMs and
// hosts in none), with its VMs and hosts in total and per array they reach.
type facetCell struct {
	vc, cluster, site string
	vms, hosts        int
	hasHosts          bool        // a real cluster with hosts (the cluster option list)
	arrVMs, arrHosts  map[int]int // array index -> VMs whose path reaches it, hosts that see a LUN on it
}

// lunCellKey counts distinct LUNs: per array (-1: none known) and LUN site, at three levels:
// every LUN (vc == allLevel), the LUNs some host of a vCenter sees (cluster
// == vcLevel), and those some host of one cluster sees.
type lunCellKey struct {
	vc, cluster, lsite string
	arr                int
}

const (
	allLevel = "\x00all"
	vcLevel  = "\x00vc"
)

// FacetTable reads the counts. At full scale it reads every vm_paths and
// host_luns row once (~1.3M), so the API keeps one per snapshot.
func (s *Snapshot) FacetTable(ctx context.Context) (*FacetTable, error) {
	ft := &FacetTable{luns: map[lunCellKey]int{}}
	// Arrays and every LUN's array index.
	arrIdx := map[string]int{}
	lunArr := map[int64]int{}
	lunSite := map[int64]string{}
	snapLUN := map[int64]bool{} // PowerFlex snapshots: their VMs and hosts count, they are not LUNs
	err := s.each(ctx, `SELECT l.id, l.id IN `+snapLUNs+`, CASE WHEN l.pm_array != '' THEN l.pm_array ELSE l.sys END,
  CASE WHEN l.pm_array != '' THEN 'powermax' WHEN EXISTS (SELECT 1 FROM ontap_luns o WHERE o.lun_id = l.id) THEN 'netapp' ELSE 'powerflex' END, l.site
FROM luns l`, func(r *sql.Rows) error {
		var id int64
		var snap bool
		var a, p, site string
		if err := r.Scan(&id, &snap, &a, &p, &site); err != nil {
			return err
		}
		i, ok := arrIdx[a]
		if a == "" {
			i, ok = -1, true // on no known array: counted for the vCenters' LUNs only
		}
		if !ok {
			i = len(ft.arrays)
			arrIdx[a] = i
			ft.arrays = append(ft.arrays, FacetArray{Name: a, Platform: p})
		}
		lunArr[id], lunSite[id] = i, site
		if snap {
			snapLUN[id] = true
			return nil
		}
		ft.luns[lunCellKey{allLevel, "", site, i}]++
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Cells: (vCenter, cluster) with VMs and hosts.
	type ck struct {
		vc      int64
		cluster string
	}
	cellOf := map[ck]int{}
	cell := func(vc int64, vcName, site, cluster string) int {
		k := ck{vc, cluster}
		if i, ok := cellOf[k]; ok {
			return i
		}
		cellOf[k] = len(ft.cells)
		ft.cells = append(ft.cells, facetCell{vc: vcName, cluster: cluster, site: site, arrVMs: map[int]int{}, arrHosts: map[int]int{}})
		return len(ft.cells) - 1
	}
	hostCell := map[int64]int{}
	err = s.each(ctx, `SELECT h.id, h.vc_id, c.name, c.site, COALESCE(h.cluster,'') FROM hosts h JOIN vcenters c ON c.id = h.vc_id`, func(r *sql.Rows) error {
		var id, vc int64
		var name, site, cl string
		if err := r.Scan(&id, &vc, &name, &site, &cl); err != nil {
			return err
		}
		i := cell(vc, name, site, cl)
		ft.cells[i].hosts++
		ft.cells[i].hasHosts = ft.cells[i].hasHosts || cl != ""
		hostCell[id] = i
		return nil
	})
	if err != nil {
		return nil, err
	}
	vmCell := map[int64]int{}
	err = s.each(ctx, `SELECT v.id, v.vc_id, c.name, c.site, v.cluster FROM vms v JOIN vcenters c ON c.id = v.vc_id`, func(r *sql.Rows) error {
		var id, vc int64
		var name, site, cl string
		if err := r.Scan(&id, &vc, &name, &site, &cl); err != nil {
			return err
		}
		i := cell(vc, name, site, cl)
		ft.cells[i].vms++
		vmCell[id] = i
		return nil
	})
	if err != nil {
		return nil, err
	}

	// VMs per array: vm_paths in primary key order, so a VM's rows are together.
	cur, seen := int64(-1), map[int]bool{}
	err = s.each(ctx, `SELECT vm_id, lun_id FROM vm_paths ORDER BY vm_id`, func(r *sql.Rows) error {
		var vm, lun int64
		if err := r.Scan(&vm, &lun); err != nil {
			return err
		}
		if vm != cur {
			cur = vm
			clear(seen)
		}
		a, ok := lunArr[lun]
		if !ok || seen[a] {
			return nil
		}
		seen[a] = true
		if c, ok := vmCell[vm]; ok {
			ft.cells[c].arrVMs[a]++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// LUNs per vCenter and cluster, and hosts per array: host_luns in primary
	// key order (lun_id first), so a LUN's hosts are together.
	hostArr := map[int64]map[int]bool{}
	curLUN := int64(-1)
	var curArr int
	var curSite string
	curOK, curSnap := false, false
	keys := map[lunCellKey]bool{}
	flush := func() {
		for k := range keys {
			ft.luns[k]++
		}
		clear(keys)
	}
	err = s.each(ctx, `SELECT lun_id, host_id FROM host_luns ORDER BY lun_id`, func(r *sql.Rows) error {
		var lun, host int64
		if err := r.Scan(&lun, &host); err != nil {
			return err
		}
		if lun != curLUN {
			flush()
			curLUN = lun
			curArr, curOK = lunArr[lun]
			curSite = lunSite[lun]
			curSnap = snapLUN[lun]
		}
		if !curOK {
			return nil
		}
		c, ok := hostCell[host]
		if !ok {
			return nil
		}
		cl := ft.cells[c]
		if !curSnap {
			keys[lunCellKey{cl.vc, vcLevel, curSite, curArr}] = true
			keys[lunCellKey{cl.vc, cl.cluster, curSite, curArr}] = true
		}
		ha := hostArr[host]
		if ha == nil {
			ha = map[int]bool{}
			hostArr[host] = ha
		}
		ha[curArr] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	flush()
	for h, as := range hostArr {
		for a := range as {
			ft.cells[hostCell[h]].arrHosts[a]++
		}
	}
	return ft, nil
}

// Filter answers the options under f: each list counted with the other
// filters only (the vCenters with the array and cluster, and so on).
// Options with nothing under the filters are left out.
func (ft *FacetTable) Filter(f FacetFilter) Facets {
	arr := -1
	if f.Array != "" {
		arr = -2 // an unknown array matches nothing
		for i, a := range ft.arrays {
			if a.Name == f.Array {
				arr = i
			}
		}
	}
	type vcN struct{ vms, hosts int }
	vcs := map[string]*vcN{}
	var clusters []FacetCluster
	arrVMs := make([]int, len(ft.arrays))
	for _, c := range ft.cells {
		if f.Site != "" && c.site != f.Site {
			continue
		}
		vms, hosts := c.vms, c.hosts
		if arr != -1 {
			vms, hosts = c.arrVMs[arr], c.arrHosts[arr]
		}
		// Arrays' VMs: with the vCenter and cluster.
		if (f.VC == "" || c.vc == f.VC) && (f.Cluster == "" || c.cluster == f.Cluster) {
			for a, n := range c.arrVMs {
				if a >= 0 { // -1: LUNs on no known array
					arrVMs[a] += n
				}
			}
		}
		// vCenters: with the array and cluster.
		if f.Cluster == "" || c.cluster == f.Cluster {
			n := vcs[c.vc]
			if n == nil {
				n = &vcN{}
				vcs[c.vc] = n
			}
			n.vms += vms
			n.hosts += hosts
		}
		// Clusters: with the vCenter and array.
		if c.hasHosts && (f.VC == "" || c.vc == f.VC) && (vms > 0 || hosts > 0 || arr == -1) {
			clusters = append(clusters, FacetCluster{VC: c.vc, Name: c.cluster, VMs: vms, Hosts: hosts})
		}
	}
	out := Facets{VCenters: []FacetVC{}, Arrays: []FacetArray{}, Clusters: clusters}
	if out.Clusters == nil {
		out.Clusters = []FacetCluster{}
	}
	// Arrays (with the vCenter and cluster) and each vCenter's LUNs (with the array and cluster).
	lunN := make([]int, len(ft.arrays))
	vcLUNs := map[string]int{}
	for k, n := range ft.luns {
		if f.Site != "" && k.lsite != f.Site {
			continue
		}
		if k.vc != allLevel && (arr == -1 || k.arr == arr) &&
			((f.Cluster == "" && k.cluster == vcLevel) || (f.Cluster != "" && k.cluster == f.Cluster)) {
			vcLUNs[k.vc] += n
		}
		if k.arr < 0 {
			continue
		}
		switch {
		case f.Cluster != "":
			if k.vc == allLevel || k.cluster != f.Cluster || (f.VC != "" && k.vc != f.VC) {
				continue
			}
		case f.VC != "":
			if k.vc != f.VC || k.cluster != vcLevel {
				continue
			}
		default:
			if k.vc != allLevel {
				continue
			}
		}
		lunN[k.arr] += n
	}
	for name, n := range vcs {
		if n.vms > 0 || n.hosts > 0 {
			out.VCenters = append(out.VCenters, FacetVC{Name: name, VMs: n.vms, Hosts: n.hosts, LUNs: vcLUNs[name]})
		}
	}
	for i, a := range ft.arrays {
		if lunN[i] > 0 || arrVMs[i] > 0 {
			out.Arrays = append(out.Arrays, FacetArray{Name: a.Name, Platform: a.Platform, LUNs: lunN[i], VMs: arrVMs[i]})
		}
	}
	slices.SortFunc(out.VCenters, func(a, b FacetVC) int { return natural(a.Name, b.Name) })
	slices.SortFunc(out.Arrays, func(a, b FacetArray) int {
		return cmp.Or(cmp.Compare(platformOrder[a.Platform], platformOrder[b.Platform]), natural(a.Name, b.Name))
	})
	slices.SortFunc(out.Clusters, func(a, b FacetCluster) int { return cmp.Or(natural(a.VC, b.VC), natural(a.Name, b.Name)) })
	return out
}

// natural compares names with numbers in number order (vc2 before vc10).
func natural(a, b string) int {
	for a != "" && b != "" {
		da, db := digits(a), digits(b)
		if da > 0 && db > 0 {
			na, nb := strings.TrimLeft(a[:da], "0"), strings.TrimLeft(b[:db], "0")
			if c := cmp.Or(cmp.Compare(len(na), len(nb)), cmp.Compare(na, nb)); c != 0 {
				return c
			}
			a, b = a[da:], b[db:]
			continue
		}
		if c := cmp.Compare(a[0], b[0]); c != 0 {
			return c
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

func digits(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i
}

// platformOrder lists PowerMax arrays first, then NetApp clusters, then PowerFlex systems.
var platformOrder = map[string]int{"powermax": 0, "netapp": 1, "powerflex": 2}
