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
	// StateTTL is how long a state value is re-emitted after its last real
	// observation (default 15 min, 3 intervals). Past it the series stops,
	// so a dead source's inventory and capacity do not look current.
	// ObserveStateFor overrides it for values observed rarely on purpose.
	StateTTL time.Duration
}

type entry struct {
	key   uint64 // series hash
	text  string // series text: name{labels}
	value float64
	ms    int64 // source time, Unix milliseconds
	state bool
	ttl   uint32 // state only: seconds to re-emit after ms; 0 = StateTTL
}

// MaxClockAhead is how far past this machine's clock a kept sample's time
// may be and still count as the newest. A source whose clock ran ahead (or a
// time read in the wrong zone, later fixed) left a sample in the future;
// "keep the newest" then refused every later real sample of the series, and
// a state series (capacity, inventory) was re-emitted with the frozen value
// until the future time came.
const MaxClockAhead = 10 * time.Minute

// NewLastValues drops series not updated for maxAge (deleted objects).
func NewLastValues(maxAge time.Duration) *LastValues {
	return &LastValues{seed: maphash.MakeSeed(), index: map[uint64]int32{}, maxAge: maxAge, StateTTL: 15 * time.Minute}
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
func (lv *LastValues) Observe(samples []Sample, state bool) { lv.observe(samples, state, 0) }

// ObserveStateFor records state samples re-emitted for ttl after this
// observation, for values written rarely on purpose (a 6-hourly baseline, a
// topology count that changes only on rebuild). ttl is capped by maxAge.
func (lv *LastValues) ObserveStateFor(samples []Sample, ttl time.Duration) {
	lv.observe(samples, true, uint32(max(ttl/time.Second, 1)))
}

func (lv *LastValues) observe(samples []Sample, state bool, ttl uint32) {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	future := time.Now().Add(MaxClockAhead).UnixMilli()
	var buf []byte
	for i := range samples {
		s := &samples[i]
		ms := s.Time.UnixMilli()
		buf = appendSeries(buf[:0], s)
		k := maphash.Bytes(lv.seed, buf)
		if i, ok := lv.index[k]; ok {
			e := &lv.entries[i]
			if e.ms > ms && e.ms <= future {
				continue // keep the newest (refills arrive out of order)
			}
			e.value, e.ms, e.state, e.ttl = s.Value, ms, state, ttl
			continue
		}
		lv.index[k] = int32(len(lv.entries))
		lv.entries = append(lv.entries, entry{key: k, text: string(buf), value: s.Value, ms: ms, state: state, ttl: ttl})
	}
}

// Reemit returns what to resend at now, and forgets series older than maxAge.
// The samples carry their series text, not their Labels.
func (lv *LastValues) Reemit(now time.Time, interval time.Duration) []Sample {
	var out []Sample
	lv.ReemitEach(now, interval, 0, func(s []Sample) error {
		out = append(out, s...)
		return nil
	})
	return out
}

// ReemitEach is Reemit in batches of at most batch samples (0: all at once),
// each handed to send before the next is made: at full scale (~1M series) the
// whole re-emit as one slice was ~100-175 MB of heap at the 5-minute mark,
// when every source's cycle peaks too. The lock is not held while send runs.
// A series dropped (DropInstance) between two batches may move to a place
// already sent and miss this one re-emit; nothing is sent twice in a way that
// matters (the same value and time). It returns the number of samples made.
func (lv *LastValues) ReemitEach(now time.Time, interval time.Duration, batch int, send func([]Sample) error) (int, error) {
	boundary := now.Truncate(interval)
	oldest := now.Add(-lv.maxAge).UnixMilli()
	nowMs := now.UnixMilli()
	defTTL := lv.StateTTL.Milliseconds()
	lv.mu.Lock()
	// Drop stale series first: performance past maxAge, state past its TTL.
	lv.dropLocked(func(e *entry) bool {
		if e.ms < oldest {
			return true
		}
		if !e.state {
			return false
		}
		ttl := defTTL
		if e.ttl > 0 {
			ttl = int64(e.ttl) * 1000
		}
		return ttl > 0 && nowMs-e.ms > ttl
	})
	total := len(lv.entries) // series observed after this point wait for the next re-emit
	lv.mu.Unlock()
	if batch <= 0 {
		batch = max(total, 1)
	}
	done := 0
	for done < total {
		lv.mu.Lock()
		end := min(done+batch, total, len(lv.entries))
		if end <= done {
			lv.mu.Unlock()
			break
		}
		buf := make([]Sample, 0, end-done) // fresh: a sink may keep the slice
		for i := done; i < end; i++ {
			e := &lv.entries[i]
			t := time.UnixMilli(e.ms)
			if e.state {
				t = boundary
			}
			name := e.text
			if j := strings.IndexByte(name, '{'); j >= 0 {
				name = name[:j]
			}
			buf = append(buf, Sample{Name: name, Value: e.value, Time: t, series: e.text})
		}
		lv.mu.Unlock()
		done = end
		if err := send(buf); err != nil {
			return done, err
		}
	}
	return done, nil
}

// dropLocked removes the entries drop matches: swap the last entry into the hole.
func (lv *LastValues) dropLocked(drop func(*entry) bool) int {
	n := 0
	for i := len(lv.entries) - 1; i >= 0; i-- {
		if !drop(&lv.entries[i]) {
			continue
		}
		n++
		delete(lv.index, lv.entries[i].key)
		last := len(lv.entries) - 1
		if i != last {
			lv.entries[i] = lv.entries[last]
			lv.index[lv.entries[i].key] = int32(i)
		}
		lv.entries[last] = entry{}
		lv.entries = lv.entries[:last]
	}
	return n
}

// DropInstance forgets every series of one source (label instance="name"),
// when the source is removed or changed.
func (lv *LastValues) DropInstance(name string) int {
	needle := `instance="` + escape(name) + `"`
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return lv.dropLocked(func(e *entry) bool {
		i := strings.Index(e.text, needle)
		return i > 0 && (e.text[i-1] == '{' || e.text[i-1] == ',')
	})
}

// Reset forgets everything (a new leadership term: values from an older
// term are not this term's observations).
func (lv *LastValues) Reset() {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	clear(lv.index)
	lv.entries = lv.entries[:0]
}

// Len is the number of live series.
func (lv *LastValues) Len() int {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return len(lv.entries)
}
