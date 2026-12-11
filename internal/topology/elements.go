package topology

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

// Elements is every VM and OpenShift PV with the SAN path elements its
// storage runs through, for incident grouping (internal/incidents): element
// keys are "kind:value", the same words the change history uses for refs:
//
//	vm:vc/name  host:vc/name  cluster:vc/cluster  vcenter:vc  ds:vc/name
//	lun:naa  sg:array/sg  director:array/FA-1D  array:id
//	pfvol:system/volume  pfpool:system/pool  pfsystem:system
//	navol:cluster/svm/volume  aggr:cluster/aggr  ontap:cluster
//	port:switch/port  switch:name  fabric:A  fi:domain/A
//	pv:cluster/name  ocp:cluster
//
// Read-only queries on the snapshot (no schema change); built once per
// snapshot by the caller's cache, a few seconds and a few MB at full scale.
type Elements struct {
	names []string
	id    map[string]int32
	VMs   []ElemVM
	PVs   []string // cluster/name
	pvIdx map[string]int32
	// per element: the VMs and PVs on it
	vmsOn [][]int32
	pvsOn [][]int32
	// elements of each VM, PV, host and LUN
	vmEl, pvEl [][]int32
	hostEl     map[string][]int32 // vc/host
	lunEl      map[string][]int32 // naa
	vmByName   map[string][]int32 // name -> VMs (any vCenter)
	// up: each element's broader elements on the SAN path (a port's switch,
	// a switch's fabric, a group's array, a pool's system, a host's cluster).
	up map[string][]string
	// targets: switch ports where an array target logs in (a PowerMax FE
	// port, an ONTAP FC LIF) -> what is attached ("PowerMax 000197900745
	// FA-3D:4"), from the fabric logins (FLOGI).
	targets map[string]string
}

// ElemVM is one VM of the index.
type ElemVM struct{ VC, Name, Host string }

func (e *Elements) link(child string, parents ...string) {
	for _, p := range parents {
		if p != "" && !slices.Contains(e.up[child], p) {
			e.up[child] = append(e.up[child], p)
		}
	}
}

// Up is the element and every broader element above it on the SAN path
// (port -> switch -> fabric, storage group -> directors -> array, ...),
// without what lies below or beside it.
func (e *Elements) Up(elem string) []string {
	seen := map[string]bool{elem: true}
	out := []string{elem}
	for i := 0; i < len(out); i++ {
		for _, p := range e.up[out[i]] {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	slices.Sort(out)
	return out
}

func (e *Elements) intern(k string) int32 {
	if i, ok := e.id[k]; ok {
		return i
	}
	i := int32(len(e.names))
	e.names = append(e.names, k)
	e.id[k] = i
	e.vmsOn = append(e.vmsOn, nil)
	e.pvsOn = append(e.pvsOn, nil)
	return i
}

func (e *Elements) strs(ids []int32) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = e.names[id]
	}
	slices.Sort(out)
	return out
}

func set(ids []int32) []int32 {
	slices.Sort(ids)
	return slices.Compact(ids)
}

