package fingerprint

import (
	"math"
	"sort"
	"time"
)

// Params are the knobs (docs/fingerprints.md, "Parameters"). Defaults come
// from the backtest: about 0.3% of objects flagged per day with nothing planted.
type Params struct {
	Loc *time.Location
	// Volume floor: an object counts only when its normal or its now reaches
	// MinIOPS or MinMBps (tiny objects swing wildly and matter little).
	MinIOPS, MinMBps float64
	// Multivariate distance, as a Wilson-Hilferty z of the Mahalanobis D^2:
	// enter at ZEnter, stay changed while above ZExit (hysteresis).
	ZEnter, ZExit float64
	// CUSUM: reference k (in robust sigmas), the in-control run length per
	// stream that sets the alarm threshold h (Siegmund), the clip on each
	// step (a single wild hour cannot alarm alone) and the least length of
	// a change segment in steps.
	CusumK       float64
	ARLDays      float64
	Clip         float64
	MinHours     int // hourly streams
	MinBlocks    int // 4-hour streams
	LearnDays    int // baseline windows (days) an object needs
	MaxChanges   int // change points kept per object
	RecentDays   int // the "now" period: 7
	BaselineDays int // the baseline: the 28 days before it
}

// DefaultParams are the tuned defaults.
func DefaultParams() Params {
	return Params{Loc: time.Local, MinIOPS: 20, MinMBps: 1, ZEnter: 4.0, ZExit: 2.5,
		CusumK: 0.75, ARLDays: 180, Clip: 4, MinHours: 2, MinBlocks: 1, LearnDays: 14,
		MaxChanges: 8, RecentDays: 7, BaselineDays: 28}
}

// Status of an object.
const (
	StatusOK       = "ok"
	StatusChanged  = "changed"
	StatusLearning = "learning" // not enough history for a baseline
	StatusTiny     = "tiny"     // under the volume floor
	StatusNoData   = "no_data"  // nothing in the last day
)

// Contribution is one feature's part of the distance.
type Contribution struct {
	Feature string  `json:"feature"`
	Label   string  `json:"label"`
	Base    float64 `json:"base"`  // baseline value (feature units)
	Now     float64 `json:"now"`   // now
	Z       float64 `json:"z"`     // (now - base) / spread
	Share   float64 `json:"share"` // part of D^2 (0..1; negatives count as 0)
}

// ChangePoint is one CUSUM alarm segment.
type ChangePoint struct {
	Feature  string    `json:"feature"`
	Up       bool      `json:"up"`
	Start    time.Time `json:"start"`        // estimated start (last time the sum was zero)
	Detected time.Time `json:"detected"`     // when the sum crossed h
	End      time.Time `json:"end,omitzero"` // absent while still on
	Sigma    float64   `json:"sigma"`        // median step in robust sigmas
	Before   float64   `json:"before"`       // normal (feature units) over the segment
	After    float64   `json:"after"`        // observed
	Text     string    `json:"text,omitempty"`
}

// Result is one object's analysis.
type Result struct {
	Key
	Group    string
	Status   string
	Now      Window
	Base     Window // medians of the baseline days (same weekday-hour center for the X)
	D2       float64
	Z        float64 // Wilson-Hilferty z of D2
	P        int     // features used
	Shrink   float64 // Ledoit-Wolf weight
	loc      *time.Location
	Contrib  []Contribution
	Days     []float64 // z of the last RecentDays daily windows, oldest first
	Changes  []ChangePoint
	Since    time.Time // start of the change (first CUSUM start among the top features, else first day over ZEnter)
	Material bool
	// The weekly shapes are float32: the engine keeps every object's Result
	// for the detail view (~125k objects at full scale), and two float64
	// shapes were 2.7 KB of each, 330 MB, twice during a run. The shares
	// come from 8-bit history and are shown to 5 decimals.
	Profile  [weekHours]float32 // last 7 days, share of the week's I/O per local hour of week (Monday 00:00 first)
	BaseProf [weekHours]float32 // median of the 4 baseline weeks, same scale
	BusyNow  string             // busiest 3 hours of the last day, "01:00-04:00" or "all day"
	BusyBase string             // the same of the baseline's average day
	BaseIOPS float64
	BaseMBps float64
	Impact   float64
	Share    float64 // part of its group's I/O
}

