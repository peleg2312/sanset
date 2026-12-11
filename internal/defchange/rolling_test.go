package defchange

import (
	"math"
	"slices"
	"testing"
	"time"
)

// steps10 is unix seconds at 10-minute steps from a to b (step numbers).
func steps10(a, b int) []float64 {
	var out []float64
	for i := a; i <= b; i++ {
		out = append(out, float64(i*600))
	}
	return out
}

func at10(i int) time.Time { return time.Unix(int64(i*600), 0).UTC() }

// ONTAP automated nondisruptive upgrade: HA pair n1/n2 one night, n3/n4 the
// next; each node is an upgrade at its own giveback, the cluster one at the
// last node, all with the mixed-version window. Patch levels between pairs do
// not matter: the cluster moves when its lowest node does.
func TestRollingONTAP(t *testing.T) {
	old, nw := "NetApp Release 9.15.1P2: Tue Oct", "NetApp Release 9.18.1: Mon Dec"
	ss := []VersionSeries{
		// the lookback window overlaps both versions for a while (20 min)
		{System: "na1", Member: "n1", Version: old, Times: steps10(0, 101)},
		{System: "na1", Member: "n1", Version: nw, Times: steps10(100, 400)},
		{System: "na1", Member: "n2", Version: old, Times: steps10(0, 105)},
		{System: "na1", Member: "n2", Version: nw, Times: steps10(104, 400)},
		{System: "na1", Member: "n3", Version: old, Times: steps10(0, 250)},
		{System: "na1", Member: "n3", Version: nw, Times: steps10(250, 400)},
		{System: "na1", Member: "n4", Version: old, Times: steps10(0, 255)},
		{System: "na1", Member: "n4", Version: nw, Times: steps10(255, 400)},
		// a cluster that did not change, and one halfway (still mixed)
		{System: "na2", Member: "a", Version: old, Times: steps10(0, 400)},
		{System: "na3", Member: "a", Version: old, Times: steps10(0, 300)},
		{System: "na3", Member: "a", Version: nw, Times: steps10(300, 400)},
		{System: "na3", Member: "b", Version: old, Times: steps10(0, 400)},
	}
	ups := Rolling(PlatONTAP, ss)
	var nodes []Upgrade
	var cluster *Upgrade
	for i, u := range ups {
		switch {
		case u.System == "na1" && u.Scope == ScopeObject:
			nodes = append(nodes, u)
		case u.System == "na1" && u.Scope == ScopeSystem:
			if cluster != nil {
				t.Fatalf("two cluster upgrades: %+v", ups)
			}
			cluster = &ups[i]
		case u.System == "na2":
			t.Errorf("na2 did not change: %+v", u)
		}
	}
	if len(nodes) != 4 || cluster == nil {
		t.Fatalf("nodes %d, cluster %v: %+v", len(nodes), cluster, ups)
	}
	wantAt := map[string]int{"n1": 100, "n2": 104, "n3": 250, "n4": 255}
	for _, n := range nodes {
		if n.At != at10(wantAt[n.Object]) || n.From != "9.15.1P2" || n.To != "9.18.1" {
			t.Errorf("node %s: %+v", n.Object, n)
		}
		if n.Start != at10(wantAt[n.Object]-1) {
			t.Errorf("node %s: last old sample %s", n.Object, n.Start)
		}
		if n.MixedFrom != at10(99) || n.MixedTo != at10(255) {
			t.Errorf("node %s: mixed %s..%s, want the cluster's", n.Object, n.MixedFrom, n.MixedTo)
		}
	}
	if cluster.At != at10(255) || cluster.MixedFrom != at10(99) || !slices.Equal(cluster.Members, []string{"n1", "n2", "n3", "n4"}) {
		t.Errorf("cluster: %+v", *cluster)
	}
	// The cluster-wide 9.18.1 row is the cluster's, not each node's.
	if KnownFor(Builtin, *cluster, FamCapacity) == nil {
		t.Error("cluster upgrade should cross the 9.18.1 row")
	}
	if KnownFor(Builtin, nodes[0], FamCapacity) != nil {
		t.Error("a node's upgrade must not carry the cluster-wide row")
	}
	nodeRow := []Known{{Vendor: PlatONTAP, Version: "9.18.1", Scope: "node", Family: FamLatency, Metric: "x"}}
	if KnownFor(nodeRow, nodes[0], FamLatency) == nil || KnownFor(nodeRow, *cluster, FamLatency) != nil {
		t.Error("a node row is each node's")
	}
	// na3: one node on the new release, the cluster still mixed.
	for _, u := range ups {
		if u.System == "na3" {
			if u.Scope == ScopeSystem {
				t.Errorf("na3 is still mixed: %+v", u)
			} else if !u.MixedTo.IsZero() || u.MixedFrom != at10(299) {
				t.Errorf("na3 node: mixed %s..%s, want from its first node and still open", u.MixedFrom, u.MixedTo)
			}
		}
	}
}

