package api

// Root causes for Home (docs/home.md): slow storage grouped by what is
// behind it, in the order the VM diagnosis rules things out (diagVerdict),
// cheap enough for the whole estate:
//
//   - a PowerMax array whose front-end directors are past their "bad" % busy
//     (every slow group zoned to such a director),
//   - a PowerFlex pool (rebuilding or not),
//   - an ONTAP aggregate,
//   - slow-drain or over-used switch ports facing hosts,
//   - lone slow storage groups (one row per array when it has three or more).
//
// Storage causes come from the arrays alone, so they stand while Aria is
// down. Each slow VM goes under the first cause on its path (PowerMax, then
// PowerFlex, ONTAP, the fabric), else the host side.

import (
	"cmp"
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
}

// rcOut: the causes and each slow VM's cause key.
type rcOut struct {
	causes  map[string]*Cause
	vmCause map[string]string
	arrays  map[string]string // array -> its worst cause kind (director | array | group)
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
	out := &rcOut{causes: map[string]*Cause{}, vmCause: map[string]string{}, arrays: map[string]string{}}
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
		out.arrays[arr] = "director"
	}
	for arr, gs := range lone {
		if len(gs) >= loneGroupsArray {
			cause("array:"+arr, Cause{Kind: "array", Platform: "powermax", Array: arr})
			for _, g := range gs {
				groupCause[arr+"/"+g] = "array:" + arr
			}
			if out.arrays[arr] == "" {
				out.arrays[arr] = "array"
			}
			continue
		}
		for _, g := range gs {
			k := arr + "/" + g
			cause("group:"+k, Cause{Kind: "group", Platform: "powermax", Array: arr, Group: g})
			groupCause[k] = "group:" + k
		}
		if out.arrays[arr] == "" {
			out.arrays[arr] = "group"
		}
	}
	for k, ck := range groupCause {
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
			for _, li := range v.LUNs {
				l := &in.dm.LUNs[li]
				for _, g := range l.Groups {
					k := l.Array + "/" + g
					if ck, ok := groupCause[k]; ok {
						touched = append(touched, ck)
						if n := in.gNow[k]; n > pmNow {
							pm, pmNow = ck, n
						}
					}
				}
				if l.PFVolume != "" {
					k := l.PFSystem + "/" + l.PFVolume
					if ck, ok := pfCause[k]; ok {
						touched = append(touched, ck)
						if n := in.pfNow[k]; n > pfNow {
							pf, pfNow = ck, n
						}
					}
				}
				if l.NAVolume != "" {
					k := l.NACluster + "/" + l.NASVM + "/" + l.NAVolume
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
			slices.Sort(touched)
			for _, ck := range slices.Compact(touched) {
				out.causes[ck].VMsOn++
			}
			ref := vmKey(v.VC, v.Name)
			if !slowSet[ref] {
				continue
			}
			ck := cmp.Or(pm, pf, na, hostFab[hk])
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

// causeText names a cause in a few words, for the report and AI answers.
func causeText(c Cause) string {
	switch c.Kind {
	case "director":
		return "busy FE directors on PowerMax " + c.Array
	case "array":
		return "slow storage groups on PowerMax " + c.Array
	case "group":
		return "storage group " + c.Group + " on " + c.Array
	case "pool":
		if c.Rebuilding {
			return "PowerFlex " + c.Array + " pool " + c.Group + " rebuilding"
		}
		return "PowerFlex " + c.Array + " pool " + c.Group
	case "aggr":
		if c.Group == "" {
			return "NetApp " + c.Array + " volumes"
		}
		return "NetApp " + c.Array + " aggregate " + c.Group
	case "fabric":
		if c.Group == "slow-drain" {
			return "slow drain on host switch ports"
		}
		return "busy host switch ports"
	}
	return "host or fabric"
}
