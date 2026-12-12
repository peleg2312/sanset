package fingerprint

import (
	"fmt"
	"math"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Report is one run over every object: what the Workload changes page lists.
type Report struct {
	At       time.Time      `json:"at"`
	Objects  int            `json:"objects"`
	Learning int            `json:"learning"`
	Tiny     int            `json:"tiny"`
	NoData   int            `json:"noData"`
	Changed  int            `json:"changed"`
	ByKind   map[string]int `json:"byKind"`
	Changes  []Row          `json:"changes"` // flagged objects, highest impact first
	Types    []Type         `json:"types"`
	K        int            `json:"k"`
	Sil      float64        `json:"silhouette"`
	RunMs    int64          `json:"runMs"`
	Params   ParamsJSON     `json:"params"`
}

// ParamsJSON is what the page says about the thresholds.
type ParamsJSON struct {
	ZEnter, ZExit, MinIOPS, MinMBps float64
	RecentDays, BaselineDays        int
}

// Row is one changed object.
type Row struct {
	Kind     string         `json:"kind"`
	System   string         `json:"system"`
	ID       string         `json:"id"`
	Group    string         `json:"group"`
	Z        float64        `json:"z"`
	Distance float64        `json:"distance"` // sqrt(D^2)
	Impact   float64        `json:"impact"`
	Share    float64        `json:"share"` // of its group's I/O
	IOPSNow  float64        `json:"iopsNow"`
	IOPSBase float64        `json:"iopsBase"`
	MBNow    float64        `json:"mbNow"`
	MBBase   float64        `json:"mbBase"`
	Since    time.Time      `json:"since,omitzero"`
	Top      []Contribution `json:"top"`
	Explain  []string       `json:"explain"`
	TypeNow  string         `json:"typeNow,omitempty"`
	TypeBase string         `json:"typeBase,omitempty"`
}

// Engine runs the analysis and keeps the last results for detail views.
type Engine struct {
	P Params

	mu      sync.RWMutex
	report  *Report
	res     map[Key]*Result
	descs   map[Key]Desc
	types   map[Key][2]int // base type, now type
	cl      *Clustering
	changed map[Key]bool
}

// NewEngine with the given params.
func NewEngine(p Params) *Engine { return &Engine{P: p, changed: map[Key]bool{}} }

// Run analyses every object of the store at now.
func (e *Engine) Run(s *Store, now time.Time) *Report {
	t0 := time.Now()
	objs := s.Objects()
	pr := newPrep(now, e.P)
	e.mu.RLock()
	prev := e.changed
	e.mu.RUnlock()
	res := make([]Result, len(objs))
	var wg sync.WaitGroup
	workers := max(1, min(4, runtime.GOMAXPROCS(0)))
	ch := make(chan int, 256)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				res[i] = analyze(objs[i], pr, e.P, prev[objs[i].Key])
			}
		}()
	}
	for i := range objs {
		ch <- i
	}
	close(ch)
	wg.Wait()

	rep := &Report{At: now, ByKind: map[string]int{}, Params: ParamsJSON{e.P.ZEnter, e.P.ZExit, e.P.MinIOPS, e.P.MinMBps, e.P.RecentDays, e.P.BaselineDays}}
	// Group totals for the share of the shared resource.
	tot := map[string]float64{}
	for i := range res {
		tot[res[i].Kind+"\x00"+res[i].Group] += volIOPS(&res[i])
	}
	var keys []Key
	var ds []Desc
	idx := map[Key]*Result{}
	changed := map[Key]bool{}
	for i := range res {
		r := &res[i]
		idx[r.Key] = r
		rep.Objects++
		switch r.Status {
		case StatusLearning:
			rep.Learning++
		case StatusTiny:
			rep.Tiny++
		case StatusNoData:
			rep.NoData++
		case StatusChanged:
			rep.Changed++
			rep.ByKind[r.Kind]++
			changed[r.Key] = true
		}
		if t := tot[r.Kind+"\x00"+r.Group]; t > 0 {
			r.Share = volIOPS(r) / t
		}
		if r.Status == StatusOK || r.Status == StatusChanged {
			keys = append(keys, r.Key)
			ds = append(ds, DescOf(r.Base))
		}
	}
	cl := Cluster(keys, ds)
	descs := make(map[Key]Desc, len(keys))
	types := map[Key][2]int{}
	for i, k := range keys {
		descs[k] = ds[i]
		if cl != nil {
			b, _ := cl.Assign(ds[i])
			nw, _ := cl.Assign(DescOf(idx[k].Now))
			types[k] = [2]int{b, nw}
		}
	}
	if cl != nil {
		rep.Types, rep.K, rep.Sil = cl.Types, cl.K, cl.Sil
	}
	for i := range res {
		r := &res[i]
		if r.Status != StatusChanged {
			continue
		}
		r.Impact = impact(r)
		row := Row{Kind: r.Kind, System: r.System, ID: r.ID, Group: r.Group, Z: round2(r.Z), Distance: round2(math.Sqrt(r.D2)),
			Impact: round2(r.Impact), Share: math.Round(r.Share*1000) / 1000, IOPSNow: math.Round(r.Now.IOPS), IOPSBase: math.Round(r.BaseIOPS),
			MBNow: round2(nz(r.Now.MBps)), MBBase: round2(nz(r.BaseMBps)), Since: r.Since}
		for j, c := range finiteContrib(r.Contrib) {
			if j < 3 && c.Share >= 0.05 {
				row.Top = append(row.Top, c)
			}
		}
		if t, ok := types[r.Key]; ok && cl != nil {
			row.TypeBase, row.TypeNow = cl.Types[t[0]].Name, cl.Types[t[1]].Name
		}
		row.Explain = Explain(r, row.TypeBase, row.TypeNow)
		rep.Changes = append(rep.Changes, row)
	}
	sort.SliceStable(rep.Changes, func(a, b int) bool { return rep.Changes[a].Impact > rep.Changes[b].Impact })
	rep.RunMs = time.Since(t0).Milliseconds()
	e.mu.Lock()
	e.report, e.res, e.descs, e.types, e.cl, e.changed = rep, idx, descs, types, cl, changed
	e.mu.Unlock()
	return rep
}