// The takeover window: while node n2 is taken over (right after n1's
// giveback) n1 serves both and its latency is high. That is real and
// short, not a definition change: the step test leaves out the joined
// quiet span of the pair.
func TestTakeoverIgnored(t *testing.T) {
	c := DefaultStep()
	t1 := at
	n1 := Upgrade{Platform: PlatONTAP, System: "na1", Object: "n1", Scope: ScopeObject, Start: t1.Add(-10 * time.Minute), At: t1}
	n2 := Upgrade{Platform: PlatONTAP, System: "na1", Object: "n2", Scope: ScopeObject, Start: t1.Add(80 * time.Minute), At: t1.Add(110 * time.Minute)}
	all := []Upgrade{n1, n2}
	from, to := Quiet(n1, all, c.Gap)
	if !from.Equal(t1.Add(-40*time.Minute)) || !to.Equal(t1.Add(125*time.Minute)) {
		t.Fatalf("quiet %s..%s", from, to)
	}
	// n1's numbers: 1.0, high (3.0) while n2 is taken over, after: level (or a real definition step).
	mk := func(after float64) [][2]float64 {
		var out [][2]float64
		for i := -60; i <= 72; i++ {
			ts := t1.Add(time.Duration(i) * 5 * time.Minute)
			v := 1.0
			switch {
			case !ts.Before(t1) && !ts.After(to): // n2 taken over: n1 serves both
				v = 3
			case ts.After(to):
				v = after
			}
			out = append(out, [2]float64{float64(ts.Unix()), v + 0.02*math.Sin(float64(i))})
		}
		return out
	}
	flat := mk(1)
	if !DetectStep(flat, t1, c).Step {
		t.Fatal("test setup: the plain 15-minute gap should read the partner's takeover as a step")
	}
	if s := StepAround(flat, from, to, c); s.Step {
		t.Errorf("takeover window read as a step: %+v", s)
	}
	if s := StepAround(mk(1.5), from, to, c); !s.Step || s.After < 1.4 {
		t.Errorf("a real definition step at n1's giveback missed: %+v", s)
	}
	// A system upgrade (PowerMax) does not join neighbours.
	a := Upgrade{Platform: PlatPowerMax, System: "A1", Scope: ScopeSystem, Start: t1.Add(-10 * time.Minute), At: t1}
	if f, to := Quiet(a, []Upgrade{a, {Platform: PlatPowerMax, System: "A1", Scope: ScopeObject, At: t1.Add(time.Hour)}}, c.Gap); !f.Equal(t1.Add(-10*time.Minute)) || !to.Equal(t1.Add(15*time.Minute)) {
		t.Errorf("array quiet %s..%s", f, to)
	}
}

// MDS: a disruptive reload restarts the counters. Rates with the drop left
// out never read as a step; a real definition change after it still does.
func TestMDSReloadCounterReset(t *testing.T) {
	c := DefaultStep()
	mk := func(rateAfter float64) [][2]float64 {
		var out [][2]float64
		v := 1e6
		for i := -36; i <= 36; i++ {
			ts := float64(at.Unix()) + float64(i*300)
			switch {
			case i == 1: // reloaded: the counter starts again from 0
				v = 0
			case i > 1:
				v += rateAfter * 300
			default:
				v += 100 * 300
			}
			out = append(out, [2]float64{ts, v})
		}
		return out
	}
	raw := mk(100)
	if !DetectStep(raw, at, c).Step {
		t.Fatal("test setup: the raw counter drops at the reload")
	}
	rates, resets := CounterRates(raw)
	if resets != 1 {
		t.Fatalf("resets %d", resets)
	}
	if s := DetectStep(rates, at, c); s.Step {
		t.Errorf("reload read as a step: %+v", s)
	}
	if !ResetNear(raw, at.Add(-10*time.Minute), at.Add(15*time.Minute)) || ResetNear(raw, at.Add(time.Hour), at.Add(2*time.Hour)) {
		t.Error("ResetNear")
	}
	r2, _ := CounterRates(mk(160))
	if s := DetectStep(r2, at, c); !s.Step {
		t.Errorf("a step after the reload missed: %+v", s)
	}
}