// days back of window d's end: d days.
type prep struct {
	c    *clock
	end  int64   // now: the newest whole hour + 1
	ends []int64 // window ends, d = 0..RecentDays+BaselineDays-1
	// recent hours [end-168, end) and, for each, its hours 1..4 weeks back.
	back [][4]int64
}

func newPrep(now time.Time, p Params) *prep {
	c := newClock(now, p.Loc)
	end := HourOf(now) // the current hour is not complete
	pr := &prep{c: c, end: end}
	n := p.RecentDays + p.BaselineDays
	pr.ends = make([]int64, n)
	for d := 0; d < n; d++ {
		pr.ends[d] = c.back(end, d)
	}
	pr.back = make([][4]int64, weekHours)
	for i := 0; i < weekHours; i++ {
		h := end - weekHours + int64(i)
		for w := 1; w <= 4; w++ {
			pr.back[i][w-1] = c.back(h, 7*w)
		}
	}
	return pr
}

// Analyze computes one object's fingerprint, distance and change points at
// now. prevChanged: the object was flagged in the last run (hysteresis).
func Analyze(o *Object, now time.Time, p Params, prevChanged bool) Result {
	return analyze(o, newPrep(now, p), p, prevChanged)
}

func analyze(o *Object, pr *prep, p Params, prevChanged bool) Result {
	r := Result{Key: o.Key, Group: o.Group, Status: StatusOK, loc: p.Loc}
	nR, nB := p.RecentDays, p.BaselineDays
	wins := make([]Window, nR+nB)
	for d := range wins {
		wins[d] = pr.c.window(o, pr.ends[d], 24)
	}
	r.Now = wins[0]
	r.profiles(o, pr)
	if r.Now.Hours == 0 {
		r.Status = StatusNoData
		return r
	}
	// Baseline medians of the plain values (volume, describing).
	r.Base = Window{X: nanArr(), MBps: math.NaN()}
	for i := range r.Base.Extra {
		r.Base.Extra[i] = math.NaN()
	}
	var iops, mbps []float64
	have := 0
	for d := nR; d < nR+nB; d++ {
		if wins[d].Hours > 0 && !math.IsNaN(wins[d].X[FLevel]) {
			have++
			iops = append(iops, wins[d].IOPS)
			mbps = append(mbps, wins[d].MBps)
		}
	}
	r.BaseIOPS, r.BaseMBps = median(iops), median(mbps)
	for j := 0; j < NFeat; j++ {
		col := make([]float64, 0, nB)
		for d := nR; d < nR+nB; d++ {
			col = append(col, wins[d].X[j])
		}
		r.Base.X[j] = median(col)
	}
	for j := 0; j < NExtra; j++ {
		col := make([]float64, 0, nB)
		for d := nR; d < nR+nB; d++ {
			col = append(col, wins[d].Extra[j])
		}
		r.Base.Extra[j] = median(col)
	}
	r.Base.Extra[XWeekend] = weekendRatio(r.BaseProf)
	r.Now.Extra[XWeekend] = weekendRatio(r.Profile)
	r.Base.IOPS, r.Base.MBps = r.BaseIOPS, r.BaseMBps
	if have < p.LearnDays {
		r.Status = StatusLearning
		return r
	}
	big := func(i, m float64) bool { return i >= p.MinIOPS || (!math.IsNaN(m) && m >= p.MinMBps) }
	if !big(r.Now.IOPS, r.Now.MBps) && !big(r.BaseIOPS, r.BaseMBps) {
		r.Status = StatusTiny
		return r
	}
	m := r.distance(wins, p)
	if m == nil {
		r.Status = StatusLearning
		return r
	}
	r.changePoints(o, pr, p)
	r.Material = r.material()
	enter := r.Z >= p.ZEnter || (prevChanged && r.Z >= p.ZExit)
	if enter && r.Material && r.recentAlarm(pr, p) {
		r.Status = StatusChanged
		r.since(pr, p)
	}
	return r
}

// model is an object's baseline for the multivariate distance.
type model struct {
	feats  []int
	center [][]float64 // per weekday group (d mod 7), per used feature
	nIn    []int       // group sizes
	scale  []float64
	L      [][]float64
}

