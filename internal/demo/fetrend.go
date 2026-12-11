package demo

import "math"

// feGrowth: a few PowerMax front-end directors have been getting busier for
// the last 90 days, so the performance headroom page (docs/headroom.md) has
// trends to show. The number now is unchanged (the past was lower), so
// nothing that reads the present (diagnosis, checks, what-if) moves; the
// stored normal (t < 0) is untouched too.
func (m *Metrics) feGrowth(array, dir string, t float64) float64 {
	if t < 0 || frac(array+dir+"grow") >= 0.12 {
		return 0
	}
	ago := math.Min(90, math.Max(0, (m.now()-t)/86400))
	rate := 0.15 + 0.25*frac(dir+array+"rate") // % busy a day
	return -rate * ago
}
