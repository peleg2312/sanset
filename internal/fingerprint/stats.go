package fingerprint

import (
	"math"
	"sort"
)

// madScale makes the median absolute deviation estimate a normal sigma.
const madScale = 1.4826

// varMedian[m] is Var(median of m normal draws) / sigma^2 (m = 1..5):
// 1, 1/2, 0.449, 0.343, 0.287. Used to widen a spread when "now" is compared
// with a median of a few past weeks, and to undo the narrowing when the
// spread itself is measured against leave-one-out medians.
var varMedian = []float64{0, 1, 0.5, 0.4487, 0.3433, 0.2868}

func vMed(m int) float64 {
	if m <= 0 {
		return 1
	}
	if m >= len(varMedian) {
		return math.Pi / (2 * float64(m))
	}
	return varMedian[m]
}

// median of the non-NaN values (NaN when none). Sorts a copy.
func median(xs []float64) float64 {
	if len(xs) <= 8 {
		var a [8]float64
		n := 0
		for _, x := range xs {
			if !math.IsNaN(x) {
				j := n
				for j > 0 && a[j-1] > x {
					a[j] = a[j-1]
					j--
				}
				a[j] = x
				n++
			}
		}
		switch {
		case n == 0:
			return math.NaN()
		case n%2 == 1:
			return a[n/2]
		}
		return (a[n/2-1] + a[n/2]) / 2
	}
	v := clean(xs)
	if len(v) == 0 {
		return math.NaN()
	}
	sort.Float64s(v)
	n := len(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}

func clean(xs []float64) []float64 {
	v := make([]float64, 0, len(xs))
	for _, x := range xs {
		if !math.IsNaN(x) {
			v = append(v, x)
		}
	}
	return v
}

// mad is the scaled median absolute deviation around c.
func mad(xs []float64, c float64) float64 {
	d := make([]float64, 0, len(xs))
	for _, x := range xs {
		if !math.IsNaN(x) {
			d = append(d, math.Abs(x-c))
		}
	}
	return madScale * median(d)
}

// quantile with linear interpolation (type 7) of the non-NaN values.
func quantile(xs []float64, p float64) float64 {
	v := clean(xs)
	if len(v) == 0 {
		return math.NaN()
	}
	sort.Float64s(v)
	h := p * float64(len(v)-1)
	lo := math.Floor(h)
	if int(lo)+1 >= len(v) {
		return v[len(v)-1]
	}
	return v[int(lo)] + (h-lo)*(v[int(lo)+1]-v[int(lo)])
}

// ledoitWolf is the Ledoit-Wolf (2004) shrinkage covariance of the rows of
// x (n x p, no NaN): (1-d) S + d mu I with mu = tr(S)/p and the optimal d
// = min(1, b^2/d^2), where d^2 = ||S - mu I||^2 / p and b^2 is the average
// squared distance of each row's outer product from S. Returns the matrix
// and the shrinkage weight.
func ledoitWolf(x [][]float64) ([][]float64, float64) {
	n := len(x)
	p := len(x[0])
	mean := make([]float64, p)
	for _, r := range x {
		for j, v := range r {
			mean[j] += v / float64(n)
		}
	}
	xc := make([][]float64, n)
	for i, r := range x {
		xc[i] = make([]float64, p)
		for j := range r {
			xc[i][j] = r[j] - mean[j]
		}
	}
	S := make([][]float64, p)
	for a := range S {
		S[a] = make([]float64, p)
		for b := range S[a] {
			s := 0.0
			for _, r := range xc {
				s += r[a] * r[b]
			}
			S[a][b] = s / float64(n)
		}
	}
	mu := 0.0
	for a := range S {
		mu += S[a][a] / float64(p)
	}
	d2 := 0.0
	for a := range S {
		for b := range S[a] {
			e := S[a][b]
			if a == b {
				e -= mu
			}
			d2 += e * e
		}
	}
	d2 /= float64(p)
	b2 := 0.0
	for _, r := range xc {
		s := 0.0
		for a := 0; a < p; a++ {
			for b := 0; b < p; b++ {
				e := r[a]*r[b] - S[a][b]
				s += e * e
			}
		}
		b2 += s / float64(p)
	}
	b2 /= float64(n) * float64(n)
	delta := 1.0
	if d2 > 0 {
		delta = math.Min(1, b2/d2)
	}
	out := make([][]float64, p)
	for a := range out {
		out[a] = make([]float64, p)
		for b := range out[a] {
			out[a][b] = (1 - delta) * S[a][b]
		}
		out[a][a] += delta * mu
	}
	return out, delta
}

// cholesky returns lower-triangular L with A = L L^T, adding a small ridge
// when A is not positive definite.
func cholesky(A [][]float64) [][]float64 {
	p := len(A)
	ridge := 0.0
	for try := 0; try < 6; try++ {
		L := make([][]float64, p)
		ok := true
		for i := 0; i < p && ok; i++ {
			L[i] = make([]float64, p)
			for j := 0; j <= i; j++ {
				s := A[i][j]
				if i == j {
					s += ridge
				}
				for k := 0; k < j; k++ {
					s -= L[i][k] * L[j][k]
				}
				if i == j {
					if s <= 1e-12 {
						ok = false
						break
					}
					L[i][i] = math.Sqrt(s)
				} else {
					L[i][j] = s / L[j][j]
				}
			}
		}
		if ok {
			return L
		}
		if ridge == 0 {
			ridge = 1e-6
		}
		ridge *= 100
	}
	return nil
}

// solveChol solves L L^T x = b.
func solveChol(L [][]float64, b []float64) []float64 {
	p := len(b)
	y := make([]float64, p)
	for i := 0; i < p; i++ {
		s := b[i]
		for k := 0; k < i; k++ {
			s -= L[i][k] * y[k]
		}
		y[i] = s / L[i][i]
	}
	x := make([]float64, p)
	for i := p - 1; i >= 0; i-- {
		s := y[i]
		for k := i + 1; k < p; k++ {
			s -= L[k][i] * x[k]
		}
		x[i] = s / L[i][i]
	}
	return x
}

// whZ maps a chi-square value with p degrees of freedom to a standard
// normal score (Wilson-Hilferty), so one threshold fits objects with
// different numbers of features.
func whZ(d2 float64, p int) float64 {
	if p <= 0 || d2 <= 0 {
		return -9
	}
	k := float64(p)
	c := 2 / (9 * k)
	return (math.Cbrt(d2/k) - (1 - c)) / math.Sqrt(c)
}

// chi2Q is the p-quantile approximation of chi-square(k) by Wilson-Hilferty.
func chi2Q(z float64, k int) float64 {
	c := 2 / (9 * float64(k))
	v := 1 - c + z*math.Sqrt(c)
	return float64(k) * v * v * v
}

// SiegmundARL is the in-control average run length (steps until a false
// alarm) of a one-sided CUSUM with reference k and threshold h on N(0,1)
// steps: (exp(2kb) - 2kb - 1) / (2k^2), b = h + 1.166.
func SiegmundARL(k, h float64) float64 {
	b := h + 1.166
	return (math.Exp(2*k*b) - 2*k*b - 1) / (2 * k * k)
}

// HForARL is the threshold h giving in-control ARL arl (bisection).
func HForARL(k, arl float64) float64 {
	lo, hi := 0.0, 50.0
	for i := 0; i < 60; i++ {
		m := (lo + hi) / 2
		if SiegmundARL(k, m) < arl {
			lo = m
		} else {
			hi = m
		}
	}
	return (lo + hi) / 2
}