// Report is the last run's report (nil before the first run).
func (e *Engine) Report() *Report {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.report
}

// volIOPS is the object's load for its share: the larger of now and normal
// (an object that went quiet still held that share).
func volIOPS(r *Result) float64 {
	return math.Max(nz(r.Now.IOPS), nz(r.BaseIOPS))
}

// impact = distance x volume x effect on the shared resource:
// sqrt(D^2) x sqrt(IOPS/1000 + MB/s/100) x (1 + 4 x share of the group).
func impact(r *Result) float64 {
	v := math.Sqrt(volIOPS(r)/1000 + math.Max(nz(r.Now.MBps), nz(r.BaseMBps))/100)
	return math.Sqrt(r.D2) * v * (1 + 4*r.Share)
}

// Detail is one object's full view.
type Detail struct {
	Kind      string         `json:"kind"`
	System    string         `json:"system"`
	ID        string         `json:"id"`
	Group     string         `json:"group"`
	Status    string         `json:"status"`
	At        time.Time      `json:"at"`
	Z         float64        `json:"z"`
	Distance  float64        `json:"distance"`
	P         int            `json:"features"`
	Shrink    float64        `json:"shrinkage"`
	Impact    float64        `json:"impact"`
	Share     float64        `json:"share"`
	Since     time.Time      `json:"since,omitzero"`
	Features  []FeatureRow   `json:"featureRows"`
	Contrib   []Contribution `json:"contributions"`
	Profile   []float64      `json:"profile"`     // 168, last 7 days
	BaseProf  []float64      `json:"baseProfile"` // 168, baseline weeks
	Days      []*float64     `json:"days"`        // z of the last 7 daily windows (null: not enough data)
	Changes   []ChangePoint  `json:"changePoints"`
	Explain   []string       `json:"explain"`
	BusyNow   string         `json:"busyNow"`
	BusyBase  string         `json:"busyBase"`
	TypeNow   string         `json:"typeNow,omitempty"`
	TypeBase  string         `json:"typeBase,omitempty"`
	LooksLike []Neighbour    `json:"looksLike"`
}

// FeatureRow is one feature then vs now, in plain units.
type FeatureRow struct {
	Feature string  `json:"feature"`
	Label   string  `json:"label"`
	Base    float64 `json:"base"` // plain units: IOPS, MB/s, %, KB, x
	Now     float64 `json:"now"`
	Unit    string  `json:"unit"`
	Z       float64 `json:"z"`
	Share   float64 `json:"share"`
}

