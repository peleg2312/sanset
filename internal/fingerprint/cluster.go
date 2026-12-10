package fingerprint

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
)

// Workload types: every object's typical behaviour (its baseline) is a
// point in a small, scale-free space: write share, read and write size,
// randomness, burstiness, daily shape (two harmonics) and weekend share.
// Not the level: a small and a big database look alike. Distance: mean of
// per-dimension |a-b| over the dimensions both have, each dimension scaled
// by its robust spread across all objects and clipped at 3 (a Gower-style
// L1, robust to outliers and to missing features). Clustering: k-medoids
// (PAM: BUILD then SWAP) on a fixed sample (CLARA), k from 3 to 8 chosen by
// the best average silhouette, then every object goes to its nearest medoid.

// Descriptor dims.
const (
	DWFrac = iota
	DRSz
	DWSz
	DRand
	DBurst
	DC1
	DS1
	DC2
	DS2
	DWeekend
	NDesc
)

var descFloor = [NDesc]float64{0.05, 0.3, 0.3, 0.05, 0.15, 0.05, 0.05, 0.05, 0.05, 0.15}

// Desc is a workload descriptor; NaN = not known.
type Desc [NDesc]float64

// DescOf builds the descriptor of a fingerprint window.
func DescOf(w Window) Desc {
	var d Desc
	d[DWFrac] = w.X[FWFrac]
	d[DRSz], d[DWSz] = w.X[FRSz], w.X[FWSz]
	if math.IsNaN(d[DRSz]) {
		d[DRSz] = w.X[FASz]
	}
	if math.IsNaN(d[DWSz]) {
		d[DWSz] = w.X[FASz]
	}
	d[DRand] = w.X[FRand]
	d[DBurst] = w.X[FBurst]
	d[DC1], d[DS1] = w.X[FC1], w.X[FS1]
	d[DC2], d[DS2] = w.Extra[XC2], w.Extra[XS2]
	d[DWeekend] = w.Extra[XWeekend]
	return d
}

// Type is one workload type (cluster).
type Type struct {
	ID      int     `json:"id"`
	Name    string  `json:"name"`
	Medoid  Key     `json:"medoid"`
	Count   int     `json:"count"`
	Typical Typical `json:"typical"`
}

// Typical is a type's medoid in plain numbers.
type Typical struct {
	WritePct float64 `json:"writePct"`
	ReadKB   float64 `json:"readKB"`
	WriteKB  float64 `json:"writeKB"`
	Busy     string  `json:"busy"` // "01:00-04:00", or "all day"
	Burst    float64 `json:"burst"`
}

type clusterer struct {
	scale [NDesc]float64
}

func (c *clusterer) dist(a, b *Desc) float64 {
	var s float64
	n := 0
	for i := 0; i < NDesc; i++ {
		if math.IsNaN(a[i]) || math.IsNaN(b[i]) {
			continue
		}
		s += math.Min(3, math.Abs(a[i]-b[i])/c.scale[i])
		n++
	}
	if n == 0 {
		return 3
	}
	return s / float64(n)
}

func newClusterer(ds []Desc) *clusterer {
	c := &clusterer{}
	for i := 0; i < NDesc; i++ {
		col := make([]float64, len(ds))
		for k := range ds {
			col[k] = ds[k][i]
		}
		s := mad(col, median(col))
		if math.IsNaN(s) || s < descFloor[i] {
			s = descFloor[i]
		}
		c.scale[i] = s
	}
	return c
}

// Clustering is the result: medoids, each object's type.
type Clustering struct {
	c       *clusterer
	Medoids []Desc
	Types   []Type
	K       int
	Sil     float64 // average silhouette of the chosen k
}

// Assign is the nearest type of a descriptor and the distance to it.
func (cl *Clustering) Assign(d Desc) (int, float64) {
	best, bd := -1, math.Inf(1)
	for i := range cl.Medoids {
		if x := cl.c.dist(&d, &cl.Medoids[i]); x < bd {
			best, bd = i, x
		}
	}
	return best, bd
}

// Dist is the descriptor distance.
func (cl *Clustering) Dist(a, b Desc) float64 { return cl.c.dist(&a, &b) }

// silTol: silhouettes this close count as equal.
const silTol = 0.03

// sampleSize bounds the PAM sample (CLARA): PAM is O(k n^2) per pass.
const sampleSize = 600

