package defchange

import (
	"math"
	"slices"
	"sort"
	"time"
)

// How each vendor upgrades, and so where and when SANset marks a change
// (docs/definition-changes.md, "How SANset knows it was upgraded").
//
//   - ONTAP (automated nondisruptive upgrade): HA pair by HA pair (batches of
//     pairs from 8 nodes). A node is taken over by its partner, reboots on the
//     new release and gets its storage back (giveback); then the partner.
//     The cluster runs mixed versions until the last node is done. Each node
//     is marked at its own giveback; the takeover before it (load on the
//     partner: real, short) is left out. A cluster-wide change (a
//     known-changes row of scope system) is marked when the last node is done.
//   - PowerMax: the new code is loaded director by director and activated on
//     all of them at once: one marker per array.
//   - PowerFlex: rolling SDS by SDS, but SANset reads only the system's
//     version: one marker per system, at the system's version change.
//   - MDS: per switch; ISSU keeps the data plane, a disruptive reload restarts
//     the counters. Counter numbers are rates, and a drop is a restart, never a step.
//   - ESXi: host by host (maintenance mode, VMs moved by vMotion): one marker
//     per host, at the topology build that saw its new build.
//   - Unisphere, vCenter, Aria, Harvest: the source itself; one marker for
//     everything it reports.

// Scopes of an upgrade and a marker.
const (
	ScopeObject = "object" // one member: an ONTAP node, an ESXi host
	ScopeSystem = "system" // an array, a switch, a PowerFlex system, a source, an ONTAP cluster at its last node
)

// Vendor is how one platform upgrades, for the step test.
type Vendor struct {
	// Rolling: members upgrade one by one (ONTAP nodes, ESXi hosts). Their
	// neighbours' left-out spans join the object's own (an HA partner's
	// takeover right after a giveback).
	Rolling bool
	// Pad is left out before the object's last sample on the old version
	// (ONTAP: the takeover comes before the node reboots on the new release).
	Pad time.Duration
	// Join: another member's span that starts within this of the object's
	// is joined (ONTAP: the HA partner is taken over right after a giveback,
	// and its own last old sample comes only when it reboots).
	Join time.Duration
	// Counters: the numbers are counters, read as rates; a drop is a restart.
	Counters bool
	// NeedKnown: a measured step alone is not marked, only with a
	// known-changes row (ESXi: a new build often brings a new HBA driver,
	// which really changes latency; that must stay visible).
	NeedKnown bool
}

// Vendors by platform. Gap (StepCfg) is left out after the first new sample.
var Vendors = map[string]Vendor{
	PlatONTAP:     {Rolling: true, Pad: 30 * time.Minute, Join: time.Hour},
	PlatESXi:      {Rolling: true, NeedKnown: true},
	PlatPowerMax:  {},
	PlatPowerFlex: {},
	PlatMDS:       {Counters: true},
	PlatUnisphere: {},
	PlatVCenter:   {},
	PlatAria:      {},
	PlatHarvest:   {},
}

type sample struct {
	t float64
	v string
}

// timeline is one member's version at each sample: the newest version that
// appeared among the ones present (the overlap of two series while a
// lookback window holds both does not flap).
func timeline(vs map[string][]float64) []sample {
	first := map[string]float64{}
	at := map[float64][]string{}
	for v, ts := range vs {
		for _, t := range ts {
			if f, ok := first[v]; !ok || t < f {
				first[v] = t
			}
			at[t] = append(at[t], v)
		}
	}
	out := make([]sample, 0, len(at))
	for t, list := range at {
		best, bt := "", -1.0
		for _, v := range list {
			if f := first[v]; f > bt || f == bt && Compare(v, best) > 0 {
				best, bt = v, f
			}
		}
		out = append(out, sample{t, best})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].t < out[j].t })
	return out
}

func unix(t float64) time.Time { return time.Unix(int64(t), 0).UTC() }