// Neighbour is an object that looks alike (same type, nearest descriptor).
type Neighbour struct {
	Kind   string  `json:"kind"`
	System string  `json:"system"`
	ID     string  `json:"id"`
	Dist   float64 `json:"dist"`
	Status string  `json:"status"`
}

// Detail of one object from the last run (false when unknown).
func (e *Engine) Detail(k Key, near int) (Detail, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	r := e.res[k]
	if r == nil || e.report == nil {
		return Detail{}, false
	}
	d := Detail{Kind: r.Kind, System: r.System, ID: r.ID, Group: r.Group, Status: r.Status, At: e.report.At,
		Z: round2(r.Z), Distance: round2(math.Sqrt(r.D2)), P: r.P, Shrink: round2(r.Shrink), Impact: round2(impact(r)),
		Share: math.Round(r.Share*1000) / 1000, Since: r.Since, Contrib: finiteContrib(r.Contrib),
		BusyNow: r.BusyNow, BusyBase: r.BusyBase}
	if d.Status != StatusChanged {
		d.Impact = 0
	}
	for i := 0; i < weekHours; i++ {
		d.Profile = append(d.Profile, math.Round(float64(r.Profile[i])*1e5)/1e5)
		d.BaseProf = append(d.BaseProf, math.Round(float64(r.BaseProf[i])*1e5)/1e5)
	}
	for _, z := range r.Days {
		if math.IsNaN(z) || math.IsInf(z, 0) {
			d.Days = append(d.Days, nil)
		} else {
			z := z
			d.Days = append(d.Days, &z)
		}
	}
	d.Changes = make([]ChangePoint, len(r.Changes))
	for i, cp := range r.Changes {
		cp.Text = cpText(cp, r.loc)
		cp.Sigma = round2(cp.Sigma)
		cp.Before, cp.After = round4(cp.Before), round4(cp.After)
		d.Changes[i] = cp
	}
	d.Features = featureRows(r)
	if t, ok := e.types[k]; ok && e.cl != nil {
		d.TypeBase, d.TypeNow = e.cl.Types[t[0]].Name, e.cl.Types[t[1]].Name
		// Looks alike: nearest objects of the same type by descriptor.
		my := e.descs[k]
		var ns []Neighbour
		for k2, d2 := range e.descs {
			if k2 == k || e.types[k2][0] != t[0] {
				continue
			}
			ns = append(ns, Neighbour{Kind: k2.Kind, System: k2.System, ID: k2.ID, Dist: e.cl.Dist(my, d2), Status: e.res[k2].Status})
		}
		sort.Slice(ns, func(a, b int) bool {
			if ns[a].Dist != ns[b].Dist {
				return ns[a].Dist < ns[b].Dist
			}
			return ns[a].Kind+ns[a].System+ns[a].ID < ns[b].Kind+ns[b].System+ns[b].ID
		})
		if len(ns) > near {
			ns = ns[:near]
		}
		for i := range ns {
			ns[i].Dist = round2(ns[i].Dist)
		}
		d.LooksLike = ns
	}
	if d.LooksLike == nil {
		d.LooksLike = []Neighbour{}
	}
	d.Explain = Explain(r, d.TypeBase, d.TypeNow)
	return d, true
}

// Keys lists the analysed objects (for search and tests).
func (e *Engine) Keys() []Key {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]Key, 0, len(e.res))
	for k := range e.res {
		out = append(out, k)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].String() < out[b].String() })
	return out
}

// Result of one object from the last run.
func (e *Engine) Result(k Key) (Result, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	r := e.res[k]
	if r == nil {
		return Result{}, false
	}
	return *r, true
}

