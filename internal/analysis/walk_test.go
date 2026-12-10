package analysis

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
)

func TestRobustNormAndSigCorr(t *testing.T) {
	flat := Series{2, 2, 2, 2, 2, 2}
	if RobustNorm(flat, 4) != nil {
		t.Error("flat series normalized")
	}
	spike := Series{1, 1.1, 0.9, 1, 1.05, 0.95, 1, 500}
	n := RobustNorm(spike, 4)
	if n[7] != 4 {
		t.Errorf("spike not clipped: %v", n[7])
	}
	a := Series{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if c := SigCorr(a, a); math.Abs(c-1) > 1e-9 {
		t.Errorf("self corr %v", c)
	}
	neg := Series{10, 9, 8, 7, 6, 5, 4, 3, 2, 1}
	if c := SigCorr(a, neg); math.Abs(c-1) > 1e-9 {
		t.Errorf("absolute corr %v", c)
	}
	// Weak correlation over 10 points is chance: 0.
	weak := Series{3, 1, 4, 1, 5, 9, 2, 6, 5, 3}
	if c := SigCorr(a, weak); c != 0 {
		t.Errorf("weak corr counted: %v", c)
	}
	if c := SigCorr(Series{1, 2, 3}, Series{1, 2, 3}); !math.IsNaN(c) {
		t.Errorf("too few points: %v", c)
	}
}

// TestWalkSmall: two hosts on one storage group; the group is off and moves
// with the VMs, the hosts are quiet. The group ranks first, above the array
// over it, and the walk converges.
func TestWalkSmall(t *testing.T) {
	n := 37
	ramp := func(base, step float64, at int) Series {
		s := make(Series, n)
		for i := range s {
			s[i] = base * (1 + 0.05*math.Sin(float64(i)*1.7))
			if i >= at {
				s[i] += step
			}
		}
		return s
	}
	nodes := []WalkNode{
		{Key: "array:A", Series: ramp(10, 0.5, 0), MinSpread: 5, All: 100},                     // 0 cache WP, flat-ish
		{Key: "sg:A/G", Series: ramp(1, 6, 28), MinSpread: 0.05, All: 10, Parents: []int32{0}}, // 1
		{Key: "host:h1", All: 20}, // 2
		{Key: "host:h2", All: 20}, // 3
	}
	for i := 0; i < 8; i++ {
		h := int32(2 + i%2)
		nodes = append(nodes, WalkNode{Key: fmt.Sprintf("vm:%d", i), VM: true, Series: ramp(1, 6+float64(i)/4, 28), Normal: 1, MinSpread: 0.05, Parents: []int32{h, 1}})
	}
	nodes[1].Slow, nodes[2].Slow, nodes[3].Slow, nodes[0].Slow = 8, 4, 4, 8
	r := Walk(nodes, WalkOpts{})
	if !r.Converged || len(r.Rank) == 0 || nodes[r.Rank[0]].Key != "sg:A/G" {
		t.Fatalf("rank %v converged %v", keys(nodes, r.Rank), r.Converged)
	}
	if c := r.Nodes[1].Corr; !(c > 0.8) {
		t.Errorf("group corr %v", c)
	}
	sum := 0.0
	for _, i := range r.Rank {
		sum += r.Nodes[i].Score
	}
	if math.Abs(sum-1) > 1e-6 {
		t.Errorf("scores sum %v", sum)
	}
}

func keys(nodes []WalkNode, ids []int32) []string {
	var out []string
	for _, i := range ids {
		out = append(out, nodes[i].Key)
	}
	return out
}

// plantedEstate is a small SAN with one planted cause, for the evaluation.
type plantedEstate struct {
	nodes  []WalkNode
	cause  string
	bubble string // BubbleUp's top element on the same slow set
}

// planted builds the estate: 3 arrays x 4 directors x 4 FE ports, 30
// storage groups (each zoned to 4 ports on 2 directors), 120 devices, 60
// hosts in 4 clusters, 2 fabrics x 2 switches x host ports, 900 VMs. kind is
// what fails. Symptoms spread the way they do in a SAN: a slow director
// slows the groups behind it (their latency is their VMs'), a slow-drain
// port slows only its host's VMs. Decoys: 3 unrelated elements go off at
// another time, and 3% of all VMs are slow for their own reasons.
func planted(seed uint64, kind string, hard bool) plantedEstate {
	rng := rand.New(rand.NewPCG(seed, 99))
	const n = 37
	var nodes []WalkNode
	add := func(key string, parents ...int32) int32 {
		nodes = append(nodes, WalkNode{Key: key, Parents: parents})
		return int32(len(nodes) - 1)
	}
	var arrays, dirs, feps, sgs, luns, clusters, fabrics, switches, ports, hosts []int32
	for a := 0; a < 3; a++ {
		ai := add(fmt.Sprintf("array:%d", a))
		arrays = append(arrays, ai)
		for d := 0; d < 4; d++ {
			di := add(fmt.Sprintf("director:%d/FA-%d", a, d), ai)
			dirs = append(dirs, di)
			for p := 0; p < 4; p++ {
				feps = append(feps, add(fmt.Sprintf("feport:%d/FA-%d:%d", a, d, p), di))
			}
		}
	}
	for g := 0; g < 30; g++ {
		a := g % 3
		d1, d2 := rng.IntN(4), rng.IntN(4)
		var ps []int32
		for _, d := range []int{d1, d2} {
			p := rng.IntN(4)
			ps = append(ps, feps[a*16+d*4+p], feps[a*16+d*4+(p+1)%4])
		}
		sgs = append(sgs, add(fmt.Sprintf("sg:%d/SG%02d", a, g), append(ps, arrays[a])...))
	}
	for l := 0; l < 120; l++ {
		luns = append(luns, add(fmt.Sprintf("lun:%03d", l), sgs[l%30]))
	}
	for f := 0; f < 2; f++ {
		fi := add(fmt.Sprintf("fabric:%c", 'A'+f))
		fabrics = append(fabrics, fi)
		for s := 0; s < 2; s++ {
			switches = append(switches, add(fmt.Sprintf("switch:%c%d", 'A'+f, s), fi))
		}
	}
	for c := 0; c < 4; c++ {
		clusters = append(clusters, add(fmt.Sprintf("cluster:c%d", c)))
	}
	hostPorts := map[int32][2]int32{}
	for h := 0; h < 60; h++ {
		pa := add(fmt.Sprintf("port:A%d/fc1/%d", h%2, h), switches[h%2])
		pb := add(fmt.Sprintf("port:B%d/fc1/%d", h%2, h), switches[2+h%2])
		ports = append(ports, pa, pb)
		hi := add(fmt.Sprintf("host:h%02d", h), clusters[h%4], pa, pb)
		hosts = append(hosts, hi)
		hostPorts[hi] = [2]int32{pa, pb}
	}
	type vm struct {
		host, lun int32
		lat       Series
		base      float64
		slow      bool
	}
	vms := make([]vm, 900)
	// A host's VMs use the devices of 3 groups (clusters share datastores).
	for i := range vms {
		h := hosts[rng.IntN(60)]
		vms[i] = vm{host: h, lun: luns[rng.IntN(120)], base: 0.6 + rng.Float64()}
	}
	noise := func(base float64) Series {
		s := make(Series, n)
		ph := rng.Float64() * 6
		for i := range s {
			s[i] = base * (1 + 0.08*math.Sin(float64(i)/5+ph) + 0.08*(rng.Float64()-0.5))
		}
		return s
	}
	t0 := 22 + rng.IntN(8) // when the cause starts
	shape := func(i int, at int) float64 {
		if i < at {
			return 0
		}
		return math.Min(1, float64(i-at+1)/2) * (1 + 0.15*(rng.Float64()-0.5))
	}
	// Ancestors of a VM, for "is it under the cause".
	under := func(v vm, el int32) bool {
		seen := map[int32]bool{}
		st := []int32{v.host, v.lun}
		for len(st) > 0 {
			x := st[len(st)-1]
			st = st[:len(st)-1]
			if x == el {
				return true
			}
			if seen[x] {
				continue
			}
			seen[x] = true
			st = append(st, nodes[x].Parents...)
		}
		return false
	}
	var cause int32
	switch kind {
	case "sg":
		cause = sgs[rng.IntN(30)]
	case "director":
		cause = dirs[rng.IntN(12)]
	case "feport":
		cause = feps[rng.IntN(48)]
	case "port":
		cause = ports[rng.IntN(120)]
	case "host":
		cause = hosts[rng.IntN(60)]
	case "array":
		cause = arrays[rng.IntN(3)]
	}
	if all := 0; true {
		for _, v := range vms {
			if under(v, cause) {
				all++
			}
		}
		if all < 3 { // nothing under it: another one of its kind
			return planted(seed+1000, kind, hard)
		}
	}
	// Hard: fewer VMs under it slow, a weaker signal on the cause, more
	// decoys (one off at the same moment) and more VMs slow on their own.
	cover, sig, decoys, own := 0.9, 1.0, 3, 0.03
	if hard {
		cover, sig, decoys, own = 0.5+0.4*rng.Float64(), 0.3+0.7*rng.Float64(), 5, 0.06
	}
	// A port carries half the host's paths: its VMs slow by half as much.
	for i := range vms {
		v := &vms[i]
		v.lat = noise(v.base)
		if under(*v, cause) && rng.Float64() < cover { // most VMs under it, not all
			amp := 2 + 6*rng.Float64()
			if kind == "port" || kind == "feport" {
				amp /= 2
			}
			for j := range v.lat {
				v.lat[j] += amp * shape(j, t0)
			}
			v.slow = true
		} else if rng.Float64() < own { // slow for its own reasons, at its own time
			at, amp := rng.IntN(n), 2+5*rng.Float64()
			for j := at; j < min(n, at+3+rng.IntN(10)); j++ {
				v.lat[j] += amp
			}
			v.slow = v.lat[n-1] > 2*v.base
		}
	}
	// Element metrics. Groups: their VMs' mean latency (a victim group moves
	// with its VMs as much as a guilty one does). Directors and FE ports:
	// busy %. Arrays: write pending %. Switch ports: TxWait %.
	busy := func(at int, by float64) Series {
		s := noise(20 + 20*rng.Float64())
		for i := range s {
			s[i] += by * shape(i, at)
		}
		return s
	}
	set := func(i int32, s Series, spread float64, level func(float64) float64) {
		nodes[i].Series, nodes[i].MinSpread, nodes[i].Level = s, spread, level
	}
	busyLevel := func(v float64) float64 { return (v - 60) / 30 }
	for _, d := range dirs {
		by := 0.0
		if d == cause {
			by = 45 * sig
		}
		set(d, busy(t0-rng.IntN(2), by), 5, busyLevel)
	}
	for _, p := range feps {
		by := 0.0
		if p == cause {
			by = 50 * sig
		}
		set(p, busy(t0-rng.IntN(2), by), 5, busyLevel)
	}
	for _, a := range arrays {
		s := noise(8 + 10*rng.Float64())
		if a == cause {
			for i := range s {
				s[i] += 60 * sig * shape(i, t0-1)
			}
		}
		set(a, s, 5, func(v float64) float64 { return (v - 50) / 30 })
	}
	for _, p := range ports {
		s := noise(0.2)
		if p == cause {
			for i := range s {
				s[i] += 15 * sig * shape(i, t0)
			}
		}
		set(p, s, 1, func(v float64) float64 { return (v - 2) / 8 })
	}
	for _, g := range sgs {
		s := make(Series, n)
		k := 0
		for _, v := range vms {
			if nodes[v.lun].Parents[0] == g {
				for j := range s {
					s[j] += v.lat[j]
				}
				k++
			}
		}
		for j := range s {
			if k > 0 {
				s[j] /= float64(k)
			}
			s[j] *= 1 + 0.04*(rng.Float64()-0.5)
		}
		if g == cause {
			for j := range s {
				s[j] += 3 * sig * shape(j, t0)
			}
		}
		set(g, s, 0.05, nil)
	}
	// Decoys: three elements off at another time, not under the cause.
	for k := 0; k < decoys; k++ {
		pool := [][]int32{dirs, feps, ports, arrays}[rng.IntN(4)]
		d := pool[rng.IntN(len(pool))]
		if d == cause {
			continue
		}
		at := 3 + rng.IntN(12)
		if hard && k == 0 {
			at = t0 // a second, unrelated element off at the same moment
		}
		s := nodes[d].Series
		for j := at; j < min(n, at+6); j++ {
			s[j] += 3 * s[0]
		}
		// and up again now, but on its own wave
		for j := n - 4; j < n; j++ {
			s[j] += 2 * s[0] * rng.Float64()
		}
	}
	// All VMs under each element, then the subgraph of the slow ones.
	all := make([]int, len(nodes))
	slowN := make([]int, len(nodes))
	for _, v := range vms {
		seen := map[int32]bool{}
		st := []int32{v.host, v.lun}
		for len(st) > 0 {
			x := st[len(st)-1]
			st = st[:len(st)-1]
			if seen[x] {
				continue
			}
			seen[x] = true
			all[x]++
			if v.slow {
				slowN[x]++
			}
			st = append(st, nodes[x].Parents...)
		}
	}
	for i := range nodes {
		nodes[i].All, nodes[i].Slow = all[i], slowN[i]
	}
	var slowKeys []string
	attrs := map[string][]string{}
	for i, v := range vms {
		if !v.slow {
			continue
		}
		k := fmt.Sprintf("vm:%d", i)
		nodes = append(nodes, WalkNode{Key: k, VM: true, Series: v.lat, Normal: v.base, MinSpread: 0.05, Parents: []int32{v.host, v.lun}})
		slowKeys = append(slowKeys, k)
		_ = attrs
	}
	// BubbleUp on the same slow set, for the comparison.
	b := NewAttrBuilder()
	for i, v := range vms {
		it := b.Item(fmt.Sprintf("vm:%d", i))
		seen := map[int32]bool{}
		st := []int32{v.host, v.lun}
		for len(st) > 0 {
			x := st[len(st)-1]
			st = st[:len(st)-1]
			if seen[x] {
				continue
			}
			seen[x] = true
			k, _, _ := strings.Cut(nodes[x].Key, ":")
			if k != "lun" && k != "fabric" {
				b.Add(it, k, nodes[x].Key)
			}
			st = append(st, nodes[x].Parents...)
		}
	}
	bu := b.Build().BubbleUp(slowKeys, BubbleOpts{})
	top := ""
	if len(bu.Lifts) > 0 {
		top = bu.Lifts[0].Value
	}
	return plantedEstate{nodes: nodes, cause: nodes[cause].Key, bubble: top}
}

// TestWalkPlanted is the evaluation in docs/graph-rca.md: the planted
// element must rank first in most estates. Run with -v for the table.
func TestWalkPlanted(t *testing.T) {
	trials := 60
	if testing.Short() {
		trials = 20
	}
	kinds := []string{"sg", "director", "feport", "port", "host", "array"}
	for _, hard := range []bool{false, true} {
		var tot1, tot3, totB, all int
		mode := map[bool]string{false: "clean", true: "hard"}[hard]
		t.Logf("| Planted (%s) | Trials | Walk @1 | Walk @3 | BubbleUp @1 |", mode)
		t.Logf("| --- | --- | --- | --- | --- |")
		for _, k := range kinds {
			h1, h3, hb := 0, 0, 0
			for s := 0; s < trials; s++ {
				e := planted(uint64(s*7+1), k, hard)
				r := Walk(e.nodes, WalkOpts{})
				for i, id := range r.Rank[:min(3, len(r.Rank))] {
					if e.nodes[id].Key == e.cause {
						if i == 0 {
							h1++
						}
						h3++
					}
				}
				if e.bubble == e.cause {
					hb++
				}
				if !r.Converged {
					t.Errorf("%s/%d: no convergence after %d (delta %g)", k, s, r.Iter, r.Delta)
				}
			}
			t.Logf("| %s | %d | %d%% | %d%% | %d%% |", k, trials, 100*h1/trials, 100*h3/trials, 100*hb/trials)
			tot1, tot3, totB, all = tot1+h1, tot3+h3, totB+hb, all+trials
			if float64(h3) < 0.75*float64(trials) {
				t.Errorf("%s %s: planted in the top 3 only %d of %d", mode, k, h3, trials)
			}
		}
		t.Logf("| all (%s) | %d | %d%% | %d%% | %d%% |", mode, all, 100*tot1/all, 100*tot3/all, 100*totB/all)
		if float64(tot1) < 0.7*float64(all) {
			t.Errorf("%s: hit@1 %d of %d", mode, tot1, all)
		}
	}
}

// TestWalkExample prints one planted case's top 5 (go test -v -run Example).
func TestWalkExample(t *testing.T) {
	e := planted(8, "director", true)
	r := Walk(e.nodes, WalkOpts{})
	ids := r.Rank[:min(5, len(r.Rank))]
	sort.SliceStable(ids, func(a, b int) bool { return r.Nodes[ids[a]].Score > r.Nodes[ids[b]].Score })
	for _, i := range ids {
		n := r.Nodes[i]
		t.Logf("%-24s score %.3f anomaly %.2f share %.2f corr %.2f z %.1f", e.nodes[i].Key, n.Score, n.Anomaly, n.Share, n.Corr, n.Z)
	}
	t.Logf("planted %s, BubbleUp %s, iterations %d, edges %d", e.cause, e.bubble, r.Iter, r.Edges)
}

// TestWalkAblation: what each part of the method adds, on the hard
// estates (go test -v -run Ablation; the table in docs/graph-rca.md).
func TestWalkAblation(t *testing.T) {
	if testing.Short() {
		t.Skip("evaluation table")
	}
	variants := []struct {
		name string
		o    WalkOpts
	}{
		{"full method", WalkOpts{}},
		{"no correlation (edges all equal)", WalkOpts{Floor: 1, Unknown: 1}},
		{"no look-past (parent valued alone)", WalkOpts{Reach: -1}},
		{"no self-loop", WalkOpts{NoStay: true}},
		{"no backward edges", WalkOpts{Back: 1e-9}},
		{"restart 0.3", WalkOpts{Alpha: 0.3}},
		{"look-past discount 0.6", WalkOpts{Gamma: 0.6}},
		{"look-past discount 0.95", WalkOpts{Gamma: 0.95}},
		{"unknown edge 0.1", WalkOpts{Unknown: 0.1}},
		{"no share (anomaly alone)", WalkOpts{}},
	}
	kinds := []string{"sg", "director", "feport", "port", "host", "array"}
	var es []plantedEstate
	for _, k := range kinds {
		for s := 0; s < 30; s++ {
			es = append(es, planted(uint64(s*7+1), k, true))
		}
	}
	t.Logf("| Variant | @1 | @3 |")
	t.Logf("| --- | --- | --- |")
	for vi, v := range variants {
		h1, h3 := 0, 0
		for _, e := range es {
			nodes := e.nodes
			if vi == len(variants)-1 {
				nodes = append([]WalkNode(nil), e.nodes...)
				for i := range nodes {
					nodes[i].Slow, nodes[i].All = 1, 1
				}
			}
			e.nodes = nodes
			v.o.Fold = walkFold
			a1, a3 := hitAt(e, Walk(nodes, v.o))
			h1, h3 = h1+b2i(a1), h3+b2i(a3)
		}
		t.Logf("| %s | %d%% | %d%% |", v.name, 100*h1/len(es), 100*h3/len(es))
	}
}

func TestWorstPoint(t *testing.T) {
	a := Series{1, 1.1, 0.9, 1, 1, 5, 6, 5.5, 1, 1, 1.05, 0.95}
	b := Series{2, 2.1, 1.9, 2, 2, 9, 9, 8, 2, 2, 2.1, 1.9}
	if f := WorstPoint([]Series{a, b}, 2); f != 6 {
		t.Errorf("worst at %d", f)
	}
	if f := WorstPoint([]Series{a, b}, -1); f != len(a)-1 {
		t.Errorf("no search: %d", f)
	}
}

// hitAt: is the planted element the first finding, or in the first three?
// A finding is an element or siblings folded together; it counts when it
// holds the planted element and at most one other.
func hitAt(e plantedEstate, r WalkResult) (at1, at3 bool) {
	for i, it := range r.Items[:min(3, len(r.Items))] {
		for _, id := range it.Members {
			if e.nodes[id].Key == e.cause && len(it.Members) <= 2 {
				return i == 0, true
			}
		}
	}
	return false, false
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// walkFold is what the API folds.
var walkFold = []string{"director", "feport"}
