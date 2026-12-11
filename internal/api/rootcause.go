package api

// Root causes for Home (docs/diagnosis.md): slow storage grouped by what is
// behind it, in the order the VM diagnosis rules things out (diagVerdict),
// cheap enough for the whole estate:
//
//   - a PowerMax array whose front-end directors are past their "bad" % busy
//     (every slow group zoned to such a director),
//   - a PowerMax array whose cache write pending is past its "bad" % (its slow
//     groups whose writes are slow and reads are not; writepend.go),
//   - an SRDF/S RDF group whose write time is high (its slow write-only groups),
//   - a PowerFlex pool (rebuilding or not),
//   - an ONTAP aggregate,
//   - slow-drain or over-used switch ports facing hosts,
//   - a UCS fabric interconnect whose uplinks are down, busy, counting
//     errors or under a major fault (fihome.go),
//   - lone slow storage groups (one row per array when it has three or more).
//
// Storage causes come from the arrays alone, so they stand while Aria is
// down. Each slow VM goes under the first cause on its path (PowerMax, then
// PowerFlex, ONTAP, the fabric), else the host side.

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// loneGroupsArray: an array with this many slow groups and no busy director
// shows as one row, not one row per group.
const loneGroupsArray = 3

// causeMembersMax: member names a cause sends (the count is in Objects).
const causeMembersMax = 50

// rcIn is what the root-cause rules read. Keys: PowerMax "array/sg",
// directors "array/FA-1D", PowerFlex "system/volume", pools "system/pool",
// ONTAP volumes "cluster/svm/volume".
type rcIn struct {
	dm            *topology.DeviceMap
	gNow, gNorm   map[string]float64
	ports         map[topology.GroupKey][]string
	dirBusy       map[string]float64
	pfNow, pfNorm map[string]float64
	pfPool        map[string]string
	rebuild       map[string]float64
	naNow, naNorm map[string]float64
	culprits      []CongestedPort
	slow          []string // slow VM keys, slowest first
	dirBad        float64
	// Write-only slowness (writepend.go): group read now (array/sg), array
	// cache write pending %, each group's synchronous RDF group (array/sg)
	// and the RDF groups' SRDF/S write time (array/rdf_group).
	gRead map[string]float64
	wp    map[string]float64
	sync  map[string]rdfSync
	rdfs  map[string]float64
	// UCS fabric interconnects (fihome.go): why each bad FI ("domain/A")
	// is a cause, and the FIs each host ("vc/host") goes through.
	fiBad   fiBad
	hostFIs map[string][]string
}

// rdfSync is a storage group's SRDF/S (or Metro) RDF group.
type rdfSync struct{ Group, Remote string }

// writeOnly: the group's reads are reported and under the slow line, so
// only its writes wait (no read baseline is kept estate-wide; the VM
// diagnosis has one).
func (in *rcIn) writeOnly(k string) bool {
	r, ok := in.gRead[k]
	return ok && r < lim().SlowMs
}

// srdfSlow: the group's SRDF/S write time is at least 1 ms and half its
// write response (the diagnosis rule without the 28-day normal).
func (in *rcIn) srdfSlow(k string) (rdfSync, float64, bool) {
	s, ok := in.sync[k]
	if !ok {
		return s, 0, false
	}
	arr, _, _ := strings.Cut(k, "/")
	t, ok := in.rdfs[arr+"/"+s.Group]
	return s, t, ok && t >= 1 && t >= 0.5*in.gNow[k]
}

// rcOut: the causes and each slow VM's cause key.
type rcOut struct {
	causes  map[string]*Cause
	vmCause map[string]string
	arrays  map[string]string // array -> its worst cause kind (director | array | group)
	// objCause: every slow storage object's cause key, by incident element
	// (sg:array/sg, pfvol:system/volume, navol:cluster/svm/volume). A cause
	// names at most causeMembersMax members; this holds all of them.
	objCause map[string]string
}

func slowIn(now, norm map[string]float64, k string) bool {
	n, ok := now[k]
	if !ok {
		return false
	}
	b, known := norm[k]
	return slowRule(n, b, known)
}