func featureRows(r *Result) []FeatureRow {
	var out []FeatureRow
	byF := map[string]Contribution{}
	for _, c := range r.Contrib {
		byF[c.Feature] = c
	}
	for j := 0; j < NFeat; j++ {
		if j == FS1 {
			continue // the shape is one row
		}
		b, n := r.Base.X[j], r.Now.X[j]
		if math.IsNaN(b) && math.IsNaN(n) {
			continue
		}
		f := Features[j]
		row := FeatureRow{Feature: f.Name, Label: f.Label}
		c, ok := byF[f.Name]
		if ok {
			row.Z, row.Share = round2(c.Z), round2(c.Share)
			b = c.Base
		}
		switch j {
		case FLevel:
			row.Base, row.Now, row.Unit = math.Round(nz(r.BaseIOPS)), math.Round(nz(r.Now.IOPS)), "IOPS"
		case FMBps:
			row.Base, row.Now, row.Unit = round2(nz(r.BaseMBps)), round2(nz(r.Now.MBps)), "MB/s"
		case FWFrac, FRand, FUnred:
			row.Base, row.Now, row.Unit = math.Round(100*nz(b)), math.Round(100*nz(n)), "%"
		case FRSz, FWSz, FASz:
			row.Base, row.Now, row.Unit = kb(b), kb(n), "KB"
		case FBurst:
			row.Base, row.Now, row.Unit = round2(math.Exp2(nz(b))), round2(math.Exp2(nz(n))), "x"
		case FC1:
			row.Label, row.Unit = "busy hours", "shape"
			cs, ok2 := byF["shape_s"]
			if ok && ok2 {
				row.Z = round2(math.Hypot(c.Z, cs.Z))
				row.Share = round2(c.Share + cs.Share)
			}
			_, sb := peakHour(nz(r.Base.X[FC1]), nz(r.Base.X[FS1]))
			_, sn := peakHour(nz(n), nz(r.Now.X[FS1]))
			row.Base, row.Now = round2(sb), round2(sn) // concentration 0..1; the page shows BusyBase/BusyNow
		}
		out = append(out, row)
	}
	return out
}

// Explain says in plain words what changed, biggest part first.
func Explain(r *Result, typeBase, typeNow string) []string {
	var out []string
	// A change still going on, said against the normal for those hours.
	seen := map[string]bool{}
	open := make([]ChangePoint, 0, len(r.Changes))
	for _, cp := range r.Changes {
		if cp.End.IsZero() {
			open = append(open, cp)
		}
	}
	sort.SliceStable(open, func(a, b int) bool { return math.Abs(open[a].Sigma) > math.Abs(open[b].Sigma) })
	for _, cp := range open {
		if seen[cp.Feature] || len(out) >= 3 || r.Status != StatusChanged {
			continue
		}
		if !cpMaterial(cp) {
			continue
		}
		if s := cpPhrase(cp, r.loc); s != "" {
			seen[cp.Feature] = true
			out = append(out, s)
		}
	}
	shape := false
	for _, c := range r.Contrib {
		if c.Share < 0.08 || len(out) >= 4 {
			continue
		}
		if seen[c.Feature] || seen["level"] && c.Feature == "level" {
			continue
		}
		if s := phrase(r, c, &shape); s != "" {
			out = append(out, s)
		}
	}
	if typeBase != "" && typeNow != "" && typeBase != typeNow && r.Status == StatusChanged {
		out = append(out, "now acts like "+typeNow+" (was "+typeBase+")")
	}
	return out
}

func phrase(r *Result, c Contribution, shape *bool) string {
	up := c.Now > c.Base
	switch c.Feature {
	case "level":
		b, n := nz(r.BaseIOPS), nz(r.Now.IOPS)
		if n < b/4 {
			return fmt.Sprintf("went quiet: %s -> %s IOPS", num(b), num(n))
		}
		return fmt.Sprintf("I/O went from %s to %s IOPS", num(b), num(n))
	case "mbps":
		return fmt.Sprintf("throughput %s -> %s MB/s", num(nz(r.BaseMBps)), num(nz(r.Now.MBps)))
	case "wfrac":
		return fmt.Sprintf("writes went from %.0f%% to %.0f%% of I/O", 100*c.Base, 100*c.Now)
	case "rsz":
		return fmt.Sprintf("read size %s -> %s", size(c.Base), size(c.Now))
	case "wsz":
		return fmt.Sprintf("write size %s -> %s", size(c.Base), size(c.Now))
	case "asz":
		return fmt.Sprintf("I/O size %s -> %s", size(c.Base), size(c.Now))
	case "rand":
		if up {
			return fmt.Sprintf("more random: random I/O %.0f%% -> %.0f%%", 100*c.Base, 100*c.Now)
		}
		return fmt.Sprintf("more sequential: random I/O %.0f%% -> %.0f%%", 100*c.Base, 100*c.Now)
	case "unred":
		return fmt.Sprintf("unreducible data %.0f%% -> %.0f%%", 100*c.Base, 100*c.Now)
	case "burst":
		return fmt.Sprintf("peaks went from %.1fx to %.1fx the median hour", math.Exp2(c.Base), math.Exp2(c.Now))
	case "shape_c", "shape_s":
		if *shape {
			return ""
		}
		*shape = true
		if r.BusyNow != "" && r.BusyBase != "" && r.BusyNow != r.BusyBase {
			if r.BusyNow == "all day" {
				return "now busy all day instead of " + r.BusyBase
			}
			if r.BusyBase == "all day" {
				return "now busy " + r.BusyNow + " (was spread over the day)"
			}
			return "now busy " + r.BusyNow + " instead of " + r.BusyBase
		}
		return "daily pattern changed"
	}
	return ""
}