// ESXi: host by host; each host its own upgrade at the build that saw it,
// the cluster's window open while a host is still on the old build.
func TestESXiPerHost(t *testing.T) {
	d := func(h int) time.Time { return at.Add(time.Duration(h) * time.Hour) }
	cs := []HostChange{
		{VC: "vc1", Cluster: "WEB", Host: "esx01", From: "8.0U3b", To: "8.0U3c", Since: d(0), At: d(1), StillOld: 1},
		{VC: "vc1", Cluster: "WEB", Host: "esx02", From: "8.0U3b", To: "8.0U3c", Since: d(1), At: d(2), StillOld: 1},
		{VC: "vc1", Cluster: "DB", Host: "esx10", From: "8.0U3b", To: "8.0U3c", Since: d(5), At: d(6)},
	}
	ups := HostUpgrades(cs)
	if len(ups) != 3 {
		t.Fatalf("%+v", ups)
	}
	for _, u := range ups {
		if u.Scope != ScopeObject || u.Platform != PlatESXi || u.System != "vc1" {
			t.Errorf("%+v", u)
		}
		switch u.Group {
		case "WEB":
			if !u.MixedFrom.Equal(d(0)) || !u.MixedTo.IsZero() {
				t.Errorf("WEB %s: mixed %s..%s, want open from the first host", u.Object, u.MixedFrom, u.MixedTo)
			}
		case "DB":
			if !u.MixedFrom.Equal(d(5)) || !u.MixedTo.Equal(d(6)) {
				t.Errorf("DB: mixed %s..%s", u.MixedFrom, u.MixedTo)
			}
		}
	}
	// Each host's quiet span is its own maintenance window, not its neighbours'
	// when they do not touch it.
	c := DefaultStep()
	f, to := Quiet(ups[0], ups, c.Gap)
	if !f.Equal(d(0)) || !to.Equal(d(2).Add(c.Gap)) { // esx02's maintenance (1h..2h) touches esx01's
		t.Errorf("esx01 quiet %s..%s", f, to)
	}
	f, to = Quiet(ups[2], ups, c.Gap)
	if !f.Equal(d(5)) || !to.Equal(d(6).Add(c.Gap)) {
		t.Errorf("esx10 quiet %s..%s", f, to)
	}
	// ESXi rows are per host by default.
	k := []Known{{Vendor: PlatESXi, Version: "8.0U3c", Family: FamLatency, Metric: "x"}}
	if KnownFor(k, ups[0], FamLatency) == nil {
		t.Error("ESXi row per host")
	}
	// A measured step on a host alone is real (a new driver can really change latency);
	// with a known row it is marked.
	lat := DetectStep(series(1, 1.6, 0.03, nil), at, c)
	steady := []Driver{{Name: "IOPS", Steady: true}}
	m := Marker{Platform: PlatESXi, Component: "ESXi", Object: "esx01"}
	Judge(&m, lat, steady, nil)
	NeedsKnown(&m)
	if m.Status != Real || m.Text != "" {
		t.Errorf("ESXi step without a known row: %s %s", m.Status, m.Why)
	}
	m = Marker{Platform: PlatESXi, Component: "ESXi", Object: "esx01"}
	Judge(&m, lat, steady, &k[0])
	NeedsKnown(&m)
	if m.Status != Marked {
		t.Errorf("ESXi step with a known row: %s %s", m.Status, m.Why)
	}
}

// PowerMax (and every single system): one upgrade per array; the Unisphere
// server, vCenter and Harvest the same way on their own series.
func TestRollingSingleSystem(t *testing.T) {
	ups := Rolling(PlatPowerMax, []VersionSeries{
		{System: "A1", Version: "6079.125.0", Times: steps10(0, 50)},
		{System: "A1", Version: "6079.175.0", Times: steps10(49, 100)},
		{System: "A2", Version: "6079.175.0", Times: steps10(0, 100)},
	})
	if len(ups) != 1 || ups[0].System != "A1" || ups[0].Scope != ScopeSystem || ups[0].At != at10(49) || ups[0].Start != at10(48) ||
		ups[0].MixedFrom != ups[0].Start || ups[0].MixedTo != ups[0].At {
		t.Fatalf("%+v", ups)
	}
	vcs := Rolling(PlatVCenter, []VersionSeries{
		{System: "vc1", Version: "8.0.3 build 24022515", Times: steps10(0, 10)},
		{System: "vc1", Version: "8.0.3 build 24322831", Times: steps10(11, 20)},
	})
	if len(vcs) != 1 || vcs[0].From != "8.0.3-24022515" || vcs[0].To != "8.0.3-24322831" {
		t.Fatalf("a vCenter patch is a new build: %+v", vcs)
	}
}

func TestSetScopes(t *testing.T) {
	s := NewSet([]Marker{
		{Platform: PlatONTAP, System: "na1", Object: "n1", Scope: ScopeObject, Family: FamLatency, Status: Marked, At: at, Before: 1, After: 2},
		{Platform: PlatUnisphere, System: "unis01", Scope: ScopeSystem, Family: FamLatency, Status: Marked, At: at, Before: 1, After: 1.5,
			Covers: []string{PlatPowerMax + "|A1"}},
	})
	if _, ok := s.Factor(PlatONTAP, "na1", FamLatency, at.Add(-time.Hour), at); ok {
		t.Error("one node's step cannot scale the cluster: left out")
	}
	if s.First(PlatONTAP, "na1", FamLatency, at.Add(-time.Hour), at) == nil {
		t.Error("the node marker still restarts the cluster's baselines")
	}
	if f, ok := s.Factor(PlatPowerMax, "A1", FamLatency, at.Add(-time.Hour), at); !ok || f != 1.5 {
		t.Errorf("a Unisphere marker covers its arrays: %v %v", f, ok)
	}
}