// rootCauses applies the rules. Pure, for tests.
func rootCauses(in rcIn) *rcOut {
	out := &rcOut{causes: map[string]*Cause{}, vmCause: map[string]string{}, arrays: map[string]string{}, objCause: map[string]string{}}
	// member adds one slow object to cause key.
	type mem struct {
		id       string
		now, nrm *float64
	}
	members := map[string][]mem{}
	cause := func(key string, c Cause) *Cause {
		if x, ok := out.causes[key]; ok {
			return x
		}
		c.Key = key
		out.causes[key] = &c
		return &c
	}
	groupCause := map[string]string{} // array/sg -> cause key
	// setArr keeps an array's worst cause kind: director, writepend, srdf, array, group.
	rank := map[string]int{"director": 5, "writepend": 4, "srdf": 3, "array": 2, "group": 1}
	setArr := func(arr, kind string) {
		if rank[kind] > rank[out.arrays[arr]] {
			out.arrays[arr] = kind
		}
	}
	// PowerMax: groups zoned to a busy director, then lone groups.
	lone := map[string][]string{}
	busyDirs := map[string]map[string]float64{} // array -> director -> % busy
	for k := range in.gNow {
		if !slowIn(in.gNow, in.gNorm, k) {
			continue
		}
		arr, g, _ := strings.Cut(k, "/")
		hit := false
		for _, p := range in.ports[topology.GroupKey{Array: arr, Group: g}] {
			d := topology.Director(p)
			if b, ok := in.dirBusy[arr+"/"+d]; ok && b >= in.dirBad {
				if busyDirs[arr] == nil {
					busyDirs[arr] = map[string]float64{}
				}
				busyDirs[arr][d] = b
				hit = true
			}
		}
		if hit {
			groupCause[k] = "director:" + arr
			continue
		}
		if in.writeOnly(k) {
			if p, ok := in.wp[arr]; ok && p >= wpBad {
				c := cause("writepend:"+arr, Cause{Kind: "writepend", Platform: "powermax", Array: arr})
				v := round2(p)
				c.Pending = &v
				groupCause[k] = c.Key
				setArr(arr, "writepend")
				continue
			}
			if s, rt, ok := in.srdfSlow(k); ok {
				c := cause("srdf:"+arr+"/"+s.Group, Cause{Kind: "srdf", Platform: "powermax", Array: arr, Group: s.Group, Remote: s.Remote})
				if c.RDFTime == nil || rt > *c.RDFTime {
					v := round2(rt)
					c.RDFTime = &v
				}
				groupCause[k] = c.Key
				setArr(arr, "srdf")
				continue
			}
		}
		lone[arr] = append(lone[arr], g)
	}
	for arr, dirs := range busyDirs {
		c := cause("director:"+arr, Cause{Kind: "director", Platform: "powermax", Array: arr})
		for d, b := range dirs {
			c.Items = append(c.Items, d)
			if c.Busy == nil || b > *c.Busy {
				v := round2(b)
				c.Busy = &v
			}
		}
		slices.SortFunc(c.Items, func(a, b string) int { return cmp.Or(cmp.Compare(dirs[b], dirs[a]), cmp.Compare(a, b)) })
		setArr(arr, "director")
	}
	for arr, gs := range lone {
		if len(gs) >= loneGroupsArray {
			cause("array:"+arr, Cause{Kind: "array", Platform: "powermax", Array: arr})
			for _, g := range gs {
				groupCause[arr+"/"+g] = "array:" + arr
			}
			setArr(arr, "array")
			continue
		}
		for _, g := range gs {
			k := arr + "/" + g
			cause("group:"+k, Cause{Kind: "group", Platform: "powermax", Array: arr, Group: g})
			groupCause[k] = "group:" + k
		}
		setArr(arr, "group")
	}
	for k, ck := range groupCause {
		out.objCause["sg:"+k] = ck
		_, g, _ := strings.Cut(k, "/")
		members[ck] = append(members[ck], mem{g, ptr(in.gNow, k), ptr(in.gNorm, k)})
	}
	// PowerFlex: slow volumes by pool.
	pfCause := map[string]string{}
	for k := range in.pfNow {
		if !slowIn(in.pfNow, in.pfNorm, k) {
			continue
		}
		sys, vol, _ := strings.Cut(k, "/")
		pool := in.pfPool[k]
		key := "pool:" + sys + "/" + pool
		c := cause(key, Cause{Kind: "pool", Platform: "powerflex", Array: sys, Group: pool})
		if r := in.rebuild[sys+"/"+pool]; r > 0 {
			c.Rebuilding = true
		}
		pfCause[k] = key
		out.objCause["pfvol:"+k] = key
		members[key] = append(members[key], mem{vol, ptr(in.pfNow, k), ptr(in.pfNorm, k)})
	}
	// ONTAP: slow volumes by aggregate.
	naCause := map[string]string{}
	for k := range in.naNow {
		if !slowIn(in.naNow, in.naNorm, k) {
			continue
		}
		cl, rest, _ := strings.Cut(k, "/")
		aggr := ""
		if in.dm != nil {
			aggr = in.dm.NAAggr[k]
		}
		key := "aggr:" + cl + "/" + aggr
		cause(key, Cause{Kind: "aggr", Platform: "netapp", Array: cl, Group: aggr})
		naCause[k] = key
		out.objCause["navol:"+k] = key
		members[key] = append(members[key], mem{rest, ptr(in.naNow, k), ptr(in.naNorm, k)})
	}
	for key, ms := range members {
		c := out.causes[key]
		sort.Slice(ms, func(i, j int) bool {
			return cmp.Or(cmp.Compare(deref(ms[j].now), deref(ms[i].now)), cmp.Compare(ms[i].id, ms[j].id)) < 0
		})
		c.Objects = len(ms)
		c.Measure = Measure{ms[0].now, ms[0].nrm}
		for _, m := range ms[:min(len(ms), causeMembersMax)] {
			c.Members = append(c.Members, m.id)
		}
		if c.Kind == "group" {
			c.Members = nil // the group is the cause
		}
	}
	// Fabric: host-facing culprit ports, by cause.
	hostFab := map[string]string{} // vc/host -> cause key
	for _, p := range in.culprits {
		if p.Role != "culprit" || p.Kind != "host" || p.Host == "" {
			continue
		}
		key := "fabric:" + p.Cause
		c := cause(key, Cause{Kind: "fabric", Platform: "fabric", Group: p.Cause})
		c.Objects++
		if len(c.Members) < causeMembersMax {
			c.Members = append(c.Members, p.Switch+" "+p.Port)
		}
		if _, ok := hostFab[p.Host]; !ok {
			c.Hosts++
		}
		hostFab[p.Host] = key
	}
	// FIs: a bad fabric interconnect, for the hosts behind it.
	hostFI := map[string]string{} // vc/host -> cause key
	for hk, fis := range in.hostFIs {
		for _, f := range fis {
			why, ok := in.fiBad[f]
			if !ok {
				continue
			}
			dom, side, _ := strings.Cut(f, "/")
			key := "fi:" + f
			c := cause(key, Cause{Kind: "fi", Platform: "fabric", Array: dom, Group: side, Items: []string{why}})
			c.Hosts++
			if cur, ok := hostFI[hk]; !ok || key < cur {
				hostFI[hk] = key
			}
		}
	}
	// VMs: every VM on a cause counts toward it (no Aria needed); a slow
	// VM goes under the first cause on its path.
	slowSet := make(map[string]bool, len(in.slow))
	for _, k := range in.slow {
		slowSet[k] = true
	}
	var touched []string
	if in.dm != nil {
		for _, v := range in.dm.VMs {
			touched = touched[:0]
			var pm, pmNow, pf, pfNow, na, naNow = "", -1.0, "", -1.0, "", -1.0
			read := false // some array reports latency for one of its LUNs
			for _, li := range v.LUNs {
				l := &in.dm.LUNs[li]
				for _, g := range l.Groups {
					k := l.Array + "/" + g
					_, ok := in.gNow[k]
					read = read || ok
					if ck, ok := groupCause[k]; ok {
						touched = append(touched, ck)
						if n := in.gNow[k]; n > pmNow {
							pm, pmNow = ck, n
						}
					}
				}
				if l.PFVolume != "" {
					k := l.PFSystem + "/" + l.PFVolume
					_, ok := in.pfNow[k]
					read = read || ok
					if ck, ok := pfCause[k]; ok {
						touched = append(touched, ck)
						if n := in.pfNow[k]; n > pfNow {
							pf, pfNow = ck, n
						}
					}
				}
				if l.NAVolume != "" {
					k := l.NACluster + "/" + l.NASVM + "/" + l.NAVolume
					_, ok := in.naNow[k]
					read = read || ok
					if ck, ok := naCause[k]; ok {
						touched = append(touched, ck)
						if n := in.naNow[k]; n > naNow {
							na, naNow = ck, n
						}
					}
				}
			}
			hk := vmKey(v.VC, v.Host)
			if ck, ok := hostFab[hk]; ok {
				touched = append(touched, ck)
			}
			if ck, ok := hostFI[hk]; ok {
				touched = append(touched, ck)
			}
			slices.Sort(touched)
			for _, ck := range slices.Compact(touched) {
				out.causes[ck].VMsOn++
			}
			ref := vmKey(v.VC, v.Name)
			if !slowSet[ref] {
				continue
			}
			ck := cmp.Or(pm, pf, na, hostFab[hk], hostFI[hk])
			if ck == "" && (!read && len(v.LUNs) > 0 || v.Unplaced > 0) {
				// No array reports for its LUNs (not configured, or not polled), or some
				// of its devices are on no array SANset knows (its inventory not read
				// yet, e.g. a Unisphere down since the collector started): "host side,
				// storage normal" would be a guess. Slow, with no cause named.
				continue
			}
			if ck == "" {
				ck = "host:" + hk
				cause(ck, Cause{Kind: "host", Host: v.Host})
			}
			out.vmCause[ref] = ck
		}
	}
	for _, ref := range in.slow { // slowest first
		ck, ok := out.vmCause[ref]
		if !ok {
			continue
		}
		c := out.causes[ck]
		c.Count++
		if c.byVC == nil {
			c.byVC = map[string]int{}
		}
		vc, _ := splitVMKey(ref)
		c.byVC[vc]++
		if len(c.VMs) < 12 {
			c.VMs = append(c.VMs, ref)
		}
	}
	return out
}