// Cluster groups descriptors (keys name them) into workload types.
func Cluster(keys []Key, ds []Desc) *Clustering {
	if len(ds) < 6 {
		return nil
	}
	c := newClusterer(ds)
	rng := rand.New(rand.NewPCG(42, 7))
	idx := rng.Perm(len(ds))
	if len(idx) > sampleSize {
		idx = idx[:sampleSize]
	}
	sort.Ints(idx)
	n := len(idx)
	D := make([][]float64, n)
	for i := range D {
		D[i] = make([]float64, n)
	}
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			d := c.dist(&ds[idx[i]], &ds[idx[j]])
			D[i][j], D[j][i] = d, d
		}
	}
	// k by the average silhouette; among ks within silTol of the best, the
	// largest (differences that small are within the noise of a 600-object
	// sample, and more types say more).
	best := -1.0
	sils := map[int]float64{}
	meds := map[int][]int{}
	for k := 3; k <= 8 && k < n/3; k++ {
		m := pam(D, k)
		sils[k], meds[k] = silhouette(D, m), m
		best = math.Max(best, sils[k])
	}
	var bestM []int
	for k := 8; k >= 3; k-- {
		if m, ok := meds[k]; ok && sils[k] >= best-silTol {
			bestM, best = m, sils[k]
			break
		}
	}
	if bestM == nil {
		return nil
	}
	cl := &Clustering{c: c, K: len(bestM), Sil: round2(best)}
	for _, i := range bestM {
		cl.Medoids = append(cl.Medoids, ds[idx[i]])
		cl.Types = append(cl.Types, Type{Medoid: keys[idx[i]]})
	}
	for _, d := range ds {
		t, _ := cl.Assign(d)
		cl.Types[t].Count++
	}
	// Biggest type first, ids follow.
	order := make([]int, len(cl.Types))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return cl.Types[order[a]].Count > cl.Types[order[b]].Count })
	var ms []Desc
	var ts []Type
	used := map[string]int{}
	for id, i := range order {
		t := cl.Types[i]
		t.ID = id
		t.Typical = typical(cl.Medoids[i])
		t.Name = typeName(cl.Medoids[i])
		if used[t.Name]++; used[t.Name] > 1 {
			// Same plain name as a bigger type: say what sets it apart.
			t.Name = fmt.Sprintf("%s, busy %s, %.0f%% writes", t.Name, t.Typical.Busy, t.Typical.WritePct)
		}
		ms = append(ms, cl.Medoids[i])
		ts = append(ts, t)
	}
	cl.Medoids, cl.Types = ms, ts
	return cl
}

// pam: BUILD (greedy) then SWAP until no swap lowers the total distance.
func pam(D [][]float64, k int) []int {
	n := len(D)
	near := make([]float64, n)
	for i := range near {
		near[i] = math.Inf(1)
	}
	isMed := make([]bool, n)
	var med []int
	for len(med) < k {
		bi, bg := -1, math.Inf(1)
		for c := 0; c < n; c++ {
			if isMed[c] {
				continue
			}
			g := 0.0
			for j := 0; j < n; j++ {
				g += math.Min(near[j], D[c][j])
			}
			if g < bg {
				bi, bg = c, g
			}
		}
		med = append(med, bi)
		isMed[bi] = true
		for j := 0; j < n; j++ {
			near[j] = math.Min(near[j], D[bi][j])
		}
	}
	cost := func(m []int) float64 {
		s := 0.0
		for j := 0; j < n; j++ {
			b := math.Inf(1)
			for _, x := range m {
				b = math.Min(b, D[x][j])
			}
			s += b
		}
		return s
	}
	cur := cost(med)
	for iter := 0; iter < 30; iter++ {
		// nearest and second-nearest medoid distance of each point
		d1 := make([]float64, n)
		d2 := make([]float64, n)
		n1 := make([]int, n)
		for j := 0; j < n; j++ {
			d1[j], d2[j] = math.Inf(1), math.Inf(1)
			for mi, x := range med {
				d := D[x][j]
				if d < d1[j] {
					d2[j], d1[j], n1[j] = d1[j], d, mi
				} else if d < d2[j] {
					d2[j] = d
				}
			}
		}
		bestDelta, bm, bh := -1e-9, -1, -1
		for h := 0; h < n; h++ {
			if isMed[h] {
				continue
			}
			for mi := range med {
				delta := 0.0
				Dh := D[h]
				for j := 0; j < n; j++ {
					dh := Dh[j]
					if n1[j] == mi {
						if dh < d2[j] {
							delta += dh - d1[j]
						} else {
							delta += d2[j] - d1[j]
						}
					} else if dh < d1[j] {
						delta += dh - d1[j]
					}
				}
				if delta < bestDelta {
					bestDelta, bm, bh = delta, mi, h
				}
			}
		}
		if bm < 0 {
			break
		}
		isMed[med[bm]] = false
		med[bm] = bh
		isMed[bh] = true
		cur += bestDelta
	}
	_ = cur
	return med
}

