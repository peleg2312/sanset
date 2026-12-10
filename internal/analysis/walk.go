package analysis

// Graph-walk root cause (docs/graph-rca.md): when many VMs are slow at once,
// rank the shared SAN elements by how likely each is the cause. A second
// opinion next to BubbleUp: BubbleUp counts who shares what; the walk also
// asks whether the element itself is off and whether its metric moves with
// the symptoms.
//
// The graph is the slow VMs and every element on their paths, with
// dependency edges child -> parent (VM -> host -> FI -> switch port ->
// switch; VM -> device -> storage group -> front-end port -> director ->
// array; ...). A random walk with restart (personalized PageRank) starts at
// the slow VMs, in proportion to how far off each is, and moves toward
// parents that are themselves off normal (node weight) and whose metric
// correlates with the latency below them (edge weight). Backward edges, damped,
// let it leave a dead end; a self-loop lets it stay at an element that is
// more off than anything above it (MicroRCA). The stationary distribution
// ranks the elements. Pure numbers, no I/O, no model.

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
)

// WalkNode is one element of the graph, as the caller read it.
type WalkNode struct {
	Key string // element key ("director:000197900123/FA-1D", "vm:vc/name")
	VM  bool   // a slow VM: a symptom, where walks start; never ranked
	// Series is the element's own metric over the window (latency, busy %,
	// TxWait %), nil when SANset has none for it.
	Series Series
	// Normal is the stored normal of that metric (0: none; the window's
	// own early part stands in).
	Normal float64
	// MinSpread is the smallest spread used for its z-score, in the
	// metric's unit (0.05 ms, 5 points of busy %), so a flat metric's
	// wobble is not "far off".
	MinSpread float64
	// Level maps a value of the metric to an absolute anomaly in [0, 1]
	// (busy % near saturation, TxWait % over the warning). nil: none.
	Level func(v float64) float64
	// Slow and All: slow VMs under it in the graph, and all VMs under it in
	// the topology. Ignored for VMs.
	Slow, All int
	// Parents are indexes of the elements it depends on.
	Parents []int32
}

// WalkOpts are the walk's constants (zero: the defaults, docs/graph-rca.md).
type WalkOpts struct {
	Alpha     float64 // restart probability per step (0.15)
	Back      float64 // weight of a backward edge against its forward one (0.2)
	Floor     float64 // edge weight for an uncorrelated parent (0.05)
	Unknown   float64 // edge weight to a parent SANset cannot measure (0.3)
	Eps       float64 // smallest node weight (0.01)
	Kappa     float64 // share of credit an element without metrics gets (0.5)
	RelSpread float64 // spread at least this share of the normal (0.167: 1.5x normal is z 3)
	ZScale    float64 // anomaly = 1 - exp(-z / ZScale) (3)
	Clip      float64 // robust-normalized values are clipped to +-Clip (4)
	HotPts    int     // points that make "now" (3: 15 minutes at 5-minute steps)
	Focus     int     // index of the moment the anomalies are read at (0 or past the end: the last point; WorstPoint finds one)
	Symptoms  int     // slow VMs per element whose median makes its symptom series (32)
	Gamma     float64 // discount per level when a parent is valued by an element above it (0.8)
	Reach     int     // levels above a parent looked at (4)
	NoStay    bool    // no self-loops (for the evaluation's ablation only)
	// Fold: element kinds (the key's part before ":") whose off siblings
	// are one finding (WalkResult.Items): FE directors and ports of one
	// array. Others stay apart (two slow storage groups are two problems).
	Fold    []string
	Tol     float64 // stop when the L1 change is under Tol (1e-10)
	MaxIter int     // and at most this many steps (1000)
}

