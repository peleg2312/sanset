package analysis

import (
	"math"
	"sort"
)

// Contention attribution for one slow object over a window: did its own load
// rise with its latency (self-inflicted), or did its latency rise while its
// load stayed flat (contention)? For contention, rank the objects that share
// a path element with it by how their load moved with its latency and by
// which changed first.

// Series is a regular time series: Points[i] at Start + i*Step (NaN = missing).
type Series []float64

// Pearson correlation of a and b over the points both have (NaN when fewer
// than 4 shared points or either is flat).
func Pearson(a, b Series) float64 {
	n := min(len(a), len(b))
	var sx, sy, sxx, syy, sxy float64
	k := 0
	for i := 0; i < n; i++ {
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
	if k < 4 {
		return math.NaN()
	}
	fk := float64(k)
	cov := sxy - sx*sy/fk
	vx := sxx - sx*sx/fk
	vy := syy - sy*sy/fk
	if vx <= 1e-12 || vy <= 1e-12 {
		return math.NaN()
	}
	return cov / math.Sqrt(vx*vy)
}

// Shift is a single mean shift in a series: the best split point and the
// means before and after it.
type Shift struct {
	At            int     // index of the first point after the change (-1: none)
	Before, After float64 // means
	// Score is the drop in squared error the split buys, relative to the
	// series' total (0..1): near 1 is a clean step, near 0 no step.
	Score float64
}

// ChangePoint finds the one split that best explains s as two flat parts
// (least squares, each part at least minSeg points). NaNs are skipped.
func ChangePoint(s Series, minSeg int) Shift {
	if minSeg < 1 {
		minSeg = 2
	}
	idx := make([]int, 0, len(s))
	for i, v := range s {
		if !math.IsNaN(v) {
			idx = append(idx, i)
		}
	}
	n := len(idx)
	best := Shift{At: -1}
	if n < 2*minSeg {
		return best
	}
	pre := make([]float64, n+1)
	pre2 := make([]float64, n+1)
	for i, j := range idx {
		pre[i+1] = pre[i] + s[j]
		pre2[i+1] = pre2[i] + s[j]*s[j]
	}
	sse := func(a, b int) float64 { // [a, b)
		m := float64(b - a)
		sum := pre[b] - pre[a]
		return pre2[b] - pre2[a] - sum*sum/m
	}
	total := sse(0, n)
	if total <= 1e-12 {
		return best
	}
	bestErr := math.Inf(1)
	for k := minSeg; k <= n-minSeg; k++ {
		if e := sse(0, k) + sse(k, n); e < bestErr {
			bestErr = e
			best.At = idx[k]
			best.Before = (pre[k] - pre[0]) / float64(k)
			best.After = (pre[n] - pre[k]) / float64(n-k)
		}
	}
	best.Score = 1 - bestErr/total
	return best
}

// MaxRise caps a neighbour's "rose x times" (a job that starts from idle).
const MaxRise = 1000

// Load is one object's load over the window: IOPS and, when known, MB/s.
type Load struct {
	IOPS, MBs Series
}

// Candidate is another object sharing a path element with the victim.
type Candidate struct {
	Name   string // "SG_ORA_RAC on PowerMax 000120000123"
	Kind   string // sg | pf-volume | na-volume | vm
	Shared string // the element they share ("director FA-1D", "pool SRP_1", "aggregate aggr1")
	Load   Load
	Unit   string // what Load measures when only MB/s is given ("MB/s"); copied to its Suspect
}

// Suspect is a candidate whose load rose with the victim's latency.
type Suspect struct {
	Name, Kind, Shared string
	Corr               float64 // correlation of its IOPS with the victim's latency
	Rise               float64 // its IOPS after / before the change (x)
	ChangedAt          int     // index of its change point (-1: none)
	First              bool    // its load changed before (or with) the victim's latency
	LeadSteps          int     // how many steps before the victim's latency it changed (negative: after)
	Before, After      float64 // its mean IOPS before and after its change
	Unit               string  // "MB/s" when the candidate gave only MB/s, else IOPS
}

// Attribution is the answer for one victim.
type Attribution struct {
	// Verdict: self (its own load rose with its latency), contention (latency
	// rose, its load did not; neighbours listed), unclear (latency rose, but
	// neither its load nor any neighbour's explains it), steady (no rise in
	// latency in the window), nodata.
	Verdict string
	// Latency change: when, and the means before and after.
	LatencyShift Shift
	// The victim's own load: change ratio after/before and correlation with latency.
	SelfRise, SelfCorr float64
	SelfSizeRise       float64 // average I/O size after/before (0: MB/s not known)
	Suspects           []Suspect
}

// AttribOpts are the thresholds. Zero values take the defaults.
type AttribOpts struct {
	MinSeg      int     // fewest points on each side of a change (default 3)
	LatRise     float64 // latency after/before at least this to count as a rise (default 1.5)
	MinShift    float64 // and the shift explains at least this share of the variance (default 0.3)
	SelfRise    float64 // own IOPS (or MB/s) after/before at least this: self-inflicted (default 1.5)
	SelfCorr    float64 // or own load correlates with latency at least this and rose 1.2x (default 0.6)
	SuspectCorr float64 // a neighbour counts when its load correlates at least this (default 0.5)
	SuspectRise float64 // and rose at least this much (default 1.3)
	// and added at least this much load: a VM going from 1 to 2 IOPS "rose
	// x2" but cannot slow anything (default 50 IOPS, or 5 MB/s when only
	// MB/s is known).
	MinAddIOPS, MinAddMBs float64
	Top                   int // at most this many suspects (default 5)
}

func (o AttribOpts) def() AttribOpts {
	d := func(v *float64, x float64) {
		if *v == 0 {
			*v = x
		}
	}
	if o.MinSeg == 0 {
		o.MinSeg = 3
	}
	d(&o.LatRise, 1.5)
	d(&o.MinShift, 0.3)
	d(&o.SelfRise, 1.5)
	d(&o.SelfCorr, 0.6)
	d(&o.SuspectCorr, 0.5)
	d(&o.SuspectRise, 1.3)
	d(&o.MinAddIOPS, 50)
	d(&o.MinAddMBs, 5)
	if o.Top == 0 {
		o.Top = 5
	}
	return o
}

// meanRange is the mean of s over [a, b), NaNs skipped.
func meanRange(s Series, a, b int) float64 {
	sum, n := 0.0, 0
	for i := max(a, 0); i < min(b, len(s)); i++ {
		if !math.IsNaN(s[i]) {
			sum += s[i]
			n++
		}
	}
	if n == 0 {
		return math.NaN()
	}
	return sum / float64(n)
}

// riseAt is s's mean after at over its mean before at.
func riseAt(s Series, at int) float64 {
	b, a := meanRange(s, 0, at), meanRange(s, at, len(s))
	if math.IsNaN(a) || math.IsNaN(b) {
		return math.NaN()
	}
	if b <= 0 {
		if a > 0 {
			return math.Inf(1)
		}
		return 1
	}
	return a / b
}

// Attribute decides self or contention for a victim with latency lat and
// load self, against the candidates. All series share one start and step.
func Attribute(lat Series, self Load, cands []Candidate, o AttribOpts) Attribution {
	o = o.def()
	out := Attribution{Verdict: "nodata", SelfRise: math.NaN(), SelfCorr: math.NaN()}
	sh := ChangePoint(lat, o.MinSeg)
	out.LatencyShift = sh
	if sh.At < 0 {
		if countOK(lat) >= 2*o.MinSeg {
			out.Verdict = "steady"
		}
		return out
	}
	if !(sh.Before > 0 && sh.After >= o.LatRise*sh.Before && sh.Score >= o.MinShift) {
		out.Verdict = "steady"
		return out
	}
	// The victim's own load across the latency change.
	out.SelfRise = riseAt(self.IOPS, sh.At)
	out.SelfCorr = Pearson(self.IOPS, lat)
	mbRise := riseAt(self.MBs, sh.At)
	if !math.IsNaN(mbRise) && !math.IsNaN(out.SelfRise) && out.SelfRise > 0 {
		out.SelfSizeRise = mbRise / out.SelfRise
	}
	selfUp := out.SelfRise >= o.SelfRise || mbRise >= o.SelfRise ||
		out.SelfCorr >= o.SelfCorr && out.SelfRise >= 1.2
	selfMax := math.Max(nz(out.SelfRise), nz(mbRise))
	// Who rose with it. Its own load may have risen a little too (more
	// retries, a queue that drains later); a neighbour that rose first and
	// far more is still the better answer.
	for _, c := range cands {
		load, minAdd := c.Load.IOPS, o.MinAddIOPS
		if countOK(load) < 2*o.MinSeg {
			load, minAdd = c.Load.MBs, o.MinAddMBs
		}
		corr := Pearson(load, lat)
		if math.IsNaN(corr) || corr < o.SuspectCorr {
			continue
		}
		cp := ChangePoint(load, o.MinSeg)
		rise := riseAt(load, sh.At)
		if cp.At >= 0 && cp.Before > 0 {
			rise = math.Max(rise, cp.After/cp.Before)
		}
		if math.IsNaN(rise) || rise < o.SuspectRise {
			continue
		}
		// From idle (before 0) the ratio is +Inf, which JSON cannot carry: the
		// whole answer failed for the commonest cause, a job that starts.
		rise = math.Min(rise, MaxRise)
		split := sh.At
		if cp.At >= 0 {
			split = cp.At
		}
		if added := meanRange(load, split, len(load)) - meanRange(load, 0, split); !(added >= minAdd) {
			continue
		}
		// A load that stepped up after the victim's latency did (more than one
		// step later) is not its cause: a second change or a side effect of
		// it. Seen live: a LUN that rose 10 min after a QoS throttle began was
		// named "the likely cause".
		if cp.At >= 0 && cp.At > sh.At+1 {
			continue
		}
		s := Suspect{Name: c.Name, Kind: c.Kind, Shared: c.Shared, Corr: corr, Rise: rise, ChangedAt: cp.At,
			Before: cp.Before, After: cp.After}
		s.Unit = c.Unit
		if cp.At >= 0 {
			s.LeadSteps = sh.At - cp.At
			s.First = cp.At <= sh.At
		}
		out.Suspects = append(out.Suspects, s)
	}
	tier := func(x Suspect) int { // changed before the victim, with it, after it
		switch {
		case x.ChangedAt < 0 || !x.First:
			return 2
		case x.LeadSteps > 0:
			return 0
		}
		return 1
	}
	sort.SliceStable(out.Suspects, func(i, j int) bool {
		a, b := out.Suspects[i], out.Suspects[j]
		if ta, tb := tier(a), tier(b); ta != tb {
			return ta < tb // changed first is the likelier cause
		}
		if math.Abs(a.Corr-b.Corr) > 0.05 {
			return a.Corr > b.Corr
		}
		return a.Rise > b.Rise
	})
	if len(out.Suspects) > o.Top {
		out.Suspects = out.Suspects[:o.Top]
	}
	if selfUp {
		beat := false
		for _, x := range out.Suspects {
			beat = beat || x.First && x.Rise >= math.Max(2, 1.5*selfMax)
		}
		if !beat {
			out.Verdict, out.Suspects = "self", nil
			return out
		}
	}
	out.Verdict = "contention"
	if len(out.Suspects) == 0 {
		out.Verdict = "unclear"
	}
	return out
}

func nz(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return v
}

func countOK(s Series) int {
	n := 0
	for _, v := range s {
		if !math.IsNaN(v) {
			n++
		}
	}
	return n
}