// silhouette is the mean silhouette width of the partition by nearest medoid.
func silhouette(D [][]float64, med []int) float64 {
	n := len(D)
	lab := make([]int, n)
	for j := 0; j < n; j++ {
		b, bd := 0, math.Inf(1)
		for mi, x := range med {
			if D[x][j] < bd {
				b, bd = mi, D[x][j]
			}
		}
		lab[j] = b
	}
	k := len(med)
	var s float64
	for i := 0; i < n; i++ {
		sum := make([]float64, k)
		cnt := make([]int, k)
		for j := 0; j < n; j++ {
			if j != i {
				sum[lab[j]] += D[i][j]
				cnt[lab[j]]++
			}
		}
		if cnt[lab[i]] == 0 {
			continue
		}
		a := sum[lab[i]] / float64(cnt[lab[i]])
		b := math.Inf(1)
		for c := 0; c < k; c++ {
			if c != lab[i] && cnt[c] > 0 {
				b = math.Min(b, sum[c]/float64(cnt[c]))
			}
		}
		if m := math.Max(a, b); m > 0 && !math.IsInf(b, 1) {
			s += (b - a) / m
		}
	}
	return s / float64(n)
}

// peakHour is the circular mean hour of a daily shape (cos, sin) and its
// strength (0 flat .. 1 all in one hour).
func peakHour(c, s float64) (float64, float64) {
	h := math.Atan2(s, c) / (2 * math.Pi) * 24
	if h < 0 {
		h += 24
	}
	return h, math.Hypot(c, s)
}

func typical(d Desc) Typical {
	t := Typical{WritePct: math.Round(100 * nz(d[DWFrac])), ReadKB: kb(d[DRSz]), WriteKB: kb(d[DWSz]),
		Burst: round2(math.Exp2(nz(d[DBurst])))}
	h, r := peakHour(nz(d[DC1]), nz(d[DS1]))
	if r < 0.12 {
		t.Busy = "all day"
	} else {
		w := 3.0
		if r > 0.5 {
			w = 2
		} else if r < 0.25 {
			w = 8
		}
		t.Busy = hhmm(h-w/2) + "-" + hhmm(h+w/2)
	}
	return t
}

func nz(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return v
}

func kb(l2 float64) float64 {
	if math.IsNaN(l2) {
		return 0
	}
	v := math.Exp2(l2)
	if v >= 10 {
		return math.Round(v)
	}
	return math.Round(v*10) / 10
}

func hhmm(h float64) string {
	h = math.Mod(h+48, 24)
	x := int(math.Round(h)) % 24
	return fmt.Sprintf("%02d:00", x)
}

// typeName says what a medoid looks like, in plain words.
func typeName(d Desc) string {
	wf := nz(d[DWFrac])
	big := math.Max(nz(d[DRSz]), nz(d[DWSz])) >= 6 // 64 KB
	small := math.Max(nz(d[DRSz]), nz(d[DWSz])) <= 4.1
	h, r := peakHour(nz(d[DC1]), nz(d[DS1]))
	night := r >= 0.25 && (h >= 20 || h < 6)
	morning := r >= 0.25 && h >= 6.5 && h < 10.5
	switch {
	case night && big && wf >= 0.55:
		return "backup target (big writes at night)"
	case night && big:
		return "backup source (big reads at night)"
	case night:
		return "night batch"
	case big && wf < 0.4:
		return "analytics / reporting (large reads)"
	case big:
		return "bulk load / streaming writes"
	case morning && wf < 0.4:
		return "boot or login storm (VDI-like)"
	case wf >= 0.75:
		return "write-heavy (logs, journals)"
	case wf <= 0.2:
		return "read-mostly (file, web)"
	case small && r >= 0.15:
		return "database / OLTP (small mixed I/O, daytime)"
	case small:
		return "steady small I/O"
	}
	return "mixed general-purpose"
}