func (o WalkOpts) def() WalkOpts {
	d := func(v *float64, x float64) {
		if *v == 0 {
			*v = x
		}
	}
	d(&o.Alpha, 0.15)
	d(&o.Back, 0.2)
	d(&o.Floor, 0.05)
	d(&o.Unknown, 0.3)
	d(&o.Eps, 0.01)
	d(&o.Kappa, 0.5)
	d(&o.RelSpread, 0.167)
	d(&o.ZScale, 3)
	d(&o.Clip, 4)
	d(&o.Tol, 1e-10)
	d(&o.Gamma, 0.8)
	if o.Reach == 0 {
		o.Reach = 4
	}
	if o.HotPts == 0 {
		o.HotPts = 3
	}
	if o.Symptoms == 0 {
		o.Symptoms = 32
	}
	if o.MaxIter == 0 {
		o.MaxIter = 1000
	}
	return o
}

// WalkScore is what the walk found for one element.
type WalkScore struct {
	Measured bool    // it has a metric
	Z        float64 // its metric's robust z at the worst moment (NaN: not known)
	Hot      float64 // its metric at the worst moment (NaN: none)
	Base     float64 // the normal it was compared with (NaN: none)
	Anomaly  float64 // [0, 1]: how far off it is (from z and level); for elements without metrics, Kappa x share
	Share    float64 // slow VMs under it / all VMs under it
	Weight   float64 // node weight in the walk
	Corr     float64 // flow-weighted mean |correlation| of its metric with the symptoms below it (NaN: none)
	Score    float64 // stationary probability, normalized over the elements (not VMs)
}

// WalkResult is the ranking.
type WalkResult struct {
	Nodes []WalkScore
	Rank  []int32 // elements (not VMs), best first; only those with a score
	// Items is Rank with siblings folded (WalkOpts.Fold): elements of one kind under the
	// same parents, each off on its own metric (anomaly 0.5 or more), are
	// one item scored by their sum (the walk's chance of being at any of
	// them): four saturated FE directors of one array are one finding.
	Items     []WalkItem
	Focus     int // index of the worst moment the anomalies were read at
	Iter      int
	Converged bool
	Delta     float64 // last L1 change
	Edges     int
}

// WalkItem is one finding: an element, or siblings folded together.
type WalkItem struct {
	Members []int32 // best first
	Score   float64
}

// RobustNorm is (x - median) / (1.4826 MAD), clipped to +-clip: a series on
// a scale where one spike cannot dominate a correlation. Flat series
// (no spread) give nil. NaNs stay NaN.
func RobustNorm(x Series, clip float64) Series {
	var ok []float64
	for _, v := range x {
		if !math.IsNaN(v) {
			ok = append(ok, v)
		}
	}
	if len(ok) < 4 {
		return nil
	}
	m := Median(ok)
	s := madScale * MAD(ok)
	if s <= 1e-12 {
		sum := 0.0
		for _, v := range ok {
			sum += math.Abs(v - m)
		}
		s = 1.2533 * sum / float64(len(ok)) // mean absolute deviation, as a standard deviation
	}
	if s <= 1e-12*math.Max(1, math.Abs(m)) {
		return nil
	}
	out := make(Series, len(x))
	for i, v := range x {
		if math.IsNaN(v) {
			out[i] = math.NaN()
			continue
		}
		out[i] = math.Max(-clip, math.Min(clip, (v-m)/s))
	}
	return out
}

// SigCorr is |r| with the part chance alone gives taken out: with n points,
// |r| under 1.96 / sqrt(n - 1) is what two unrelated series show one time in
// twenty, so it counts 0, and 1 stays 1. NaN when it cannot be computed.
func SigCorr(a, b Series) float64 {
	var sx, sy, sxx, syy, sxy float64
	k := 0
	for i := 0; i < min(len(a), len(b)); i++ {
		x, y := a[i], b[i]
		if math.IsNaN(x) || math.IsNaN(y) {
			continue
		}
		k++
		sx += x
		sy += y
		sxx += x * x
		syy += y * y
		sxy += x * y
	}
	if k < 6 {
		return math.NaN()
	}
	fk := float64(k)
	vx, vy := sxx-sx*sx/fk, syy-sy*sy/fk
	if vx <= 1e-12 || vy <= 1e-12 {
		return math.NaN()
	}
	r := (sxy - sx*sy/fk) / math.Sqrt(vx*vy)
	tau := 1.96 / math.Sqrt(fk-1)
	return math.Max(0, (math.Abs(r)-tau)/(1-tau))
}