// causeOrder: storage and fabric causes first (busy fronts ends, pools and
// aggregates before lone groups), each by the VMs on it; the host side last.
func causeOrder(a, b Cause) int {
	if (a.Kind == "host") != (b.Kind == "host") {
		if a.Kind == "host" {
			return 1
		}
		return -1
	}
	return cmp.Or(cmp.Compare(max(b.VMsOn, b.Count), max(a.VMsOn, a.Count)), cmp.Compare(b.Count, a.Count), cmp.Compare(a.Key, b.Key))
}

// naLoneVolume is the volume of an aggregate cause with exactly one slow volume ("" otherwise).
// Members are "svm/volume".
func naLoneVolume(c Cause) string {
	if c.Kind != "aggr" || c.Objects != 1 || len(c.Members) != 1 {
		return ""
	}
	_, v, ok := strings.Cut(c.Members[0], "/")
	if !ok {
		return c.Members[0]
	}
	return v
}

// causeText names a cause in a few words, for the report and AI answers.
func causeText(c Cause) string {
	switch c.Kind {
	case "director":
		return "busy FE directors on PowerMax " + c.Array
	case "array":
		return "slow storage groups on PowerMax " + c.Array
	case "writepend":
		return fmt.Sprintf("PowerMax %s cache write pending %s, writes slow", c.Array, pctText(c.Pending))
	case "srdf":
		t := "SRDF/S RDF group " + c.Group + " on PowerMax " + c.Array
		if c.Remote != "" {
			t += " to " + c.Remote
		}
		return t + fmt.Sprintf(", remote write time %s", msText(c.RDFTime))
	case "group":
		return "storage group " + c.Group + " on " + c.Array
	case "pool":
		if c.Rebuilding {
			return "PowerFlex " + c.Array + " pool " + c.Group + " rebuilding"
		}
		return "PowerFlex " + c.Array + " pool " + c.Group
	case "aggr":
		// One slow volume is that volume's problem (a QoS limit, its own load), not the aggregate's:
		// name it, as a lone slow PowerMax storage group is named. Several: say what was found
		// (slow volumes on one aggregate), not that the aggregate is the fault.
		if v := naLoneVolume(c); v != "" {
			t := "NetApp " + c.Array + " volume " + v
			if c.Group != "" {
				t += " (aggregate " + c.Group + ")"
			}
			return t
		}
		if c.Group == "" {
			return "NetApp " + c.Array + " volumes"
		}
		if c.Objects > 1 {
			return fmt.Sprintf("NetApp %s: %d slow volumes on aggregate %s", c.Array, c.Objects, c.Group)
		}
		return "NetApp " + c.Array + " aggregate " + c.Group
	case "fabric":
		if c.Group == "slow-drain" {
			return "slow drain on host switch ports"
		}
		return "busy host switch ports"
	case "fi":
		t := "UCS FI-" + c.Group + " of " + c.Array
		if len(c.Items) > 0 {
			t += ": " + c.Items[0]
		}
		return t
	}
	return "host or fabric"
}
