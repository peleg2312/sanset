package demo

import (
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// A rate-weighted latency, the shape internal/api/obj.go's wavgQ writes for
// the object pages' Totals row:
//
//	sum(LAT * RATE) / sum(RATE)
//
// (optionally followed by " / 1000", which the fake ignores as it ignores
// every unit division). The fake store answers each side as usual, pairs the
// series with the same labels, and folds them into one line: what
// VictoriaMetrics computes from the same query.

// weightedParts splits a weighted query into its latency and rate queries.
func weightedParts(q string) (lat, rate string, ok bool) {
	q = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(q), "/ 1000"))
	if strings.HasPrefix(q, "(") && strings.HasSuffix(q, ")") {
		q = q[1 : len(q)-1]
	}
	if !strings.HasPrefix(q, "sum(") || !strings.HasSuffix(q, ")") {
		return "", "", false
	}
	i := strings.LastIndex(q, ") / sum(")
	if i < 0 {
		return "", "", false
	}
	rate = q[i+len(") / sum(") : len(q)-1]
	inner := q[len("sum("):i]
	lat, ok = strings.CutSuffix(inner, " * "+rate)
	if !ok || lat == "" || rate == "" {
		return "", "", false
	}
	return lat, rate, true
}

// weighted answers a weighted query: one series, sum(lat*rate)/sum(rate) at each time.
func (m *Metrics) weighted(lat, rate string, start, end float64, step time.Duration) []metrics.Series {
	key := func(l map[string]string) string {
		ks := make([]string, 0, len(l))
		for k, v := range l {
			if k != "instance" {
				ks = append(ks, k+"="+v)
			}
		}
		sort.Strings(ks)
		return strings.Join(ks, ",")
	}
	rs := map[string]map[float64]float64{}
	for _, x := range m.query(rate, start, end, step) {
		by := map[float64]float64{}
		for _, p := range x.Points {
			by[p[0]] = p[1]
		}
		rs[key(x.Labels)] = by
	}
	num, den := map[float64]float64{}, map[float64]float64{}
	for _, x := range m.query(lat, start, end, step) {
		r := rs[key(x.Labels)]
		if r == nil {
			continue
		}
		for _, p := range x.Points {
			if w, ok := r[p[0]]; ok && w > 0 {
				num[p[0]] += p[1] * w
				den[p[0]] += w
			}
		}
	}
	if len(den) == 0 {
		return []metrics.Series{}
	}
	s := metrics.Series{Labels: map[string]string{}}
	for t, d := range den {
		s.Points = append(s.Points, [2]float64{t, num[t] / d})
	}
	sort.Slice(s.Points, func(i, j int) bool { return s.Points[i][0] < s.Points[j][0] })
	return []metrics.Series{s}
}