// pointMedian is the median at each point of a few series (NaNs left out).
func pointMedian(ss []Series, n int) Series {
	out := make(Series, n)
	buf := make([]float64, 0, len(ss))
	for i := 0; i < n; i++ {
		buf = buf[:0]
		for _, s := range ss {
			if i < len(s) && !math.IsNaN(s[i]) {
				buf = append(buf, s[i])
			}
		}
		if len(buf) == 0 {
			out[i] = math.NaN()
			continue
		}
		slices.Sort(buf)
		k := len(buf)
		if k%2 == 1 {
			out[i] = buf[k/2]
		} else {
			out[i] = (buf[k/2-1] + buf[k/2]) / 2
		}
	}
	return out
}

// WorstPoint is where the median of the slow VMs' latency (each
// robust-normalized) is furthest up, from index from on: the moment a past
// problem is read at. A 3-point mean, so one sample does not pick it.
func WorstPoint(vms []Series, from int) int {
	n := 0
	var ns []Series
	for _, s := range vms {
		n = max(n, len(s))
		if r := RobustNorm(s, 4); r != nil {
			ns = append(ns, r)
		}
	}
	if n == 0 {
		return 0
	}
	focus := n - 1
	if len(ns) == 0 || from < 0 || from >= n {
		return focus
	}
	med := pointMedian(ns, n)
	best := math.Inf(-1)
	for i := from; i < n; i++ {
		s, k := 0.0, 0
		for j := max(0, i-1); j <= min(n-1, i+1); j++ {
			if !math.IsNaN(med[j]) {
				s += med[j]
				k++
			}
		}
		if k > 0 && s/float64(k) > best {
			best, focus = s/float64(k), i
		}
	}
	return focus
}

// parFor runs f(0..n-1) on a few goroutines (f must only write its own index).
func parFor(n int, f func(i int)) {
	workers := max(1, min(runtime.GOMAXPROCS(0), 8))
	if n < 512 {
		workers = 1
	}
	var wg sync.WaitGroup
	for wk := 0; wk < workers; wk++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := wk; i < n; i += workers {
				f(i)
			}
		}()
	}
	wg.Wait()
}

// hotAt is the median of the HotPts points ending at focus.
func hotAt(s Series, focus, pts int) float64 {
	var v []float64
	for i := max(0, focus-pts+1); i <= focus && i < len(s); i++ {
		if !math.IsNaN(s[i]) {
			v = append(v, s[i])
		}
	}
	if len(v) == 0 {
		// Nothing at the worst moment: the newest point before it.
		for i := min(focus, len(s)-1); i >= 0; i-- {
			if !math.IsNaN(s[i]) {
				return s[i]
			}
		}
		return math.NaN()
	}
	return Median(v)
}

// anomalyOf scores a node's metric at the focus: robust z against its normal
// (stored, else the window before the problem), and its level.
func anomalyOf(n *WalkNode, focus int, o WalkOpts) (z, hot, base, a float64) {
	z, base = math.NaN(), math.NaN()
	hot = hotAt(n.Series, focus, o.HotPts)
	if math.IsNaN(hot) {
		return z, hot, base, 0
	}
	// The baseline: the points well before the worst moment (a gap of
	// HotPts more, so the rise itself is not its own normal).
	var early []float64
	for i := 0; i < focus-2*o.HotPts && i < len(n.Series); i++ {
		if !math.IsNaN(n.Series[i]) {
			early = append(early, n.Series[i])
		}
	}
	spread := 0.0
	switch {
	case n.Normal > 0:
		base = n.Normal
	case len(early) >= 4:
		base = Median(early)
	}
	if len(early) >= 4 {
		spread = madScale * MAD(early)
	}
	if !math.IsNaN(base) {
		spread = math.Max(spread, math.Max(o.RelSpread*math.Abs(base), n.MinSpread))
		if spread > 0 {
			z = (hot - base) / spread
			a = 1 - math.Exp(-math.Max(0, z)/o.ZScale)
		}
	}
	if n.Level != nil {
		a = math.Max(a, math.Max(0, math.Min(1, n.Level(hot))))
	}
	return z, hot, base, a
}

