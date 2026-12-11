package demo

import (
	"math"
	"regexp"
	"strconv"

	"github.com/peleg2312/sanset/internal/metrics"
)

// The weekly and monthly report's slow hours (internal/api/report_period.go):
//
//	sum by (...) (sum_over_time((avg_over_time(M[1h]) >= bool F)[Nd:1h])) > 0
//
// counts, per series, the hours of the N days before each point whose value
// was at or over F, each hour judged by its value at the hour's end.
var rePeriodHours = regexp.MustCompile(`sum_over_time\(\(avg_over_time\((\w+)\[1h\]\) >= bool ([0-9.]+)\)\[(\d+)d:1h\]\)`)

func (m *Metrics) periodHours(q string, start, end float64, step float64) ([]metrics.Series, bool) {
	mm := rePeriodHours.FindStringSubmatch(q)
	if mm == nil {
		return nil, false
	}
	floor, _ := strconv.ParseFloat(mm[2], 64)
	days, _ := strconv.Atoi(mm[3])
	hours := days * 24
	out := []metrics.Series{}
	for _, g := range m.series(mm[1], q) {
		var pts [][2]float64
		for t := start; t <= end+0.5; t += step {
			n := 0
			for h := 0; h < hours; h++ {
				at := math.Floor(t/3600)*3600 - float64(h)*3600
				if v := g.f(at) * m.decayFactor(mm[1], g.labels, at); v >= floor && !math.IsNaN(v) {
					n++
				}
			}
			if n > 0 {
				pts = append(pts, [2]float64{t, float64(n)})
			}
		}
		if len(pts) > 0 {
			out = append(out, metrics.Series{Labels: g.labels, Points: pts})
		}
	}
	return out, true
}