func num(v float64) string {
	switch {
	case v >= 100:
		s := fmt.Sprintf("%.0f", v)
		var b strings.Builder
		for i, ch := range s {
			if i > 0 && (len(s)-i)%3 == 0 {
				b.WriteByte(',')
			}
			b.WriteRune(ch)
		}
		return b.String()
	case v >= 10:
		return fmt.Sprintf("%.0f", v)
	default:
		return fmt.Sprintf("%.1f", v)
	}
}

func size(l2 float64) string {
	k := math.Exp2(l2)
	if k >= 1024 {
		return fmt.Sprintf("%.0fM", k/1024)
	}
	if k >= 10 {
		return fmt.Sprintf("%.0fK", k)
	}
	return fmt.Sprintf("%.1fK", k)
}

// cpPhrase says an open change point: "since Sat 08:00 I/O at 3% of normal
// for those hours".
func cpPhrase(cp ChangePoint, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	when := "since " + cp.Start.In(loc).Format("Mon 15:04")
	switch cp.Feature {
	case "level":
		ratio := math.Pow(10, cp.After-cp.Before) // log10(IOPS+1): close enough to the IOPS ratio
		if ratio < 1 {
			return fmt.Sprintf("%s I/O at %.0f%% of normal for those hours", when, 100*ratio)
		}
		return fmt.Sprintf("%s I/O at %.1fx normal for those hours", when, ratio)
	case "wfrac":
		return fmt.Sprintf("%s writes %.0f%% of I/O (normal %.0f%%)", when, 100*cp.After, 100*cp.Before)
	case "rsz":
		return fmt.Sprintf("%s read size %s (normal %s)", when, size(cp.After), size(cp.Before))
	case "wsz":
		return fmt.Sprintf("%s write size %s (normal %s)", when, size(cp.After), size(cp.Before))
	case "rand":
		return fmt.Sprintf("%s random I/O %.0f%% (normal %.0f%%)", when, 100*cp.After, 100*cp.Before)
	case "unred":
		return fmt.Sprintf("%s unreducible data %.0f%% (normal %.0f%%)", when, 100*cp.After, 100*cp.Before)
	}
	return ""
}

// cpMaterial: the change point moved its feature by a plain-terms amount.
func cpMaterial(cp ChangePoint) bool {
	for _, f := range Features {
		if f.Name == cp.Feature {
			return math.Abs(cp.After-cp.Before) >= f.Material
		}
	}
	return false
}

// finiteContrib: NaN (a feature without a weekday center) is sent as 0.
func finiteContrib(cs []Contribution) []Contribution {
	out := make([]Contribution, len(cs))
	for i, c := range cs {
		for _, p := range []*float64{&c.Base, &c.Now, &c.Z, &c.Share} {
			if math.IsNaN(*p) || math.IsInf(*p, 0) {
				*p = 0
			}
		}
		c.Base, c.Now, c.Z, c.Share = round4(c.Base), round4(c.Now), round2(c.Z), round4(c.Share)
		out[i] = c
	}
	return out
}

func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }

// cpText is a change point in words, open or closed: "Tue 01:00-04:00: I/O
// at 6.0x normal for those hours".
func cpText(cp ChangePoint, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	s := cpPhrase(cp, loc)
	if cp.End.IsZero() || s == "" {
		return s
	}
	_, rest, _ := strings.Cut(s, cp.Start.In(loc).Format("Mon 15:04")+" ")
	end := cp.End.In(loc).Format("15:04")
	if cp.End.Sub(cp.Start) >= 24*time.Hour {
		end = cp.End.In(loc).Format("Mon 15:04")
	}
	return cp.Start.In(loc).Format("Mon 15:04") + "-" + end + ": " + rest
}