// ElementIndex reads the index.
func (s *Snapshot) ElementIndex(ctx context.Context) (*Elements, error) {
	e := &Elements{id: map[string]int32{}, hostEl: map[string][]int32{}, lunEl: map[string][]int32{}, vmByName: map[string][]int32{}, pvIdx: map[string]int32{}, up: map[string][]string{}}
	add := func(dst *[]int32, keys ...string) {
		for _, k := range keys {
			*dst = append(*dst, e.intern(k))
		}
	}
	// Hosts: cluster, vCenter, fabric ports and switches of their HBAs, FI.
	hostID := map[int64]string{}
	err := s.each(ctx, `SELECT h.id, c.name, h.name, COALESCE(h.cluster, '') FROM hosts h JOIN vcenters c ON c.id = h.vc_id`, func(rs *sql.Rows) error {
		var id int64
		var vc, name, cl string
		if err := rs.Scan(&id, &vc, &name, &cl); err != nil {
			return err
		}
		hk := vc + "/" + name
		hostID[id] = hk
		var el []int32
		add(&el, "host:"+hk, "vcenter:"+vc)
		if cl != "" {
			add(&el, "cluster:"+vc+"/"+cl)
			e.link("host:"+hk, "cluster:"+vc+"/"+cl)
			e.link("cluster:"+vc+"/"+cl, "vcenter:"+vc)
		} else {
			e.link("host:"+hk, "vcenter:"+vc)
		}
		e.hostEl[hk] = el
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT b.host_id, w.fabric, w.switch, w.port FROM hbas b JOIN wwpn_hop w ON w.wwpn = b.wwpn`, func(rs *sql.Rows) error {
		var id int64
		var f, sw, p string
		if err := rs.Scan(&id, &f, &sw, &p); err != nil {
			return err
		}
		if hk, ok := hostID[id]; ok {
			el := e.hostEl[hk]
			add(&el, "port:"+sw+"/"+p, "switch:"+sw, "fabric:"+f)
			e.hostEl[hk] = el
			e.link("port:"+sw+"/"+p, "switch:"+sw)
			e.link("switch:"+sw, "fabric:"+f)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT b.host_id, u.domain, u.fi FROM hbas b JOIN ucs_vhbas u ON u.wwpn = b.wwpn`, func(rs *sql.Rows) error {
		var id int64
		var d, fi string
		if err := rs.Scan(&id, &d, &fi); err != nil {
			return err
		}
		if hk, ok := hostID[id]; ok {
			el := e.hostEl[hk]
			add(&el, "fi:"+d+"/"+fi)
			e.hostEl[hk] = el
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for k, v := range e.hostEl {
		e.hostEl[k] = set(v)
	}
	// LUNs: what each device sits on.
	lunNAA := map[int64]string{}
	lunEl := map[int64][]int32{}
	err = s.each(ctx, `SELECT id, naa FROM luns`, func(rs *sql.Rows) error {
		var id int64
		var naa string
		if err := rs.Scan(&id, &naa); err != nil {
			return err
		}
		lunNAA[id] = naa
		return nil
	})
	if err != nil {
		return nil, err
	}
	gp, err := s.GroupPorts(ctx)
	if err != nil {
		return nil, err
	}
	sgEl := map[string][]int32{}
	err = s.each(ctx, `SELECT pv.lun_id, pv.array, g.sg FROM pmax_volumes pv JOIN pmax_vol_sgs g ON g.volume = pv.id WHERE pv.lun_id IS NOT NULL`, func(rs *sql.Rows) error {
		var id int64
		var a, g string
		if err := rs.Scan(&id, &a, &g); err != nil {
			return err
		}
		k := a + "/" + g
		el, ok := sgEl[k]
		if !ok {
			add(&el, "sg:"+k, "array:"+a)
			e.link("sg:"+k, "array:"+a)
			for _, p := range gp[GroupKey{Array: a, Group: g}] {
				d := "director:" + a + "/" + Director(p)
				add(&el, d)
				e.link("sg:"+k, d)
				e.link(d, "array:"+a)
			}
			el = set(el)
			sgEl[k] = el
		}
		lunEl[id] = append(lunEl[id], el...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	pfVolEl := map[int64][]int32{} // pflex_volumes.id -> elements
	err = s.each(ctx, `SELECT id, lun_id, system, COALESCE(pool, ''), name FROM pflex_volumes`, func(rs *sql.Rows) error {
		var id int64
		var lun sql.NullInt64
		var sys, pool, name string
		if err := rs.Scan(&id, &lun, &sys, &pool, &name); err != nil {
			return err
		}
		var el []int32
		add(&el, "pfvol:"+sys+"/"+name, "pfsystem:"+sys)
		if pool != "" {
			add(&el, "pfpool:"+sys+"/"+pool)
			e.link("pfvol:"+sys+"/"+name, "pfpool:"+sys+"/"+pool)
			e.link("pfpool:"+sys+"/"+pool, "pfsystem:"+sys)
		} else {
			e.link("pfvol:"+sys+"/"+name, "pfsystem:"+sys)
		}
		pfVolEl[id] = el
		if lun.Valid {
			lunEl[lun.Int64] = append(lunEl[lun.Int64], el...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	naVolEl := map[string][]int32{}   // cluster/svm/volume
	naByName := map[string][]string{} // volume name -> cluster/svm/volume
	err = s.each(ctx, `SELECT cluster, svm, name, COALESCE(aggr, '') FROM ontap_volumes`, func(rs *sql.Rows) error {
		var c, v, n, a string
		if err := rs.Scan(&c, &v, &n, &a); err != nil {
			return err
		}
		k := c + "/" + v + "/" + n
		var el []int32
		add(&el, "navol:"+k, "ontap:"+c)
		if aggrs := SplitAggrs(a); len(aggrs) > 0 {
			for _, a := range aggrs { // a FlexGroup sits on several
				add(&el, "aggr:"+c+"/"+a)
				e.link("navol:"+k, "aggr:"+c+"/"+a)
				e.link("aggr:"+c+"/"+a, "ontap:"+c)
			}
		} else {
			e.link("navol:"+k, "ontap:"+c)
		}
		naVolEl[k] = el
		naByName[n] = append(naByName[n], k)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT lun_id, cluster, svm, volume FROM ontap_luns WHERE lun_id IS NOT NULL`, func(rs *sql.Rows) error {
		var id int64
		var c, v, n string
		if err := rs.Scan(&id, &c, &v, &n); err != nil {
			return err
		}
		k := c + "/" + v + "/" + n
		el := naVolEl[k]
		if el == nil {
			add(&el, "navol:"+k, "ontap:"+c)
		}
		lunEl[id] = append(lunEl[id], el...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for id, naa := range lunNAA {
		el := lunEl[id]
		add(&el, "lun:"+naa)
		e.lunEl[naa] = set(el)
	}
	// VMs: host side, then every device (datastores and RDMs).
	vmIdx := map[int64]int32{}
	err = s.each(ctx, `SELECT v.id, c.name, v.name, v.host_name FROM vms v JOIN vcenters c ON c.id = v.vc_id ORDER BY c.name, v.name`, func(rs *sql.Rows) error {
		var id int64
		var vm ElemVM
		if err := rs.Scan(&id, &vm.VC, &vm.Name, &vm.Host); err != nil {
			return err
		}
		i := int32(len(e.VMs))
		vmIdx[id] = i
		e.VMs = append(e.VMs, vm)
		var el []int32
		add(&el, "vm:"+vm.VC+"/"+vm.Name, "vcenter:"+vm.VC)
		if vm.Host != "" {
			el = append(el, e.hostEl[vm.VC+"/"+vm.Host]...)
			e.link("vm:"+vm.VC+"/"+vm.Name, "host:"+vm.VC+"/"+vm.Host)
		}
		e.vmEl = append(e.vmEl, el)
		e.vmByName[vm.Name] = append(e.vmByName[vm.Name], i)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT vd.vm_id, c.name, d.name, COALESCE(l.naa, '') FROM vm_datastores vd JOIN datastores d ON d.id = vd.ds_id
JOIN vcenters c ON c.id = d.vc_id LEFT JOIN luns l ON l.naa = d.naa
UNION ALL SELECT r.vm_id, '', '', l.naa FROM vm_rdms r JOIN luns l ON l.id = r.lun_id`, func(rs *sql.Rows) error {
		var id int64
		var vc, ds, naa string
		if err := rs.Scan(&id, &vc, &ds, &naa); err != nil {
			return err
		}
		i, ok := vmIdx[id]
		if !ok {
			return nil
		}
		if ds != "" {
			add(&e.vmEl[i], "ds:"+vc+"/"+ds)
		}
		if naa != "" {
			e.vmEl[i] = append(e.vmEl[i], e.lunEl[naa]...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range e.vmEl {
		e.vmEl[i] = set(e.vmEl[i])
	}
	if err := e.addTargetPorts(ctx, s, hostID); err != nil {
		return nil, err
	}
	for i := range e.vmEl {
		for _, el := range e.vmEl[i] {
			e.vmsOn[el] = append(e.vmsOn[el], int32(i))
		}
	}
	// OpenShift PVs.
	err = s.each(ctx, `SELECT o.cluster, o.name, COALESCE(l.naa, ''), o.pflex_volume, COALESCE(o.ontap_volume, '')
FROM ocp_pvs o LEFT JOIN luns l ON l.id = o.lun_id ORDER BY o.cluster, o.name`, func(rs *sql.Rows) error {
		var cl, name, naa, nav string
		var pf sql.NullInt64
		if err := rs.Scan(&cl, &name, &naa, &pf, &nav); err != nil {
			return err
		}
		i := int32(len(e.PVs))
		e.PVs = append(e.PVs, cl+"/"+name)
		e.pvIdx[cl+"/"+name] = i
		var el []int32
		add(&el, "pv:"+cl+"/"+name, "ocp:"+cl)
		switch {
		case naa != "":
			el = append(el, e.lunEl[naa]...)
		case pf.Valid:
			el = append(el, pfVolEl[pf.Int64]...)
		case nav != "" && len(naByName[nav]) == 1:
			el = append(el, naVolEl[naByName[nav][0]]...)
		}
		el = set(el)
		e.pvEl = append(e.pvEl, el)
		for _, x := range el {
			e.pvsOn[x] = append(e.pvsOn[x], i)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return e, nil
}

// addTargetPorts puts the array-side switch ports on the VMs' paths (review
// F3): the switch port an array target logs in to (FLOGI: PowerMax FE port,
// ONTAP FC LIF) -> the zones that hold that target -> the hosts whose HBAs
// are in them -> their VMs that use a device on that array. Slow drain on
// an array port then has a blast radius, not "nothing mapped". Call before
// vmsOn is filled (vmEl sorted).
func (e *Elements) addTargetPorts(ctx context.Context, s *Snapshot, hostID map[int64]string) error {
	type tgt struct {
		sys   int32 // array:<serial> or ontap:<cluster>
		hosts map[string]bool
	}
	ports := map[string]*tgt{}
	err := s.each(ctx, `SELECT DISTINCT t.sys, t.label, h.fabric, h.switch, h.port, b.host_id
FROM (SELECT wwpn, 'array:' || array AS sys, 'PowerMax ' || array || ' ' || port AS label FROM pmax_ports
      UNION ALL SELECT wwpn, 'ontap:' || cluster, 'NetApp ' || cluster || ' ' || svm || '/' || name FROM ontap_lifs) t
JOIN wwpn_hop h ON h.wwpn = t.wwpn
JOIN zone_members zt ON zt.wwpn = t.wwpn
JOIN zone_members zh ON zh.zone_id = zt.zone_id AND zh.wwpn <> t.wwpn
JOIN hbas b ON b.wwpn = zh.wwpn`, func(rs *sql.Rows) error {
		var sys, label, f, sw, p string
		var hid int64
		if err := rs.Scan(&sys, &label, &f, &sw, &p, &hid); err != nil {
			return err
		}
		hk, ok := hostID[hid]
		if !ok {
			return nil
		}
		k := "port:" + sw + "/" + p
		t := ports[k]
		if t == nil {
			t = &tgt{sys: e.intern(sys), hosts: map[string]bool{}}
			ports[k] = t
			if e.targets == nil {
				e.targets = map[string]string{}
			}
			e.targets[k] = label
			e.link(k, "switch:"+sw)
			e.link("switch:"+sw, "fabric:"+f)
		}
		t.hosts[hk] = true
		return nil
	})
	if err != nil {
		return err
	}
	if len(ports) == 0 {
		return nil
	}
	onHost := map[string][]int32{}
	for i, v := range e.VMs {
		if v.Host != "" {
			onHost[v.VC+"/"+v.Host] = append(onHost[v.VC+"/"+v.Host], int32(i))
		}
	}
	keys := make([]string, 0, len(ports))
	for k := range ports {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	touched := map[int32]bool{}
	for _, k := range keys {
		t := ports[k]
		pid := e.intern(k)
		for hk := range t.hosts {
			for _, v := range onHost[hk] {
				if _, uses := slices.BinarySearch(e.vmEl[v], t.sys); uses {
					e.vmEl[v] = append(e.vmEl[v], pid)
					touched[v] = true
				}
			}
		}
	}
	for v := range touched {
		e.vmEl[v] = set(e.vmEl[v])
	}
	return nil
}

// Target is what logs in on an array-side switch port ("PowerMax
// 000197900745 FA-3D:4", "NetApp ntap-01 svm_esx/lif_fc_a3"), "" for any
// other port.
func (e *Elements) Target(port string) string { return e.targets[port] }

// Has reports whether the element is known.
func (e *Elements) Has(elem string) bool { _, ok := e.id[elem]; return ok }

// OfVM is a VM's elements, sorted; nil when unknown. vc may be empty when
// the name is in one vCenter only.
func (e *Elements) OfVM(vc, name string) []string {
	if i, ok := e.vm(vc, name); ok {
		return e.strs(e.vmEl[i])
	}
	return nil
}

func (e *Elements) vm(vc, name string) (int32, bool) {
	l := e.vmByName[name]
	if vc == "" {
		if len(l) == 1 {
			return l[0], true
		}
		return 0, false
	}
	for _, i := range l {
		if e.VMs[i].VC == vc {
			return i, true
		}
	}
	return 0, false
}

// VMKey is "vc/name" of the VM named name (vc optional), "" when unknown or ambiguous.
func (e *Elements) VMKey(vc, name string) string {
	if i, ok := e.vm(vc, name); ok {
		return e.VMs[i].VC + "/" + e.VMs[i].Name
	}
	return ""
}

// OfHost is a host's elements ("vc/name", or a name in one vCenter).
func (e *Elements) OfHost(key string) []string {
	if el, ok := e.hostEl[key]; ok {
		return e.strs(el)
	}
	if !strings.Contains(key, "/") {
		var hit []int32
		n := 0
		for k, el := range e.hostEl {
			if _, h, _ := strings.Cut(k, "/"); h == key {
				hit, n = el, n+1
			}
		}
		if n == 1 {
			return e.strs(hit)
		}
	}
	return nil
}

// HostKey is "vc/name" of a host given as "vc/name" or a unique name.
func (e *Elements) HostKey(key string) string {
	for _, el := range e.OfHost(key) {
		if strings.HasPrefix(el, "host:") {
			return strings.TrimPrefix(el, "host:")
		}
	}
	return ""
}

// OfLUN is a device's elements (naa with or without "naa.").
func (e *Elements) OfLUN(naa string) []string {
	naa = strings.ToLower(naa)
	for _, k := range []string{naa, "naa." + naa} {
		if el, ok := e.lunEl[k]; ok {
			return e.strs(el)
		}
	}
	return nil
}

// OfPV is a PV's elements (cluster/name).
func (e *Elements) OfPV(key string) []string {
	if i, ok := e.pvIdx[key]; ok {
		return e.strs(e.pvEl[i])
	}
	return nil
}

// Path is an element and every broader element on its path: the elements
// every VM (or PV) on it shares. For an element no VM uses it is the
// element alone.
func (e *Elements) Path(elem string) []string {
	id, ok := e.id[elem]
	if !ok {
		return []string{elem}
	}
	var common []int32
	first := true
	for _, lists := range [][][]int32{idx(e.vmsOn[id], e.vmEl), idx(e.pvsOn[id], e.pvEl)} {
		for _, l := range lists {
			if first {
				common, first = slices.Clone(l), false
				continue
			}
			common = inter(common, l)
			if len(common) <= 1 {
				break
			}
		}
	}
	if first {
		return []string{elem}
	}
	return e.strs(common)
}

func idx(on []int32, of [][]int32) [][]int32 {
	out := make([][]int32, len(on))
	for i, x := range on {
		out[i] = of[x]
	}
	return out
}

func inter(a, b []int32) []int32 {
	out := a[:0]
	j := 0
	for _, x := range a {
		for j < len(b) && b[j] < x {
			j++
		}
		if j < len(b) && b[j] == x {
			out = append(out, x)
		}
	}
	return out
}

// Blast is the VMs, hosts and PVs on any of the elements.
func (e *Elements) Blast(elems []string) (vms []ElemVM, hosts []string, pvs []string) {
	seenVM := map[int32]bool{}
	seenPV := map[int32]bool{}
	seenHost := map[string]bool{}
	for _, el := range elems {
		id, ok := e.id[el]
		if !ok {
			continue
		}
		if strings.HasPrefix(el, "host:") {
			seenHost[strings.TrimPrefix(el, "host:")] = true
		}
		for _, v := range e.vmsOn[id] {
			if !seenVM[v] {
				seenVM[v] = true
				vms = append(vms, e.VMs[v])
				if h := e.VMs[v].Host; h != "" {
					seenHost[e.VMs[v].VC+"/"+h] = true
				}
			}
		}
		for _, p := range e.pvsOn[id] {
			if !seenPV[p] {
				seenPV[p] = true
				pvs = append(pvs, e.PVs[p])
			}
		}
	}
	for h := range seenHost {
		hosts = append(hosts, h)
	}
	slices.SortFunc(vms, func(a, b ElemVM) int { return strings.Compare(a.VC+"/"+a.Name, b.VC+"/"+b.Name) })
	slices.Sort(hosts)
	slices.Sort(pvs)
	return vms, hosts, pvs
}

// Parents is an element's broader elements one level up on the SAN path
// (a port's switch, a group's directors and array), for the graph walk.
func (e *Elements) Parents(elem string) []string { return e.up[elem] }

// VMCount is how many VMs run on an element (0 when unknown).
func (e *Elements) VMCount(elem string) int {
	if id, ok := e.id[elem]; ok {
		return len(e.vmsOn[id])
	}
	return 0
}