// Walk ranks the elements of g as causes of the slow VMs in it.
func Walk(nodes []WalkNode, o WalkOpts) WalkResult {
	o = o.def()
	N := len(nodes)
	res := WalkResult{Nodes: make([]WalkScore, N)}
	if N == 0 {
		return res
	}
	n := 0
	for i := range nodes {
		n = max(n, len(nodes[i].Series))
	}
	// Symptom series of each VM, robust-normalized.
	norm := make([]Series, N)
	parFor(N, func(i int) {
		if nodes[i].VM {
			norm[i] = RobustNorm(nodes[i].Series, o.Clip)
		}
	})
	res.Focus = n - 1
	if o.Focus > 0 && o.Focus < n {
		res.Focus = o.Focus
	}
	// Children, and each element's symptom: the point median of up to
	// Symptoms slow VMs under it (the most off first).
	kids := make([][]int32, N)
	for i := range nodes {
		for _, p := range nodes[i].Parents {
			if p >= 0 && int(p) < N && int(p) != i {
				kids[p] = append(kids[p], int32(i))
			}
		}
	}
	w := make([]float64, N)
	parFor(N, func(i int) {
		nd := &nodes[i]
		sc := &res.Nodes[i]
		sc.Corr = math.NaN()
		sc.Measured = nd.Series != nil
		var a float64
		sc.Z, sc.Hot, sc.Base, a = anomalyOf(nd, res.Focus, o)
		if nd.VM {
			sc.Anomaly = a
			w[i] = o.Eps + (1-o.Eps)*a
			sc.Weight = w[i]
			return
		}
		if nd.All > 0 {
			sc.Share = math.Min(1, float64(nd.Slow)/float64(nd.All))
		}
		if !sc.Measured || math.IsNaN(sc.Hot) {
			sc.Measured = false
			a = o.Kappa * sc.Share // seen only through the VMs on it
		}
		sc.Anomaly = a
		// Off normal and covering its VMs' trouble: half from each kind of
		// evidence would let a quiet element with many slow VMs win; the
		// anomaly leads, the share scales it between 1/2 and 1.
		w[i] = o.Eps + (1-o.Eps)*a*(0.5+0.5*sc.Share)
		sc.Weight = w[i]
	})
	// VMs under each element, most off first, for the symptom series.
	order := make([]int32, 0, N)
	for i := range nodes {
		if nodes[i].VM && norm[i] != nil {
			order = append(order, int32(i))
		}
	}
	sort.SliceStable(order, func(x, y int) bool { return w[order[x]] > w[order[y]] })
	under := make([][]int32, N)
	seen := make([]int32, N)
	for i := range seen {
		seen[i] = -1
	}
	stack := []int32{}
	for _, v := range order {
		stack = append(stack[:0], nodes[v].Parents...)
		for len(stack) > 0 {
			p := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if p < 0 || int(p) >= N || seen[p] == v {
				continue
			}
			seen[p] = v
			if len(under[p]) < o.Symptoms {
				under[p] = append(under[p], v)
			}
			stack = append(stack, nodes[p].Parents...)
		}
	}
	symptom := make([]Series, N)
	own := make([]Series, N)
	parFor(N, func(i int) {
		if res.Nodes[i].Measured {
			own[i] = RobustNorm(nodes[i].Series, o.Clip)
		}
		if nodes[i].VM {
			symptom[i] = norm[i]
			return
		}
		if len(under[i]) == 0 {
			return
		}
		ss := make([]Series, len(under[i]))
		for j, v := range under[i] {
			ss[j] = norm[v]
		}
		symptom[i] = pointMedian(ss, n)
	})
	// Edge weights: child u -> parent v.
	type edge struct {
		to   int32
		c, p float64 // weight, transition probability
		r    float64 // the significance-adjusted |r| of u's symptom with v's metric (NaN: none)
	}
	out := make([][]edge, N)
	// c(u, a): how much a's metric moves with the symptoms under u.
	edgeC := func(u, a int32) (c, r float64) {
		r = math.NaN()
		if !res.Nodes[a].Measured {
			return o.Unknown, r
		}
		if symptom[u] == nil || own[a] == nil {
			// Flat over the window (a port at its limit all day): no way to
			// tell whether it moves with them, as for an unmeasured one.
			return o.Unknown, r
		}
		r = SigCorr(symptom[u], own[a])
		if math.IsNaN(r) {
			return o.Floor, r
		}
		return o.Floor + (1-o.Floor)*r, r
	}
	// Ancestors of each element with their distance (a few levels).
	type anc struct {
		id int32
		d  int
	}
	ancs := make([][]anc, N)
	stamp := make([]int32, N) // stamp[x] == v+1: x already listed for v
	ancOf := func(v int32) []anc {
		if ancs[v] != nil {
			return ancs[v]
		}
		stamp[v] = v + 1
		list := []anc{}
		front := []int32{v}
		for d := 1; d <= o.Reach && len(front) > 0; d++ {
			var next []int32
			for _, x := range front {
				for _, p := range nodes[x].Parents {
					if p >= 0 && int(p) < N && stamp[p] != v+1 {
						stamp[p] = v + 1
						list = append(list, anc{p, d})
						next = append(next, p)
					}
				}
			}
			front = next
		}
		ancs[v] = list
		return list
	}
	elemKids := make([]int, N)
	for i := range kids {
		for _, k := range kids[i] {
			if !nodes[k].VM {
				elemKids[i]++
			}
		}
	}
	// Forward edges in parallel (the correlations are most of the work),
	// each child's correlations with an element computed once.
	for v := range nodes {
		ancOf(int32(v)) // filled before the workers read it
	}
	fwd := make([][]edge, N)
	bestOf := make([]float64, N)
	backC := make([][]float64, N) // per forward edge: c(u, v), for the backward edge
	var wg sync.WaitGroup
	workers := max(1, min(runtime.GOMAXPROCS(0), 8))
	for wk := 0; wk < workers; wk++ {
		wg.Add(1)
		go func(wk int) {
			defer wg.Done()
			var mk []int32 // this child's correlations so far (a few dozen: a slice beats a map)
			var mv []float64
			for u := wk; u < N; u += workers {
				mk, mv = mk[:0], mv[:0]
				cOf := func(a int32) float64 {
					for i, k := range mk {
						if k == a {
							return mv[i]
						}
					}
					c, _ := edgeC(int32(u), a)
					mk, mv = append(mk, a), append(mv, c)
					return c
				}
				best := 0.0
				for _, v := range nodes[u].Parents {
					if v < 0 || int(v) >= N || int(v) == u {
						continue
					}
					c, r := edgeC(int32(u), v)
					mk, mv = append(mk, v), append(mv, c)
					// The parent's value to the walk: its own evidence, or that of
					// an element above it, discounted per level, so a quiet element
					// in between (an FE port under a saturated director) does not
					// hide what is behind it.
					reach := c * w[v]
					for _, a := range ancs[v] {
						reach = math.Max(reach, math.Pow(o.Gamma, float64(a.d))*cOf(a.id)*w[a.id])
					}
					fwd[u] = append(fwd[u], edge{to: v, c: reach, r: r})
					backC[u] = append(backC[u], c)
					best = math.Max(best, reach)
				}
				bestOf[u] = best
			}
		}(wk)
	}
	wg.Wait()
	for u := range nodes {
		out[u] = append(out[u], fwd[u]...)
		if nodes[u].VM {
			continue
		}
		for k, e := range fwd[u] {
			// Backward: the parent may hand the walk back to a child
			// element (never to a VM: walks reach VMs by restarting).
			// Shared out over its element children, so all the way back
			// weighs Back x their mean: a group with 300 devices must not
			// pull the walk down 300 times harder than one with 3.
			out[e.to] = append(out[e.to], edge{to: int32(u), c: o.Back * backC[u][k] * w[u] / float64(elemKids[e.to]), r: math.NaN()})
		}
		if !o.NoStay {
			// Stay: an element more off than anything above it keeps the walk.
			if s := w[u] - bestOf[u]; s > 0 {
				out[u] = append(out[u], edge{to: int32(u), c: s, r: math.NaN()})
			}
		}
	}
	for u := range out {
		sum := 0.0
		for _, e := range out[u] {
			sum += e.c
		}
		for k := range out[u] {
			out[u][k].p = out[u][k].c / sum
		}
		res.Edges += len(out[u])
	}
	// Restart at the slow VMs, in proportion to how far off each is.
	r := make([]float64, N)
	tot := 0.0
	for i := range nodes {
		if nodes[i].VM {
			r[i] = w[i]
			tot += r[i]
		}
	}
	if tot == 0 {
		return res
	}
	for i := range r {
		r[i] /= tot
	}
	// Power iteration: pi = alpha r + (1 - alpha) (P^T pi + dangling mass x r).
	pi := slices.Clone(r)
	nx := make([]float64, N)
	for it := 1; it <= o.MaxIter; it++ {
		dang := 0.0
		for i := range nx {
			nx[i] = 0
		}
		for u, es := range out {
			if len(es) == 0 {
				dang += pi[u]
				continue
			}
			for _, e := range es {
				nx[e.to] += pi[u] * e.p
			}
		}
		delta := 0.0
		for i := range nx {
			v := o.Alpha*r[i] + (1-o.Alpha)*(nx[i]+dang*r[i])
			delta += math.Abs(v - pi[i])
			nx[i] = v
		}
		pi, nx = nx, pi
		res.Iter, res.Delta = it, delta
		if delta < o.Tol {
			res.Converged = true
			break
		}
	}
	// Scores over the elements; each element's correlation evidence: the
	// mean |r| of its in-edges, weighted by the flow along them.
	ez := 0.0
	for i := range nodes {
		if !nodes[i].VM {
			ez += pi[i]
		}
	}
	num := make([]float64, N)
	den := make([]float64, N)
	for u, es := range out {
		for _, e := range es {
			if !math.IsNaN(e.r) && int(e.to) != u {
				f := pi[u] * e.p
				num[e.to] += f * e.r
				den[e.to] += f
			}
		}
	}
	for i := range nodes {
		if den[i] > 0 {
			res.Nodes[i].Corr = num[i] / den[i]
		}
		if nodes[i].VM || ez == 0 {
			continue
		}
		res.Nodes[i].Score = pi[i] / ez
		if res.Nodes[i].Score > 0 {
			res.Rank = append(res.Rank, int32(i))
		}
	}
	sort.SliceStable(res.Rank, func(x, y int) bool {
		a, b := res.Nodes[res.Rank[x]], res.Nodes[res.Rank[y]]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return nodes[res.Rank[x]].Key < nodes[res.Rank[y]].Key
	})
	res.Items = foldSiblings(nodes, res, o.Fold)
	return res
}

// foldSiblings groups Rank into items (see WalkResult.Items).
func foldSiblings(nodes []WalkNode, res WalkResult, fold []string) []WalkItem {
	group := map[string]int{}
	var items []WalkItem
	for _, id := range res.Rank {
		sc := res.Nodes[id]
		key := ""
		kind, _, _ := strings.Cut(nodes[id].Key, ":")
		if sc.Measured && sc.Anomaly >= 0.5 && len(nodes[id].Parents) > 0 && slices.Contains(fold, kind) {
			ps := slices.Clone(nodes[id].Parents)
			slices.Sort(ps)
			key = fmt.Sprint(kind, ps)
		}
		if i, ok := group[key]; ok && key != "" {
			items[i].Members = append(items[i].Members, id)
			items[i].Score += sc.Score
			continue
		}
		if key != "" {
			group[key] = len(items)
		}
		items = append(items, WalkItem{Members: []int32{id}, Score: sc.Score})
	}
	sort.SliceStable(items, func(x, y int) bool { return items[x].Score > items[y].Score })
	return items
}
