package metrics

import (
	"sync"
	"time"
)

// LastValues keeps the newest sample of every series (no-gap rule 1).
//
// Re-emitting resends that sample with its ORIGINAL source timestamp.
// VictoriaMetrics stores one value per series and timestamp, so a resend
// costs nothing when the first write arrived, and fills the hole when it did
// not. It never invents a value at a time the source did not report.
//
// State series (inventory, capacity) are different: they are true until
// changed, so they are re-emitted at the current interval boundary to keep
// them continuous in Grafana.
type LastValues struct {
	mu     sync.Mutex
	series map[string]entry
	maxAge time.Duration
}

type entry struct {
	s     Sample
	state bool
}

// NewLastValues drops series not updated for maxAge (deleted objects).
func NewLastValues(maxAge time.Duration) *LastValues {
	return &LastValues{series: map[string]entry{}, maxAge: maxAge}
}

// Observe records samples. state marks inventory/capacity series.
func (lv *LastValues) Observe(samples []Sample, state bool) {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	for _, s := range samples {
		k := s.Key()
		if old, ok := lv.series[k]; ok && old.s.Time.After(s.Time) {
			continue // keep the newest (refills arrive out of order)
		}
		lv.series[k] = entry{s: s, state: state}
	}
}

// Reemit returns what to resend at now, and forgets series older than maxAge.
func (lv *LastValues) Reemit(now time.Time, interval time.Duration) []Sample {
	boundary := now.Truncate(interval)
	lv.mu.Lock()
	defer lv.mu.Unlock()
	out := make([]Sample, 0, len(lv.series))
	for k, e := range lv.series {
		if now.Sub(e.s.Time) > lv.maxAge {
			delete(lv.series, k)
			continue
		}
		s := e.s
		if e.state {
			s.Time = boundary
		}
		out = append(out, s)
	}
	return out
}

// Len is the number of live series.
func (lv *LastValues) Len() int {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return len(lv.series)
}
