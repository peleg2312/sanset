package topology

// Two-failure sweep (N-2, docs/failure-pairs.md). Impact takes one change
// window at a time; this finds every PAIR of failure units that cuts VMs off
// their storage entirely, without trying pairs blindly.
//
// A device on a host is reached over lanes (HBA x zoned array ports, as
// ImpactMany reads them). A lane is cut when one of its host-side units
// fails (the HBA, its FI, the FI's MDS uplink port-channel, its switch, its
// fabric) or when every array port of the lane fails (each port by itself,
// its director or ONTAP node, its switch, its fabric). Written per array
// port t, lane L is cut by a failure set X when X hits H(L) ∪ S(t) for every
// t, so the device is lost when X hits every set of that family. The pairs
// that do it are the family's hitting sets of size 2; size 1 are today's
// single points. They are found from the smallest set of the family (one of
// its elements must be in any hitting set), per distinct family (hosts with
// the same lanes share one), and then summed over VMs.

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PairElem is one failure unit of a pair. Kind and Value are as Impact takes
// them (Element), except hba: one host HBA, Value "" for "any one HBA of
// the host" (pairs list HBAs that way: one per host would be thousands of rows).
type PairElem struct {
	Kind, Value string
	Label       string // for people: "mds-a-01", "000197900412 FA-1D", "ucs-dc1 FI-A uplink port-channel101 on mds-a-01"
	// Array: the PowerMax serial or ONTAP cluster of a director, array port or node (for its page link).
	Array string `json:",omitempty"`
}

// PairVM is one sample VM of a pair.
type PairVM struct{ VC, Name, Host, Cluster string }

// PairCluster is one compute cluster's share of a pair.
type PairCluster struct {
	VC, Cluster string
	VMs         int
}

// FailurePair is two failure units that, down together, leave VMs (and
// OpenShift PVs) with no path to some device. VMs counts only VMs that need
// both: a VM that one of the two cuts alone is a single point (ClusterRisk).
type FailurePair struct {
	A, B          PairElem
	Site          string `json:",omitempty"`
	VMs, Hosts    int
	PVs, Clusters int
	SampleVMs     []PairVM
	SampleHosts   []string      // "vc/host"
	TopClusters   []PairCluster // up to 3, most VMs first
	Note          string        `json:",omitempty"`
}

// ClusterRisk is one ESXi cluster's distance from an outage.
type ClusterRisk struct {
	VC, Cluster string
	Site        string `json:",omitempty"`
	Hosts, VMs  int
	// OneAway: hosts (and their VMs) with a single point already: one more
	// failure of it cuts them off. Singles names the commonest ones.
	OneAwayHosts, OneAwayVMs int
	Singles                  []PairElem `json:",omitempty"`
	// SingleVMs: per entry of Singles, the cluster's VMs it alone cuts off.
	SingleVMs []int `json:",omitempty"`
	// TwoAway: hosts and VMs with no single point that some pair cuts.
	TwoAwayHosts, TwoAwayVMs int
	// Pairs: distinct dangerous pairs (HBA pairs and the two fabrics of one
	// site left out) that cut VMs of this cluster; WorstPair cuts the most.
	Pairs        int
	WorstPair    []PairElem `json:",omitempty"`
	WorstPairVMs int
}

// PairSweep is the whole answer, per snapshot (cached by the API).
type PairSweep struct {
	Pairs    []FailurePair // ranked: VMs, PVs, hosts lost
	Clusters []ClusterRisk // most VMs one failure away first
	// Devices: VM-device pairs judged; Families: distinct lane layouts
	// the hitting sets were computed for; NotJudged: VM-devices left out
	// (a lane whose array ports may be live on an unread switch, or IP).
	Devices, Families, NotJudged int
	Millis                       int64
	Notes                        []string
}

// Kind order in a pair and in lists: fabric side first, then array side.
var pairKindRank = map[string]int{"fabric": 0, "switch": 1, "port": 2, "fi": 3, "node": 4, "director": 5, "arrayport": 6, "hba": 7, "pfpd": 8}

// PairKinds are the kinds a failure pair can hold (for the kind filter).
var PairKinds = []string{"fabric", "switch", "port", "fi", "director", "arrayport", "node", "hba", "pfpd"}

// pairSweeper holds the interned failure units while one sweep runs.
type pairSweeper struct {
	elems   []PairElem
	idx     map[string]int32
	parents [][]int32
	anyHBA  int32
}

func (p *pairSweeper) elem(kind, value, label, array string, parents ...int32) int32 {
	k := kind + "\x00" + value
	if i, ok := p.idx[k]; ok {
		return i
	}
	i := int32(len(p.elems))
	p.idx[k] = i
	p.elems = append(p.elems, PairElem{Kind: kind, Value: value, Label: label, Array: array})
	var ps []int32
	for _, x := range parents {
		if x >= 0 && x != i {
			ps = append(ps, x)
		}
	}
	p.parents = append(p.parents, ps)
	return i
}

