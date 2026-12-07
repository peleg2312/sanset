package metrics

import (
	"hash/maphash"
	"strings"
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
//
// At ~1M series the store is keyed by a 64-bit hash of the series and keeps
// only the series text, value and time: no label slices, no time.Location
// pointers, and no new key string for a series it already holds. Two
// different series sharing a hash (odds ~1e-7 at 1M series) would keep one
// slot; the other is still written on its own cycle.
type LastValues struct {
	mu      sync.Mutex
	seed    maphash.Seed
	index   map[uint64]int32 // series hash -> position in entries: one map lookup per sample
	entries []entry
	maxAge  time.Duration
}

type entry struct {
	key   uint64 // series hash
	text  string // series text: name{labels}
	value float64
	ms    int64 // source time, Unix milliseconds
	state bool
}

// NewLastValues drops series not updated for maxAge (deleted objects).
func NewLastValues(maxAge time.Duration) *LastValues {
	return &LastValues{seed: maphash.MakeSeed(), index: map[uint64]int32{}, maxAge: maxAge}
}

// appendSeries appends the series text (what Key returns) to buf.
func appendSeries(buf []byte, s *Sample) []byte {
	if s.series != "" {
		return append(buf, s.series...)
	}
	buf = append(buf, s.Name...)
	if len(s.Labels) == 0 {
		return buf
	}
	buf = append(buf, '{')
	for i, l := range s.Labels {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, l.Name...)
		buf = append(buf, `="`...)
		buf = append(buf, escape(l.Value)...)
		buf = append(buf, '"')
	}
	return append(buf, '}')
}

// Observe records samples. state marks inventory/capacity series.
func (lv *LastValues) Observe(samples []Sample, state bool) {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	var buf []byte
	for i := range samples {
		s := &samples[i]
		ms := s.Time.UnixMilli()
		buf = appendSeries(buf[:0], s)
		k := maphash.Bytes(lv.seed, buf)
		if i, ok := lv.index[k]; ok {
			e := &lv.entries[i]
			if e.ms > ms {
				continue // keep the newest (refills arrive out of order)
			}
			e.value, e.ms, e.state = s.Value, ms, state
			continue
		}
		lv.index[k] = int32(len(lv.entries))
		lv.entries = append(lv.entries, entry{key: k, text: string(buf), value: s.Value, ms: ms, state: state})
	}
}

// Reemit returns what to resend at now, and forgets series older than maxAge.
// The samples carry their series text, not their Labels.
func (lv *LastValues) Reemit(now time.Time, interval time.Duration) []Sample {
	boundary := now.Truncate(interval)
	oldest := now.Add(-lv.maxAge).UnixMilli()
	lv.mu.Lock()
	defer lv.mu.Unlock()
	// Drop stale series first: swap the last entry into the hole.
	for i := len(lv.entries) - 1; i >= 0; i-- {
		if lv.entries[i].ms >= oldest {
			continue
		}
		delete(lv.index, lv.entries[i].key)
		last := len(lv.entries) - 1
		if i != last {
			lv.entries[i] = lv.entries[last]
			lv.index[lv.entries[i].key] = int32(i)
		}
		lv.entries[last] = entry{}
		lv.entries = lv.entries[:last]
	}
	out := make([]Sample, len(lv.entries))
	for i := range lv.entries {
		e := &lv.entries[i]
		t := time.UnixMilli(e.ms)
		if e.state {
			t = boundary
		}
		name := e.text
		if j := strings.IndexByte(name, '{'); j >= 0 {
			name = name[:j]
		}
		out[i] = Sample{Name: name, Value: e.value, Time: t, series: e.text}
	}
	return out
}

// Len is the number of live series.
func (lv *LastValues) Len() int {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return len(lv.entries)
}
