package api

// "Usual at this hour": a rise found by riseOf is compared with the same
// hours on earlier days (yesterday, 2 and 3 days ago, a week ago), so a
// backup that goes up at this time every day reads "usual at this hour" and
// only a rise beyond what those days did is flagged. The offsets are written
// in seconds ("offset 86400s"): the same PromQL as "1d" for VictoriaMetrics.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// usualDays: the earlier days read for "usual at this hour".
var usualDays = []int{1, 2, 3, 7}

// usualOff is the placeholder an expression carries right after its range
// selector ("m{..}[300s]@OFF@"); usualAt fills it with each offset.
const usualOff = "@OFF@"

// UsualBand is the range the same hours took on earlier days.
type UsualBand struct {
	Lo, Hi [][2]float64 // per step: the lowest and highest of the days
}

// usualAt reads exprs (each one series, with usualOff after its range) on
// each earlier day, combines exprs per step (sum, or max with useMax) times
// scale, and returns the band. nil when no earlier day has numbers.
func (s *Server) usualAt(ctx context.Context, exprs []string, useMax bool, scale float64, start, end time.Time, step time.Duration) *UsualBand {
	days := make([]map[float64]float64, len(usualDays))
	fns := make([]func(), len(usualDays))
	for i, d := range usualDays {
		fns[i] = func() {
			m := map[float64]float64{}
			for _, e := range exprs {
				q := strings.ReplaceAll(e, usualOff, fmt.Sprintf(" offset %ds", d*86400))
				ser, err := s.Metrics.QueryRange(ctx, q, start, end, step)
				if err != nil || len(ser) == 0 {
					continue
				}
				for _, p := range ser[0].Points {
					v := p[1] * scale
					if useMax {
						m[p[0]] = max(m[p[0]], v)
					} else {
						m[p[0]] += v
					}
				}
			}
			if len(m) > 0 {
				days[i] = m
			}
		}
	}
	parallel(fns...)
	ts := map[float64]bool{}
	for _, m := range days {
		for t := range m {
			ts[t] = true
		}
	}
	if len(ts) == 0 {
		return nil
	}
	keys := make([]float64, 0, len(ts))
	for t := range ts {
		keys = append(keys, t)
	}
	slices.Sort(keys)
	b := &UsualBand{}
	for _, t := range keys {
		lo, hi, n := 0.0, 0.0, 0
		for _, m := range days {
			v, ok := m[t]
			if !ok {
				continue
			}
			if n == 0 || v < lo {
				lo = v
			}
			hi = max(hi, v)
			n++
		}
		if n > 0 {
			b.Lo = append(b.Lo, [2]float64{t, round2(lo)})
			b.Hi = append(b.Hi, [2]float64{t, round2(hi)})
		}
	}
	return b
}

// usualNow: the band's high over the last points at or after since (the
// hours the rise covers), the "usual at this hour" to compare with.
func (b *UsualBand) usualNow(since int64) (hi float64, ok bool) {
	if b == nil {
		return 0, false
	}
	for _, p := range b.Hi {
		if int64(p[0]) >= since {
			hi, ok = max(hi, p[1]), true
		}
	}
	return hi, ok
}

// judgeUsual sets c.Usual and c.IsUsual: a rise that stays within what the
// same hours did on earlier days (25% and half the floor of slack) is usual.
func judgeUsual(c *LoadChange, b *UsualBand, floor float64) {
	hi, ok := b.usualNow(c.Since)
	if !ok {
		return
	}
	c.Usual = &hi
	c.IsUsual = c.Now <= max(hi*1.25, hi+floor/2)
}