// addParent records that unit par cuts at least what x cuts (pair rows keep x).
func (p *pairSweeper) addParent(x, par int32) {
	if x >= 0 && par >= 0 && x != par && !slices.Contains(p.parents[x], par) {
		p.parents[x] = append(p.parents[x], par)
	}
}

// hittingSets returns the failure units in every set (singles: one alone
// cuts) and the minimal pairs: neither alone hits every set, both together
// do. Sets hold unit ids; an empty family (nothing judged) has none.
func hittingSets(sets [][]int32) (singles []int32, pairs [][2]int32) {
	if len(sets) == 0 {
		return nil, nil
	}
	cnt := map[int32]int{}
	for _, s := range sets {
		for _, e := range s {
			cnt[e]++
		}
	}
	single := map[int32]bool{}
	for e, c := range cnt {
		if c == len(sets) {
			single[e] = true
			singles = append(singles, e)
		}
	}
	slices.Sort(singles)
	// Any hitting set holds a unit of the smallest set.
	m := 0
	for i, s := range sets {
		if len(s) < len(sets[m]) {
			m = i
		}
	}
	seen := map[[2]int32]bool{}
	for _, a := range sets[m] {
		if single[a] {
			continue
		}
		// b must be in every set that a misses.
		miss := 0
		in := map[int32]int{}
		for _, s := range sets {
			if slices.Contains(s, a) {
				continue
			}
			miss++
			for _, e := range s {
				in[e]++
			}
		}
		for b, c := range in {
			if c != miss || b == a || single[b] {
				continue
			}
			k := [2]int32{min(a, b), max(a, b)}
			if !seen[k] {
				seen[k] = true
				pairs = append(pairs, k)
			}
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	return singles, pairs
}

// hitResult is one family's (or one VM's) singles and pairs.
type hitResult struct {
	singles []int32
	pairs   [][2]int32
}

// pairAcc sums one pair (or one single) over VMs.
type pairAcc struct {
	vms      int
	hosts    map[int64]bool
	pvs      map[int64]bool
	clusters map[[2]string]int
	sample   []PairVM
	sampleH  []string
}

func (a *pairAcc) add(host int64, hostRef string, vc, cluster string, vms []PairVM) {
	if a.hosts == nil {
		a.hosts, a.clusters, a.pvs = map[int64]bool{}, map[[2]string]int{}, map[int64]bool{}
	}
	a.vms += len(vms)
	if !a.hosts[host] {
		a.hosts[host] = true
		if len(a.sampleH) < 5 {
			a.sampleH = append(a.sampleH, hostRef)
		}
	}
	a.clusters[[2]string{vc, cluster}] += len(vms)
	for _, v := range vms {
		if len(a.sample) >= 5 {
			break
		}
		a.sample = append(a.sample, v)
	}
}

// FailurePairs runs the two-failure sweep over the whole snapshot. It reads
// every VM path once (as a whole-fabric impact does); the API caches the
// answer per snapshot.
func (s *Snapshot) FailurePairs(ctx context.Context) (*PairSweep, error) {
	start := time.Now()
	b, err := s.loadImpactBase(ctx)
	if err != nil {
		return nil, err
	}
	p := &pairSweeper{idx: map[string]int32{}}
	p.anyHBA = p.elem("hba", "", "any one HBA of the host", "")
	out := &PairSweep{}

	// Switches: fabric letter and site.
	type swInfo struct{ fabric, site string }
	sws := map[string]swInfo{}
	if err := s.each(ctx, "SELECT name, fabric, COALESCE(site,'') FROM switches", func(rs *sql.Rows) error {
		var n string
		var x swInfo
		if err := rs.Scan(&n, &x.fabric, &x.site); err != nil {
			return err
		}
		sws[n] = x
		return nil
	}); err != nil {
		return nil, err
	}
	fabricOf := func(sw, letter string) int32 {
		site := sws[sw].site
		if letter == "" {
			letter = sws[sw].fabric
		}
		v := fabricDom(site, letter)
		label := "fabric " + letter
		if site != "" {
			label = site + " fabric " + letter
		}
		return p.elem("fabric", v, label, "")
	}
	switchOf := func(sw, letter string) int32 {
		if strings.Contains(sws[sw].fabric, "+") {
			// A switch that carries both fabrics (one per VSAN): losing one
			// fabric does not cut all it cuts, so no fabric is its parent.
			return p.elem("switch", sw, sw, "")
		}
		return p.elem("switch", sw, sw, "", fabricOf(sw, letter))
	}

	// UCS: each vHBA's FI, and the MDS side of each FI's uplinks. The FI's
	// uplinks all on one MDS port (its F port-channel, docs/portchannel.md)
	// make that port-channel a unit; all on one switch, that switch too.
	vhbaFI := map[string]string{}
	if err := s.each(ctx, "SELECT wwpn, domain || '/' || fi FROM ucs_vhbas", func(rs *sql.Rows) error {
		var w, f string
		if err := rs.Scan(&w, &f); err != nil {
			return err
		}
		vhbaFI[w] = f
		return nil
	}); err != nil {
		return nil, err
	}
	up, err := s.FIUplinkPorts(ctx)
	if err != nil {
		return nil, err
	}
	fiPorts := map[string]map[string]bool{}
	for _, u := range up {
		if u.Switch == "" {
			continue
		}
		k := u.Domain + "/" + u.Side
		if fiPorts[k] == nil {
			fiPorts[k] = map[string]bool{}
		}
		fiPorts[k][u.Switch+"/"+u.SwitchPort] = true
	}
	// Host-side MDS ports shared by HBAs of several hosts (NPV: the FI's
	// port-channel). A port of one HBA is that HBA, not a unit of its own.
	portHosts := map[string]map[int64]bool{}
	for w, id := range b.hbaHost {
		if h, ok := b.hop[w]; ok {
			k := h[1] + "/" + h[2]
			if portHosts[k] == nil {
				portHosts[k] = map[int64]bool{}
			}
			portHosts[k][id] = true
		}
	}

	// Array side: PowerMax port ids and ONTAP LIF names and nodes.
	pmPort := map[[2]string]string{}
	if err := s.each(ctx, "SELECT wwpn, array, port FROM pmax_ports", func(rs *sql.Rows) error {
		var w, a, pt string
		if err := rs.Scan(&w, &a, &pt); err != nil {
			return err
		}
		pmPort[[2]string{w, a}] = pt
		return nil
	}); err != nil {
		return nil, err
	}
	type lif struct{ cluster, name, node string }
	lifs := map[string]lif{}
	nodeCol := "home_node"
	if s.hasColumn(ctx, "ontap_lifs", "node") {
		nodeCol = "COALESCE(NULLIF(TRIM(node), ''), home_node)"
	}
	if err := s.each(ctx, "SELECT wwpn, cluster, name, COALESCE("+nodeCol+",'') FROM ontap_lifs", func(rs *sql.Rows) error {
		var w string
		var l lif
		if err := rs.Scan(&w, &l.cluster, &l.name, &l.node); err != nil {
			return err
		}
		lifs[w] = l
		return nil
	}); err != nil {
		return nil, err
	}

	// hostSide: the units that cut every lane of an HBA.
	hostSide := map[string][]int32{}
	hostSideOf := func(hba string) []int32 {
		if hs, ok := hostSide[hba]; ok {
			return hs
		}
		var fi, hopSw, hopPort int32 = -1, -1, -1
		var hs []int32
		if f, ok := vhbaFI[hba]; ok {
			fi = p.elem("fi", f, strings.Replace(f, "/", " FI-", 1), "")
			side := strings.ToUpper(f[strings.LastIndex(f, "/")+1:]) // the FI's side is its fabric on a switch that carries both
			if side != "A" && side != "B" {
				side = ""
			}
			sideOn := func(sw string) string { // only where the switch carries both fabrics
				if strings.Contains(sws[sw].fabric, "+") {
					return side
				}
				return ""
			}
			if ports := fiPorts[f]; len(ports) == 1 {
				for k := range ports {
					sw, port, _ := strings.Cut(k, "/")
					pc := p.elem("port", k, fmt.Sprintf("%s %s (FI %s uplink)", sw, port, f), "", switchOf(sw, sideOn(sw)))
					// The FI and its one uplink port-channel cut the same
					// vHBAs: the pair rows keep the FI (see parents).
					p.addParent(fi, pc)
					p.elems[fi].Label = fmt.Sprintf("%s FI-%s (uplink %s %s)", strings.Split(f, "/")[0], f[strings.LastIndex(f, "/")+1:], sw, port)
					hs = append(hs, pc, switchOf(sw, sideOn(sw)), fabricOf(sw, sideOn(sw)))
				}
			} else if len(ports) > 1 {
				one := ""
				for k := range ports {
					sw, _, _ := strings.Cut(k, "/")
					if one != "" && one != sw {
						one = "-"
						break
					}
					one = sw
				}
				if one != "-" && one != "" {
					hs = append(hs, switchOf(one, sideOn(one)), fabricOf(one, sideOn(one)))
				}
			}
		}
		if h, ok := b.hop[hba]; ok {
			hopSw = switchOf(h[1], h[0])
			hs = append(hs, hopSw, fabricOf(h[1], h[0]))
			if k := h[1] + "/" + h[2]; len(portHosts[k]) > 1 {
				hopPort = p.elem("port", k, h[1]+" "+h[2], "", hopSw)
				hs = append(hs, hopPort)
			}
		}
		if fi >= 0 {
			hs = append(hs, fi)
		}
		hb := p.elem("hba", hba, "HBA "+hba, "", fi, hopPort, hopSw)
		hs = append(hs, hb)
		hs = uniq32(hs)
		hostSide[hba] = hs
		return hs
	}
	// targetSide: the units that take one array port down.
	targetSide := func(t Target, platform string) []int32 {
		var ts []int32
		var sw int32 = -1
		if h, ok := b.hop[t.WWPN]; ok {
			sw = switchOf(h[1], h[0])
			ts = append(ts, sw, fabricOf(h[1], h[0]))
		}
		switch {
		case platform == "powermax" && t.Array != "" && pmPort[[2]string{t.WWPN, t.Array}] != "":
			port := pmPort[[2]string{t.WWPN, t.Array}]
			dir := feDirector(port)
			d := p.elem("director", t.Array+"/"+dir, t.Array+" "+dir, t.Array)
			ts = append(ts, d, p.elem("arrayport", t.Array+"/"+port, t.Array+" "+port, t.Array, d, sw))
		case lifs[t.WWPN].cluster != "":
			l := lifs[t.WWPN]
			var n int32 = -1
			if l.node != "" {
				n = p.elem("node", l.cluster+"/"+l.node, l.node, l.cluster)
				ts = append(ts, n)
			}
			ts = append(ts, p.elem("arrayport", t.WWPN, l.cluster+" "+l.name, l.cluster, n, sw))
		default:
			ts = append(ts, p.elem("arrayport", t.WWPN, "array port "+t.WWPN, t.Array, sw))
		}
		return ts
	}

	// Lane sets, memoised by lane: the family of a device is the union of
	// its lanes' sets. setIdx interns each set (families are lists of ids).
	setIdx := map[string]int32{}
	var setList [][]int32
	internSet := func(x []int32) int32 {
		x = uniq32(x)
		var sb strings.Builder
		for _, e := range x {
			sb.WriteString(strconv.Itoa(int(e)))
			sb.WriteByte(',')
		}
		k := sb.String()
		if i, ok := setIdx[k]; ok {
			return i
		}
		i := int32(len(setList))
		setIdx[k] = i
		setList = append(setList, x)
		return i
	}
	type laneSets struct {
		sets    []int32
		dead    bool
		unknown bool
	}
	laneMemo := map[string]laneSets{}
	laneOf := func(hba, platform, array string, ps portSet) laneSets {
		k := hba + "\x00" + platform + "\x00" + array + "\x00" + ps.key
		if l, ok := laneMemo[k]; ok {
			return l
		}
		var l laneSets
		ts, maybe, dead := b.laneTargets(hba, platform, array, ps)
		hs := hostSideOf(hba)
		switch {
		case dead:
			l.dead = true
		case maybe > 0:
			l.unknown = true // an array port may be live on a switch not read
		case len(ts) == 0:
			// Zoning not read: only the host side is known to cut it.
			l.sets = []int32{internSet(slices.Clone(hs))}
		default:
			for _, t := range ts {
				l.sets = append(l.sets, internSet(append(slices.Clone(hs), targetSide(t, platform)...)))
			}
		}
		laneMemo[k] = l
		return l
	}
	famMemo := map[string]int{}
	var famRes []hitResult
	familyOf := func(sets []int32) int {
		sets = uniq32(sets)
		var sb strings.Builder
		for _, e := range sets {
			sb.WriteString(strconv.Itoa(int(e)))
			sb.WriteByte(',')
		}
		k := sb.String()
		if i, ok := famMemo[k]; ok {
			return i
		}
		fam := make([][]int32, len(sets))
		for i, x := range sets {
			fam[i] = setList[x]
		}
		sg, pr := hittingSets(fam)
		famRes = append(famRes, hitResult{sg, pr})
		famMemo[k] = len(famRes) - 1
		return len(famRes) - 1
	}

	// VMs, hosts, sites.
	type hostInfo struct {
		vc, name, cluster, site string
	}
	vcSite := s.SiteMap(ctx, SiteVCenter)
	hosts := map[int64]hostInfo{}
	if err := s.each(ctx, "SELECT h.id, c.name, h.name, COALESCE(h.cluster,'') FROM hosts h JOIN vcenters c ON c.id = h.vc_id", func(rs *sql.Rows) error {
		var id int64
		var h hostInfo
		if err := rs.Scan(&id, &h.vc, &h.name, &h.cluster); err != nil {
			return err
		}
		h.site = vcSite[h.vc]
		hosts[id] = h
		return nil
	}); err != nil {
		return nil, err
	}
	vmNames := map[int64]string{}
	if err := s.each(ctx, "SELECT id, name FROM vms WHERE host_id IS NOT NULL", func(rs *sql.Rows) error {
		var id int64
		var n string
		if err := rs.Scan(&id, &n); err != nil {
			return err
		}
		vmNames[id] = n
		return nil
	}); err != nil {
		return nil, err
	}
	pvOfLun := map[int64][]int64{}
	if err := s.each(ctx, "SELECT id, lun_id FROM ocp_pvs WHERE lun_id IS NOT NULL", func(rs *sql.Rows) error {
		var id, lun int64
		if err := rs.Scan(&id, &lun); err != nil {
			return err
		}
		pvOfLun[lun] = append(pvOfLun[lun], id)
		return nil
	}); err != nil {
		return nil, err
	}

	// One VM's devices: per device, its lanes' sets; skip marks a device
	// not judged here (an IP lane, a lane not judged, no FC platform).
	type devLanes struct {
		sets      []int32
		skip, any bool
	}
	// Per host, VMs grouped by their result (most VMs of a host share one).
	type hostGroup struct {
		res int
		vms []PairVM
		pvs map[int64]bool
	}
	byHost := map[int64]map[int]*hostGroup{}
	vmMemo := map[string]int{}
	var vmRes []hitResult
	platformOf := map[int64][2]string{}
	var curVM, curHost int64 = -1, -1
	devs := map[int64]*devLanes{}
	flush := func() {
		if curVM < 0 {
			return
		}
		var fams []int
		var pvs []int64
		for lun, d := range devs {
			if d.skip || !d.any {
				if d.skip {
					out.NotJudged++
				}
				continue
			}
			if len(d.sets) == 0 {
				continue // every lane dead already: no path before any failure
			}
			out.Devices++
			f := familyOf(d.sets)
			fams = append(fams, f)
			if len(pvOfLun[lun]) > 0 && (len(famRes[f].singles) > 0 || len(famRes[f].pairs) > 0) {
				pvs = append(pvs, pvOfLun[lun]...)
			}
		}
		clear(devs)
		if len(fams) == 0 {
			return
		}
		slices.Sort(fams)
		fams = slices.Compact(fams)
		var sb strings.Builder
		for _, f := range fams {
			sb.WriteString(strconv.Itoa(f))
			sb.WriteByte(',')
		}
		key := sb.String()
		ri, ok := vmMemo[key]
		if !ok {
			ri = len(vmRes)
			vmMemo[key] = ri
			vmRes = append(vmRes, p.vmResult(fams, famRes))
		}
		h := hosts[curHost]
		g := byHost[curHost]
		if g == nil {
			g = map[int]*hostGroup{}
			byHost[curHost] = g
		}
		x := g[ri]
		if x == nil {
			x = &hostGroup{res: ri, pvs: map[int64]bool{}}
			g[ri] = x
		}
		x.vms = append(x.vms, PairVM{VC: h.vc, Name: vmNames[curVM], Host: h.name, Cluster: h.cluster})
		for _, pv := range pvs {
			x.pvs[pv] = true
		}
	}
	err = s.each(ctx, `
SELECT p.vm_id, p.lun_id, p.wwpn, p.host_id, l.pm_array, l.naa, l.sys, EXISTS(SELECT 1 FROM ontap_luns o WHERE o.lun_id = p.lun_id)
FROM vm_paths p JOIN luns l ON l.id = p.lun_id
WHERE p.host_sees_lun = 1 ORDER BY p.vm_id, p.lun_id`, func(rs *sql.Rows) error {
		var vm, lun, host int64
		var wwpn, arr, naa, sys string
		var onta bool
		if err := rs.Scan(&vm, &lun, &wwpn, &host, &arr, &naa, &sys, &onta); err != nil {
			return err
		}
		if vm != curVM {
			flush()
			curVM, curHost = vm, host
		}
		d := devs[lun]
		if d == nil {
			d = &devLanes{}
			devs[lun] = d
		}
		if d.skip {
			return nil
		}
		if wwpn == "" { // PowerFlex over IP: FC failures do not reach it
			d.skip = true
			return nil
		}
		if b.fabrics >= 2 {
			if _, ok := b.hop[wwpn]; !ok {
				return nil // HBA logged in nowhere: carries no I/O
			}
		}
		pa, ok := platformOf[lun]
		if !ok {
			switch {
			case arr != "":
				pa = [2]string{"powermax", arr}
			case NetAppSerial(naa) != "" || onta:
				pa = [2]string{"netapp", sys}
			}
			platformOf[lun] = pa
		}
		if pa[0] == "" && euiLike(naa) {
			d.skip = true
			return nil
		}
		var ps portSet
		if pa[0] == "powermax" {
			ps = b.mask.ports(lun, pa[1], wwpn)
		}
		l := laneOf(wwpn, pa[0], pa[1], ps)
		d.any = true
		switch {
		case l.unknown:
			d.skip = true
		case !l.dead:
			d.sets = append(d.sets, l.sets...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	flush()
	out.Families = len(famRes)

	// Sum per site and pair; per cluster the distance from an outage.
	type pk struct {
		site string
		a, b int32
	}
	accs := map[pk]*pairAcc{}
	type ck struct{ vc, cluster string }
	type clAcc struct {
		r          ClusterRisk
		one, two   map[int64]bool
		singles    map[int32]int
		pairs      map[[2]int32]int
		hostsTotal map[int64]bool
	}
	cls := map[ck]*clAcc{}
	hostIDs := make([]int64, 0, len(byHost))
	for id := range byHost {
		hostIDs = append(hostIDs, id)
	}
	slices.Sort(hostIDs)
	for _, id := range hostIDs {
		h := hosts[id]
		c := cls[ck{h.vc, h.cluster}]
		if c == nil {
			c = &clAcc{r: ClusterRisk{VC: h.vc, Cluster: h.cluster, Site: h.site}, one: map[int64]bool{}, two: map[int64]bool{},
				singles: map[int32]int{}, pairs: map[[2]int32]int{}, hostsTotal: map[int64]bool{}}
			cls[ck{h.vc, h.cluster}] = c
		}
		c.hostsTotal[id] = true
		groups := make([]*hostGroup, 0, len(byHost[id]))
		for _, g := range byHost[id] {
			groups = append(groups, g)
		}
		sort.Slice(groups, func(i, j int) bool { return groups[i].res < groups[j].res })
		for _, g := range groups {
			r := vmRes[g.res]
			n := len(g.vms)
			c.r.VMs += n
			if len(r.singles) > 0 {
				c.one[id] = true
				c.r.OneAwayVMs += n
				for _, e := range r.singles {
					c.singles[e] += n
				}
			} else if len(r.pairs) > 0 {
				c.two[id] = true
				c.r.TwoAwayVMs += n
			}
			for _, pr := range r.pairs {
				k := pk{h.site, pr[0], pr[1]}
				a := accs[k]
				if a == nil {
					a = &pairAcc{}
					accs[k] = a
				}
				a.add(id, h.vc+"/"+h.name, h.vc, h.cluster, g.vms)
				for pv := range g.pvs {
					a.pvs[pv] = true
				}
				if p.elems[pr[0]].Kind != "hba" && p.elems[pr[1]].Kind != "hba" {
					c.pairs[pr] += n
				}
			}
		}
	}
	// A coarser pair that cuts exactly the VMs and hosts a finer one does
	// says nothing more ("fabric A + mds-b-01" after "mds-a-01 + mds-b-01"):
	// keep the finer one.
	drop := map[pk]bool{}
	for k, a := range accs {
		for side := 0; side < 2; side++ {
			x, y := k.a, k.b
			if side == 1 {
				x, y = k.b, k.a
			}
			for _, par := range p.parents[x] {
				pk2 := pk{k.site, min(par, y), max(par, y)}
				if b2 := accs[pk2]; b2 != nil && b2.vms == a.vms && len(b2.hosts) == len(a.hosts) {
					drop[pk2] = true
				}
			}
		}
	}
	for k, a := range accs {
		if drop[k] {
			continue
		}
		fp := FailurePair{A: p.elems[k.a], B: p.elems[k.b], Site: k.site, VMs: a.vms, Hosts: len(a.hosts), PVs: len(a.pvs),
			Clusters: len(a.clusters), SampleVMs: a.sample, SampleHosts: a.sampleH}
		if pairKindRank[fp.B.Kind] < pairKindRank[fp.A.Kind] || pairKindRank[fp.B.Kind] == pairKindRank[fp.A.Kind] && fp.B.Value < fp.A.Value {
			fp.A, fp.B = fp.B, fp.A
		}
		fp.TopClusters = topClusters(a.clusters, 3)
		out.Pairs = append(out.Pairs, fp)
	}
	pf, err := s.pfPairs(ctx, vcSite)
	if err != nil {
		return nil, err
	}
	out.Pairs = append(out.Pairs, pf...)
	SortPairs(out.Pairs)

	for _, c := range cls {
		r := c.r
		r.Hosts = len(c.hostsTotal)
		r.OneAwayHosts = len(c.one)
		r.TwoAwayHosts = len(c.two)
		type kv struct {
			e int32
			n int
		}
		var ss []kv
		for e, n := range c.singles {
			ss = append(ss, kv{e, n})
		}
		sort.Slice(ss, func(i, j int) bool {
			if ss[i].n != ss[j].n {
				return ss[i].n > ss[j].n
			}
			return ss[i].e < ss[j].e
		})
		for i := 0; i < len(ss) && i < 3; i++ {
			r.Singles = append(r.Singles, p.elems[ss[i].e])
			r.SingleVMs = append(r.SingleVMs, ss[i].n)
		}
		var best [2]int32
		for pr, n := range c.pairs {
			if p.elems[pr[0]].Kind == "fabric" && p.elems[pr[1]].Kind == "fabric" {
				continue
			}
			r.Pairs++
			if n > r.WorstPairVMs || n == r.WorstPairVMs && (pr[0] < best[0] || pr[0] == best[0] && pr[1] < best[1]) {
				r.WorstPairVMs, best = n, pr
			}
		}
		if r.WorstPairVMs > 0 {
			r.WorstPair = []PairElem{p.elems[best[0]], p.elems[best[1]]}
		}
		out.Clusters = append(out.Clusters, r)
	}
	sort.Slice(out.Clusters, func(i, j int) bool {
		a, b := out.Clusters[i], out.Clusters[j]
		if a.OneAwayVMs != b.OneAwayVMs {
			return a.OneAwayVMs > b.OneAwayVMs
		}
		if a.WorstPairVMs != b.WorstPairVMs {
			return a.WorstPairVMs > b.WorstPairVMs
		}
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		return a.VC < b.VC
	})
	if b.fabrics < 2 {
		out.Notes = append(out.Notes, "Fewer than two fabrics are polled: HBAs not seen on a switch are judged by their FI and zoning only.")
	}
	if out.NotJudged > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%s VM-device pairs are not judged: some of their array ports are logged in on no switch read while a configured switch is unread, or they reach the device over IP (PowerFlex: see its rows).", commas(out.NotJudged)))
	}
	out.Notes = append(out.Notes, "Both fabrics of one site down together is left out: it cuts every dual-fabric host by design.",
		"ISLs: lanes are placed where the host HBA and the array port log in. Transit through other switches is not counted (this site has no ISLs).")
	out.Millis = time.Since(start).Milliseconds()
	return out, nil
}

// vmResult unions a VM's device families: its singles, and its pairs
// that hold no single (a VM one unit cuts is not counted on a pair). HBAs
// fold into "any one HBA of the host", and two HBAs of one host or both
// fabrics of one site are no pair to report.
func (p *pairSweeper) vmResult(fams []int, famRes []hitResult) hitResult {
	single := map[int32]bool{}
	for _, f := range fams {
		for _, e := range famRes[f].singles {
			single[e] = true
		}
	}
	seen := map[[2]int32]bool{}
	var r hitResult
	for e := range single {
		r.singles = append(r.singles, e)
	}
	slices.Sort(r.singles)
	for _, f := range fams {
		for _, pr := range famRes[f].pairs {
			if single[pr[0]] || single[pr[1]] {
				continue
			}
			a, b := pr[0], pr[1]
			ka, kb := p.elems[a].Kind, p.elems[b].Kind
			if ka == "hba" && kb == "hba" || ka == "fabric" && kb == "fabric" {
				continue
			}
			if ka == "hba" {
				a = p.anyHBA
			}
			if kb == "hba" {
				b = p.anyHBA
			}
			k := [2]int32{min(a, b), max(a, b)}
			if !seen[k] {
				seen[k] = true
				r.pairs = append(r.pairs, k)
			}
		}
	}
	return r
}

// SortPairs ranks pairs: VMs lost, then PVs, then hosts, then by name.
func SortPairs(ps []FailurePair) {
	sort.SliceStable(ps, func(i, j int) bool {
		a, b := ps[i], ps[j]
		if a.VMs != b.VMs {
			return a.VMs > b.VMs
		}
		if a.PVs != b.PVs {
			return a.PVs > b.PVs
		}
		if a.Hosts != b.Hosts {
			return a.Hosts > b.Hosts
		}
		if a.A.Value != b.A.Value {
			return a.A.Value < b.A.Value
		}
		if a.B.Value != b.B.Value {
			return a.B.Value < b.B.Value
		}
		return a.Site < b.Site
	})
}

func topClusters(m map[[2]string]int, n int) []PairCluster {
	out := make([]PairCluster, 0, len(m))
	for k, v := range m {
		out = append(out, PairCluster{VC: k[0], Cluster: k[1], VMs: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].VMs != out[j].VMs {
			return out[i].VMs > out[j].VMs
		}
		if out[i].Cluster != out[j].Cluster {
			return out[i].Cluster < out[j].Cluster
		}
		return out[i].VC < out[j].VC
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// pfPairs: PowerFlex keeps two copies of each block on two SDSs (two fault
// sets) of one protection domain, spread over all of them. So any two SDSs
// of a domain in different fault sets down together make some blocks of
// every volume of its 2-copy pools unavailable: one row per domain, judged
// by Impact itself with two such SDSs down (impact_pflex.go). Erasure-coded
// pools that survive two (5.x) come out as no loss there and get no row.
func (s *Snapshot) pfPairs(ctx context.Context, vcSite map[string]string) ([]FailurePair, error) {
	if !s.hasTable(ctx, "pflex_sds") {
		return nil, nil
	}
	type pd struct{ source, system, id, name string }
	type unit struct{ key, sds string }
	var pds []pd
	if err := s.each(ctx, "SELECT source, system, pd_id, name FROM pflex_pds ORDER BY system, name", func(rs *sql.Rows) error {
		var x pd
		if err := rs.Scan(&x.source, &x.system, &x.id, &x.name); err != nil {
			return err
		}
		pds = append(pds, x)
		return nil
	}); err != nil {
		return nil, err
	}
	var out []FailurePair
	for _, d := range pds {
		var units []unit
		seen := map[string]bool{}
		err := s.each(ctx, "SELECT name, COALESCE(NULLIF(fault_set,''), 'sds:' || sds_id) FROM pflex_sds WHERE source = ? AND pd_id = ? ORDER BY name", func(rs *sql.Rows) error {
			var u unit
			if err := rs.Scan(&u.sds, &u.key); err != nil {
				return err
			}
			if !seen[u.key] {
				seen[u.key] = true
				units = append(units, u)
			}
			return nil
		}, d.source, d.id)
		if err != nil {
			return nil, err
		}
		if len(units) < 2 {
			continue
		}
		im, err := s.ImpactMany(ctx, []Element{{"sds", d.system + "/" + units[0].sds}, {"sds", d.system + "/" + units[1].sds}})
		if err != nil {
			if IsUnknown(err) || IsBadElement(err) {
				continue
			}
			return nil, err
		}
		if im.PowerFlex == nil || im.PowerFlex.Verdict != PFLoseAccess || len(im.LoseAccess)+im.PowerFlex.PVCount == 0 {
			continue
		}
		what := "SDSs"
		if !strings.HasPrefix(units[0].key, "sds:") {
			what = "fault sets"
		}
		label := d.system + "/" + d.name
		bySite := map[string]*FailurePair{}
		get := func(site string) *FailurePair {
			if bySite[site] == nil {
				bySite[site] = &FailurePair{A: PairElem{Kind: "pfpd", Value: label, Label: "any SDS of " + label, Array: d.system},
					B: PairElem{Kind: "pfpd", Value: label, Label: "another SDS of " + label + " (other fault set)", Array: d.system}, Site: site,
					Note: fmt.Sprintf("PowerFlex keeps two copies on two %s of the domain: any two of its %d %s down together lose access.", what, len(units), what)}
			}
			return bySite[site]
		}
		hs := map[string]map[string]bool{}
		cl := map[string]map[[2]string]int{}
		for _, v := range im.LoseAccess {
			site := vcSite[v.VC]
			fp := get(site)
			fp.VMs++
			if hs[site] == nil {
				hs[site], cl[site] = map[string]bool{}, map[[2]string]int{}
			}
			if h := v.VC + "/" + v.Host; v.Host != "" && !hs[site][h] {
				hs[site][h] = true
				if len(fp.SampleHosts) < 5 {
					fp.SampleHosts = append(fp.SampleHosts, h)
				}
			}
			cl[site][[2]string{v.VC, v.Cluster}]++
			if len(fp.SampleVMs) < 5 {
				fp.SampleVMs = append(fp.SampleVMs, PairVM{VC: v.VC, Name: v.Name, Host: v.Host, Cluster: v.Cluster})
			}
		}
		if im.PowerFlex.PVCount > 0 {
			// PVs: at the system's site.
			fp := get(s.SiteOf(ctx, SitePFlex, d.system))
			fp.PVs += im.PowerFlex.PVCount
		}
		for site, fp := range bySite {
			fp.Hosts = len(hs[site])
			fp.Clusters = len(cl[site])
			fp.TopClusters = topClusters(cl[site], 3)
			out = append(out, *fp)
		}
	}
	return out, nil
}

func uniq32(x []int32) []int32 {
	slices.Sort(x)
	return slices.Compact(x)
}