// Rolling turns version series into upgrades. A system whose series carry no
// Member (an array, a switch, a source) has one system upgrade per version
// change. A system with Members (ONTAP nodes) has one object upgrade per
// member at its own change, and one system upgrade when the lowest member
// version changes: the last member is done (the cluster's effective
// version). Every upgrade carries the system's mixed-version window.
func Rolling(platform string, ss []VersionSeries) []Upgrade {
	type key struct{ sys, mem string }
	vers := map[key]map[string][]float64{}
	members := map[string]map[string]bool{}
	for _, s := range ss {
		v := CleanVersion(s.Version)
		if s.System == "" || v == "" || len(s.Times) == 0 {
			continue
		}
		k := key{s.System, s.Member}
		if vers[k] == nil {
			vers[k] = map[string][]float64{}
		}
		vers[k][v] = append(vers[k][v], s.Times...)
		if members[s.System] == nil {
			members[s.System] = map[string]bool{}
		}
		members[s.System][s.Member] = true
	}
	names := make([]string, 0, len(members))
	for n := range members {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []Upgrade
	for _, sys := range names {
		mems := make([]string, 0, len(members[sys]))
		for m := range members[sys] {
			mems = append(mems, m)
		}
		sort.Strings(mems)
		lines := map[string][]sample{}
		var objs []Upgrade
		for _, m := range mems {
			tl := timeline(vers[key{sys, m}])
			lines[m] = tl
			for i := 1; i < len(tl); i++ {
				if tl[i].v != tl[i-1].v {
					objs = append(objs, Upgrade{Platform: platform, System: sys, Object: m, Scope: ScopeObject,
						From: tl[i-1].v, To: tl[i].v, At: unix(tl[i].t), Start: unix(tl[i-1].t)})
				}
			}
		}
		sort.SliceStable(objs, func(i, j int) bool { return objs[i].At.Before(objs[j].At) })
		single := len(mems) == 1 && mems[0] == ""
		if single {
			for _, u := range objs {
				u.Object, u.Scope, u.MixedFrom, u.MixedTo = "", ScopeSystem, u.Start, u.At
				out = append(out, u)
			}
			continue
		}
		// The system: the lowest member version at each sample (carried over gaps).
		var ts []float64
		seen := map[float64]bool{}
		for _, tl := range lines {
			for _, x := range tl {
				if !seen[x.t] {
					seen[x.t] = true
					ts = append(ts, x.t)
				}
			}
		}
		sort.Float64s(ts)
		idx := map[string]int{}
		cur := map[string]string{}
		var sysUps []Upgrade
		prev, prevT, lastChange := "", 0.0, math.Inf(-1)
		for _, t := range ts {
			for _, m := range mems {
				tl := lines[m]
				for idx[m] < len(tl) && tl[idx[m]].t <= t {
					cur[m] = tl[idx[m]].v
					idx[m]++
				}
			}
			low := ""
			for _, v := range cur {
				if low == "" || Compare(v, low) < 0 {
					low = v
				}
			}
			if prev != "" && low != prev {
				u := Upgrade{Platform: platform, System: sys, Scope: ScopeSystem, From: prev, To: low, At: unix(t), Start: unix(prevT), MixedFrom: unix(prevT), MixedTo: unix(t)}
				for _, o := range objs { // the members that moved since the last system change
					if float64(o.At.Unix()) > lastChange && !o.At.After(u.At) {
						if o.Start.Before(u.MixedFrom) {
							u.MixedFrom = o.Start
						}
						if !slices.Contains(u.Members, o.Object) {
							u.Members = append(u.Members, o.Object)
						}
					}
				}
				sysUps = append(sysUps, u)
				lastChange = t
			}
			prev, prevT = low, t
		}
		// Each member upgrade carries its system's window; one after the last
		// system change: still mixed (MixedTo zero) from the first of them.
		var open time.Time
		for i := range objs {
			o := &objs[i]
			done := false
			for _, u := range sysUps {
				if !o.At.After(u.At) && !o.At.Before(u.MixedFrom) {
					o.MixedFrom, o.MixedTo, done = u.MixedFrom, u.MixedTo, true
					break
				}
			}
			if !done && float64(o.At.Unix()) > lastChange && (open.IsZero() || o.Start.Before(open)) {
				open = o.Start
			}
		}
		for i := range objs {
			if objs[i].MixedFrom.IsZero() {
				objs[i].MixedFrom = open
			}
		}
		out = append(out, objs...)
		out = append(out, sysUps...)
	}
	return out
}

// Quiet is the span the step test leaves out around u: from Pad before its
// last old sample to gap after its first new one, joined with the same span
// of every other member upgrade of its system that touches it (rolling
// vendors: the HA partner's takeover right after this node's giveback, the
// other nodes of a batch). The window before ends at from, the one after
// starts at to.
func Quiet(u Upgrade, all []Upgrade, gap time.Duration) (from, to time.Time) {
	v := Vendors[u.Platform]
	start := u.Start
	if start.IsZero() || start.After(u.At) {
		start = u.At
	}
	from, to = start.Add(-v.Pad), u.At.Add(gap)
	if !v.Rolling {
		return from, to
	}
	for changed := true; changed; {
		changed = false
		for _, o := range all {
			if o.Platform != u.Platform || o.System != u.System || o.Scope != ScopeObject {
				continue
			}
			os := o.Start
			if os.IsZero() || os.After(o.At) {
				os = o.At
			}
			f, t := os.Add(-v.Pad), o.At.Add(gap)
			if t.Add(v.Join).Before(from) || f.After(to.Add(v.Join)) {
				continue
			}
			if f.Before(from) {
				from, changed = f, true
			}
			if t.After(to) {
				to, changed = t, true
			}
		}
	}
	return from, to
}

// NeedsKnown turns a marked step of a NeedKnown vendor with no known-changes
// row into a real change.
func NeedsKnown(m *Marker) {
	if !Vendors[m.Platform].NeedKnown || m.Status != Marked || m.Known != nil {
		return
	}
	m.Status, m.Text = Real, ""
	m.Why += "; a new " + m.Component + " build can really change this (a new driver), so only a known-changes row marks it: not marked"
}

// CounterRates turns a counter's samples into per-second rates. A drop is a
// restart (an MDS reload, a counter cleared): that interval has no rate, so
// it can never read as a step. resets counts them.
func CounterRates(pts [][2]float64) (out [][2]float64, resets int) {
	for i := 1; i < len(pts); i++ {
		a, b := pts[i-1], pts[i]
		dt := b[0] - a[0]
		if dt <= 0 || math.IsNaN(a[1]) || math.IsNaN(b[1]) {
			continue
		}
		if b[1] < a[1] {
			resets++
			continue
		}
		out = append(out, [2]float64{b[0], (b[1] - a[1]) / dt})
	}
	return out, resets
}

// ResetNear: a counter dropped between from and to (a reload at the upgrade).
func ResetNear(pts [][2]float64, from, to time.Time) bool {
	f, t := float64(from.Unix()), float64(to.Unix())
	for i := 1; i < len(pts); i++ {
		if pts[i][0] >= f && pts[i][0] <= t && pts[i][1] < pts[i-1][1] {
			return true
		}
	}
	return false
}

// HostChange is one ESXi host's build change from the topology's version
// history: Since is the last build that saw the old one, At the first that
// saw the new one (hourly builds: the host was in maintenance mode in between).
type HostChange struct {
	VC, Cluster, Host string
	From, To          string
	Since, At         time.Time
	// StillOld: hosts of the same cluster still on From now (0: the cluster is done).
	StillOld int
}

// HostUpgrades: one object upgrade per host (System is the vCenter); the
// mixed window is the cluster's, from its first host off From to its last on
// To (still mixed while StillOld > 0).
func HostUpgrades(cs []HostChange) []Upgrade {
	type ck struct{ vc, cl, from, to string }
	win := map[ck][2]time.Time{}
	still := map[ck]int{}
	for _, c := range cs {
		k := ck{c.VC, c.Cluster, c.From, c.To}
		w, ok := win[k]
		if !ok || c.Since.Before(w[0]) {
			w[0] = c.Since
		}
		if !ok || c.At.After(w[1]) {
			w[1] = c.At
		}
		win[k] = w
		still[k] = max(still[k], c.StillOld)
	}
	out := make([]Upgrade, 0, len(cs))
	for _, c := range cs {
		k := ck{c.VC, c.Cluster, c.From, c.To}
		u := Upgrade{Platform: PlatESXi, System: c.VC, Object: c.Host, Group: c.Cluster, Scope: ScopeObject,
			From: c.From, To: c.To, At: c.At, Start: c.Since, MixedFrom: win[k][0]}
		if still[k] == 0 {
			u.MixedTo = win[k][1]
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].Object < out[j].Object
	})
	return out
}