// distance fits the weekday-centered, robustly scaled, Ledoit-Wolf baseline
// and scores the recent windows. Returns nil without enough history.
func (r *Result) distance(wins []Window, p Params) *model {
	nR, nB := p.RecentDays, p.BaselineDays
	m := &model{}
	for j := 0; j < NFeat; j++ {
		if math.IsNaN(wins[0].X[j]) {
			continue
		}
		n := 0
		for d := nR; d < nR+nB; d++ {
			if !math.IsNaN(wins[d].X[j]) {
				n++
			}
		}
		if n >= p.LearnDays {
			m.feats = append(m.feats, j)
		}
	}
	q := len(m.feats)
	if q == 0 {
		return nil
	}
	// Weekday groups: baseline windows whose end is the same weekday-hour.
	groups := make([][]int, 7)
	for d := nR; d < nR+nB; d++ {
		groups[d%7] = append(groups[d%7], d)
	}
	m.center = make([][]float64, 7)
	m.nIn = make([]int, 7)
	for g := range groups {
		m.center[g] = make([]float64, q)
		for k, j := range m.feats {
			col := []float64{}
			for _, d := range groups[g] {
				col = append(col, wins[d].X[j])
			}
			m.center[g][k] = median(col)
			if k == 0 {
				m.nIn[g] = len(clean(col))
			}
		}
	}
	// Leave-one-out residuals of the baseline days against their own
	// weekday group, widened by the median's own noise.
	var rows [][]float64
	raw := make([][]float64, q)
	for d := nR; d < nR+nB; d++ {
		g := groups[d%7]
		e := make([]float64, q)
		ok := false
		for k, j := range m.feats {
			x := wins[d].X[j]
			if math.IsNaN(x) {
				e[k] = math.NaN()
				continue
			}
			var others []float64
			for _, d2 := range g {
				if d2 != d {
					others = append(others, wins[d2].X[j])
				}
			}
			others = clean(others)
			if len(others) == 0 {
				e[k] = math.NaN()
				continue
			}
			e[k] = (x - median(others)) / math.Sqrt(1+vMed(len(others)))
			raw[k] = append(raw[k], e[k])
			ok = true
		}
		if ok {
			rows = append(rows, e)
		}
	}
	m.scale = make([]float64, q)
	for k, j := range m.feats {
		s := mad(raw[k], 0)
		if math.IsNaN(s) || s < Features[j].Floor {
			s = Features[j].Floor
		}
		m.scale[k] = s
	}
	if len(rows) < max(p.LearnDays/2, q+2) {
		return nil
	}
	for _, e := range rows {
		for k := range e {
			if math.IsNaN(e[k]) {
				e[k] = 0 // a missing day adds no spread
			} else {
				e[k] /= m.scale[k]
				e[k] = math.Max(-8, math.Min(8, e[k]))
			}
		}
	}
	S, shrink := ledoitWolf(rows)
	L := cholesky(S)
	if L == nil {
		return nil
	}
	// One reweighting step: drop baseline days far out (they may hold an
	// earlier change) and fit again.
	cut := chi2Q(1.96, q)
	var keep [][]float64
	for _, e := range rows {
		if dot(e, solveChol(L, e)) <= cut {
			keep = append(keep, e)
		}
	}
	if len(keep) >= max(p.LearnDays/2, q+2) && len(keep) < len(rows) {
		if S2, sh2 := ledoitWolf(keep); cholesky(S2) != nil {
			S, shrink = S2, sh2
			L = cholesky(S2)
		}
	}
	m.L = L
	r.Shrink = shrink
	r.P = q
	// Score now and each recent day.
	r.Days = make([]float64, nR)
	for d := nR - 1; d >= 0; d-- {
		u, ok := m.standardize(wins[d].X, d%7)
		z := math.NaN()
		if ok {
			d2 := dot(u, solveChol(L, u))
			z = whZ(d2, q)
			if d == 0 {
				r.D2 = d2
				r.Z = z
				w := solveChol(L, u)
				var pos float64
				for k := range u {
					pos += math.Max(0, u[k]*w[k])
				}
				for k, j := range m.feats {
					c := Contribution{Feature: Features[j].Name, Label: Features[j].Label,
						Base: m.center[0][k], Now: wins[0].X[j], Z: u[k]}
					if pos > 0 {
						c.Share = math.Max(0, u[k]*w[k]) / pos
					}
					r.Contrib = append(r.Contrib, c)
				}
				sort.SliceStable(r.Contrib, func(a, b int) bool { return r.Contrib[a].Share > r.Contrib[b].Share })
			}
		}
		r.Days[nR-1-d] = round2(z)
	}
	return m
}

func (m *model) standardize(x [NFeat]float64, g int) ([]float64, bool) {
	u := make([]float64, len(m.feats))
	widen := math.Sqrt(1 + vMed(m.nIn[g]))
	for k, j := range m.feats {
		if math.IsNaN(x[j]) || math.IsNaN(m.center[g][k]) {
			u[k] = 0
			continue
		}
		u[k] = (x[j] - m.center[g][k]) / (m.scale[k] * widen)
		u[k] = math.Max(-30, math.Min(30, u[k]))
	}
	return u, true
}

func dot(a, b []float64) float64 {
	s := 0.0
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	return math.Round(v*100) / 100
}

// material: at least one feature moved by a plain-terms amount (2x IOPS,
// 12 points of write share, 1.5x size...), measured against the baseline
// center the distance used.
func (r *Result) material() bool {
	var dc, ds float64
	for _, c := range r.Contrib {
		if math.IsNaN(c.Now) || math.IsNaN(c.Base) {
			continue
		}
		d := c.Now - c.Base
		switch c.Feature {
		case "shape_c":
			dc = d
			continue
		case "shape_s":
			ds = d
			continue
		}
		for _, f := range Features {
			if f.Name == c.Feature && math.Abs(d) >= f.Material {
				return true
			}
		}
	}
	return math.Hypot(dc, ds) >= Features[FC1].Material
}

// stream is one CUSUM input: robust z steps at known times.
type stream struct {
	feature string
	step    time.Duration
	minLen  int
	t       []int64 // hour index of each step
	r       []float64
	center  []float64 // normal, feature units
	x       []float64 // observed, feature units
}

// changePoints runs the two-sided CUSUMs over the recent week.
func (r *Result) changePoints(o *Object, pr *prep, p Params) {
	var ss []stream
	// Hourly level: log10(IOPS+1) against the same wall-clock hour 1..4 weeks back.
	{
		s := stream{feature: "level", step: time.Hour, minLen: p.MinHours}
		cur := make([]float64, weekHours)
		base := make([][]float64, weekHours)
		for i := 0; i < weekHours; i++ {
			cur[i] = lg(o.Hour(pr.end - weekHours + int64(i)))
			base[i] = make([]float64, 4)
			for w := 0; w < 4; w++ {
				base[i][w] = lg(o.Hour(pr.back[i][w]))
			}
		}
		sigma := looSigma(base, Features[FLevel].Floor)
		for i := 0; i < weekHours; i++ {
			c := median(base[i])
			n := len(clean(base[i]))
			if math.IsNaN(cur[i]) || n < 2 {
				continue
			}
			s.t = append(s.t, pr.end-weekHours+int64(i))
			s.center = append(s.center, c)
			s.x = append(s.x, cur[i])
			s.r = append(s.r, (cur[i]-c)/(sigma*math.Sqrt(1+vMed(n))))
		}
		ss = append(ss, s)
	}
	// 4-hour features, against the same block 1..4 weeks (42 blocks) back.
	b1 := floorDiv(pr.end, BlockH) // first incomplete block
	nb := int64(weekHours / BlockH)
	medI := quantile(hoursOf(o, pr.end-Hours, pr.end), 0.5)
	bI := make([]float64, 5*nb) // mean IOPS of blocks b1-5nb .. b1-1
	for i := range bI {
		bI[i] = blockIOPS(o, b1-5*nb+int64(i))
	}
	for _, bf := range []struct {
		f    int
		name string
		fl   float64
	}{{BWFrac, "wfrac", Features[FWFrac].Floor}, {BRSz, "rsz", Features[FRSz].Floor}, {BWSz, "wsz", Features[FWSz].Floor},
		{BRand, "rand", Features[FRand].Floor}, {BUnred, "unred", Features[FUnred].Floor}} {
		if bf.f == BRSz && math.IsNaN(r.Now.X[FRSz]) || bf.f == BWSz && math.IsNaN(r.Now.X[FWSz]) {
			continue
		}
		s := stream{feature: bf.name, step: BlockH * time.Hour, minLen: p.MinBlocks}
		cur := make([]float64, nb)
		base := make([][]float64, nb)
		quiet := func(b int64) bool { // a nearly idle block's ratios are noise
			return bf.f != BUnred && bI[b-(b1-5*nb)] < math.Max(1, 0.05*medI)
		}
		for i := int64(0); i < nb; i++ {
			b := b1 - nb + i
			cur[i] = math.NaN()
			if !quiet(b) {
				cur[i] = o.BlockAt(bf.f, b)
			}
			base[i] = make([]float64, 4)
			for w := int64(0); w < 4; w++ {
				bb := b - nb*(w+1)
				base[i][w] = math.NaN()
				if !quiet(bb) {
					base[i][w] = o.BlockAt(bf.f, bb)
				}
			}
		}
		sigma := looSigma(base, bf.fl)
		for i := int64(0); i < nb; i++ {
			n := len(clean(base[i]))
			if math.IsNaN(cur[i]) || n < 2 {
				continue
			}
			c := median(base[i])
			s.t = append(s.t, (b1-nb+i)*BlockH)
			s.center = append(s.center, c)
			s.x = append(s.x, cur[i])
			s.r = append(s.r, (cur[i]-c)/(sigma*math.Sqrt(1+vMed(n))))
		}
		if len(s.t) > 0 {
			ss = append(ss, s)
		}
	}
	for _, s := range ss {
		stepsPerDay := float64(24*time.Hour) / float64(s.step)
		h := HForARL(p.CusumK, p.ARLDays*stepsPerDay)
		r.Changes = append(r.Changes, cusum(s, p, h)...)
	}
	sort.SliceStable(r.Changes, func(a, b int) bool { return r.Changes[a].Detected.After(r.Changes[b].Detected) })
	if len(r.Changes) > p.MaxChanges {
		r.Changes = r.Changes[:p.MaxChanges]
	}
}

func lg(x float64) float64 {
	if math.IsNaN(x) {
		return x
	}
	return math.Log10(x + 1)
}

func hoursOf(o *Object, from, to int64) []float64 {
	out := make([]float64, 0, to-from)
	for h := from; h < to; h++ {
		out = append(out, o.Hour(h))
	}
	return out
}

func blockIOPS(o *Object, b int64) float64 {
	var s, n float64
	for h := b * BlockH; h < (b+1)*BlockH; h++ {
		if x := o.Hour(h); !math.IsNaN(x) {
			s += x
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return s / n
}

// looSigma: the noise of one observation, from each baseline week against
// the median of the other weeks of the same slot (pooled over all slots),
// corrected for that median's own noise. At least floor.
func looSigma(base [][]float64, floor float64) float64 {
	res := make([]float64, 0, 4*len(base))
	var o [8]float64
	for _, row := range base {
		for w, x := range row {
			if math.IsNaN(x) {
				continue
			}
			n := 0
			for w2, y := range row {
				if w2 != w && !math.IsNaN(y) && n < len(o) {
					o[n] = y
					n++
				}
			}
			if n == 0 {
				continue
			}
			res = append(res, (x-median(o[:n]))*invSqrt1v[n])
		}
	}
	s := mad(res, 0)
	if math.IsNaN(s) || s < floor {
		return floor
	}
	return s
}

// invSqrt1v[m] = 1/sqrt(1+vMed(m)).
var invSqrt1v = func() (a [9]float64) {
	for m := range a {
		a[m] = 1 / math.Sqrt(1+vMed(m))
	}
	return
}()

// cusum runs Page's two-sided CUSUM with clipped steps and hysteresis:
// alarm when a sum passes h, the segment lasts while it stays over h/2,
// the start is the last step the sum was zero. Sums are capped at 1.5h so
// a segment ends within h/k steps after the object goes back to normal.
func cusum(s stream, p Params, h float64) []ChangePoint {
	var out []ChangePoint
	for _, up := range []bool{true, false} {
		S := 0.0
		zero := -1 // last index with S == 0
		on := false
		var cp ChangePoint
		startI := 0
		close := func(endI int, open bool) {
			// The segment ends at its last step that still pushed the sum up.
			for endI > startI+1 {
				v := s.r[endI-1]
				if !up {
					v = -v
				}
				if v > p.CusumK {
					break
				}
				endI--
			}
			if endI-startI >= s.minLen {
				var rs, bs, xs []float64
				for i := startI; i < endI; i++ {
					rs = append(rs, s.r[i])
					bs = append(bs, s.center[i])
					xs = append(xs, s.x[i])
				}
				cp.Sigma = round2(median(rs))
				cp.Before, cp.After = median(bs), median(xs)
				if !open {
					cp.End = HourTime(s.t[endI-1]).Add(s.step)
				}
				out = append(out, cp)
			}
		}
		for i, v := range s.r {
			v = math.Max(-p.Clip, math.Min(p.Clip, v))
			if !up {
				v = -v
			}
			S = math.Min(1.5*h, math.Max(0, S+v-p.CusumK))
			if S == 0 {
				zero = i
			}
			switch {
			case !on && S > h:
				on = true
				startI = zero + 1
				cp = ChangePoint{Feature: s.feature, Up: up, Start: HourTime(s.t[startI]), Detected: HourTime(s.t[i]).Add(s.step)}
			case on && S <= h/2:
				on = false
				close(i, false)
			}
		}
		if on {
			close(len(s.r), true)
		}
	}
	return out
}

// recentAlarm: a change segment is on, or ended within the last day.
func (r *Result) recentAlarm(pr *prep, p Params) bool {
	cut := HourTime(pr.end - 24)
	for _, c := range r.Changes {
		if c.End.IsZero() || c.End.After(cut) {
			return true
		}
	}
	return false
}

// since: the earliest start among the alarm segments of the features that
// carry most of the distance, else the first recent day over ZEnter.
func (r *Result) since(pr *prep, p Params) {
	top := map[string]bool{}
	for i, c := range r.Contrib {
		if i < 3 && c.Share >= 0.15 {
			f := c.Feature
			switch f {
			case "mbps", "burst", "shape_c", "shape_s":
				f = "level"
			case "asz":
				f = "wsz"
			}
			top[f] = true
		}
	}
	for _, c := range r.Changes {
		if top[c.Feature] && (r.Since.IsZero() || c.Start.Before(r.Since)) {
			r.Since = c.Start
		}
	}
	if r.Since.IsZero() {
		for i, z := range r.Days {
			if z >= p.ZEnter {
				d := len(r.Days) - 1 - i
				r.Since = HourTime(pr.ends[d] - 24)
				break
			}
		}
	}
}

// profiles fills the 168-bin weekly shapes: the last 7 days and the median
// of the 4 weeks before, each as a share of its week's I/O.
func (r *Result) profiles(o *Object, pr *prep) {
	var sn, sb float64
	var dayNow, dayBase [24]float64
	var prof, base [weekHours]float64
	for i := 0; i < weekHours; i++ {
		h := pr.end - weekHours + int64(i)
		bin := pr.c.hourOfWeek(h)
		if x := o.Hour(h); !math.IsNaN(x) {
			prof[bin] = x
			sn += x
			if i >= weekHours-24 {
				dayNow[bin%24] += x
			}
		}
		b := make([]float64, 4)
		for w := 0; w < 4; w++ {
			b[w] = o.Hour(pr.back[i][w])
		}
		if m := median(b); !math.IsNaN(m) {
			base[bin] = m
			sb += m
			dayBase[bin%24] += m
		}
	}
	r.BusyNow, r.BusyBase = busy(dayNow), busy(dayBase)
	for i := range prof {
		if sn > 0 {
			prof[i] /= sn
		}
		if sb > 0 {
			base[i] /= sb
		}
		r.Profile[i], r.BaseProf[i] = float32(prof[i]), float32(base[i])
	}
}

// weekendRatio is log2(mean weekend hour / mean weekday hour) of a profile.
func weekendRatio(p [weekHours]float32) float64 {
	var wd, we float64
	for i, v := range p {
		if i >= 5*24 {
			we += float64(v)
		} else {
			wd += float64(v)
		}
	}
	if wd <= 0 {
		return math.NaN()
	}
	return math.Log2((we/48 + 1e-6) / (wd/120 + 1e-6))
}

// busy is the busiest 3-hour stretch of a day profile, or "all day" when no
// 3 hours hold 1.6x their fair share.
func busy(day [24]float64) string {
	var tot float64
	for _, v := range day {
		tot += v
	}
	if tot <= 0 {
		return ""
	}
	best, bi := -1.0, 0
	for i := 0; i < 24; i++ {
		s := day[i] + day[(i+1)%24] + day[(i+2)%24]
		if s > best {
			best, bi = s, i
		}
	}
	if best/tot < 1.6*3/24 {
		return "all day"
	}
	return hhmm(float64(bi)) + "-" + hhmm(float64(bi+3))
}
