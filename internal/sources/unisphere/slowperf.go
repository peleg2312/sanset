package unisphere

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Slow performance reads (site bug 2026-12-09: "pmax partials every cycle
// on a performance read: StorageGroup performance categories context
// deadline exceeded"). A big array's StorageGroup answer grows with the
// window (groups x metrics x up to 288 intervals). Once one read ran out
// of time, its window did not move, the next cycle asked a larger window
// that ran out of time again: partial every cycle, forever. And every
// call shared the one cycle context, so that one read also starved the
// arrays and categories after it.
//
// Now each call has its own time (perfCtx), and a key whose read ran out
// of time asks a smaller window: at most 1 hour for a day, and only the
// newest interval after a 1-hour (or smaller) read ran out of time, until
// slowGoodToGrow good reads in a row. The newest-only answer moves the
// key's window forward: the gap is accepted (the gap checker reports it)
// rather than asked again and again.

// slowKey is an array/category whose read ran out of time.
type slowKey struct {
	at     time.Time // last time out
	newest bool      // ask the newest interval only
	kpi    bool      // ask the KPI metrics only: the newest interval with every metric timed out (perf3.go)
	good   int       // good reads since the last time out
	// callTO is the time one call of this key gets (learned: doubled after
	// each time out, up to maxCallTimeout and what the cycle has left).
	callTO time.Duration
	// parts > 1: the key's ids are read in that many batches, as many per
	// cycle as fit, continuing where the last cycle stopped (next).
	parts, next int
}

// maxCallTimeout is the most one performance call may wait: a slow array's
// performance database can take minutes for a whole category.
const maxCallTimeout = 120 * time.Second

// maxParts bounds the split of one key's ids.
const maxParts = 16

// slowFor is how long a time out keeps the key's window at 1 hour at most.
const slowFor = 24 * time.Hour

// slowGoodToGrow good newest-only reads in a row allow 1 hour again.
const slowGoodToGrow = 3

// window picks time_range (hours) to cover the gap since the last stored
// interval. Unisphere accepts 1, 2, 4, 8, 12 or 24. Without a gap, no filter
// returns just the latest interval. A key that ran out of time asks less
// (slowKey).
func (col *Collector) window(key string, now time.Time) []string {
	last, ok := col.lastEnd[key]
	// Measure on the source's clock: a Unisphere 10 minutes behind ours is
	// not a gap and must not ask for an hour every cycle.
	// No filter returns only the newest interval, so it is enough only when
	// at most one interval closed since the last stored one. Two (one cycle
	// skipped by the breaker, or Unisphere closed an interval late and the
	// last cycle got nothing new) need a time_range, or the older one is
	// lost until the gap checker asks for a whole hour again.
	srcNow := now.Add(-col.sourceDelay())
	if iv := col.c.src.Interval.Duration; !ok || srcNow.Sub(last) <= iv+iv/2 {
		return nil
	}
	gap := srcNow.Sub(last)
	hours := 24
	for _, h := range []int{1, 2, 4, 8, 12, 24} {
		if time.Duration(h)*time.Hour >= gap || h >= col.maxHours {
			hours = h
			break
		}
	}
	if s := col.slow[key]; s != nil {
		switch {
		case now.Sub(s.at) >= slowFor:
			delete(col.slow, key)
		case s.newest:
			return nil
		default:
			hours = 1
		}
	}
	return []string{"time_range eq " + strconv.Itoa(hours)}
}

// windowHours is the time_range of filters, 0 for the newest interval only.
func windowHours(filters []string) int {
	for _, f := range filters {
		if v, ok := strings.CutPrefix(f, "time_range eq "); ok {
			h, _ := strconv.Atoi(v)
			return h
		}
	}
	return 0
}

// perfCtx gives one performance call its own time: a third of what the
// cycle has left, at least minCallTimeout (or all that is left), so one
// slow answer cannot starve the arrays and categories after it.
func perfCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return perfCtxFor(ctx, 0)
}

// perfCtxFor is perfCtx for a key that learned it needs `learned` per call.
// Never more than the cycle has left (the cycle deadline is 60% of the
// interval, so cycles never overlap).
func perfCtxFor(ctx context.Context, learned time.Duration) (context.Context, context.CancelFunc) {
	dl, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	left := time.Until(dl)
	return context.WithTimeout(ctx, min(max(left/3, minCallTimeout, learned), left))
}

// keyCtx is the time one key may use in a cycle (a third of what is left,
// at least one call's time) when its ids are read in several calls.
func keyCtx(ctx context.Context, learned time.Duration) (context.Context, context.CancelFunc) {
	return perfCtxFor(ctx, learned)
}

// splitIDs cuts ids into n near-equal batches.
func splitIDs(ids []string, n int) [][]string {
	n = max(1, min(n, len(ids)))
	size := (len(ids) + n - 1) / n
	return chunk(ids, size)
}

// readSplit reads a key's ids in s.parts batches (id filter, as refetch),
// resuming at s.next, until the key's time is used. Batches not reached are
// read next cycle (last values stay: rule 1). A batch that times out
// doubles the parts (bounded); every batch timing out at maxParts is an error.
func (col *Collector) readSplit(ctx context.Context, a, cat string, s *slowKey, ids []string, filters []string, kpi bool) (CategoryMetrics, string, error) {
	var out CategoryMetrics
	kctx, kcancel := keyCtx(ctx, s.callTO)
	defer kcancel()
	batches := splitIDs(ids, s.parts)
	done := 0
	var last time.Duration // the longest batch so far: the next one starts only if it fits
	for done < len(batches) {
		if kctx.Err() != nil || ctx.Err() != nil {
			break
		}
		if dl, ok := kctx.Deadline(); ok && done > 0 && time.Until(dl) < last*6/5 {
			break
		}
		t0 := time.Now()
		i := (s.next + done) % len(batches)
		cctx, cancel := context.WithTimeout(kctx, max(s.callTO, minCallTimeout)) // the key's time binds
		m, err := col.c.categoryAsk(cctx, a, cat, append(append([]string{}, filters...), "id in ("+strings.Join(batches[i], ";")+")"), keepDecode(cat), kpi)
		to := isTimeout(cctx, err)
		cancel()
		if err != nil && !to {
			return out, "", err
		}
		if to {
			// Only the first batch of a round says the batches are too big:
			// a later one may just have run into the end of the key's time.
			if done == 0 && ctx.Err() == nil {
				if s.parts < maxParts {
					s.parts = min(s.parts*2, maxParts) // smaller batches from the next cycle
				} else {
					return out, fmt.Sprintf("array %s %s: even %d storage groups per call timed out; last values kept", a, cat, len(batches[i])), err
				}
			}
			break
		}
		last = max(last, time.Since(t0))
		out.keep = m.keep
		out.MetricInstances = append(out.MetricInstances, m.MetricInstances...)
		done++
	}
	if done == 0 {
		// Not even one batch answered in this cycle's time for this key: it
		// keeps its place and is asked first next cycle.
		return out, "", nil
	}
	s.next = (s.next + done) % len(batches)
	return out, "", nil
}

// perfRead asks one array/category with its own time. A read that ran out
// of time shrinks the key's next window; msg is then the plain line for
// the Sources page and the logs, e.g. "array X StorageGroup: read timed
// out with a 4-hour window; asking a 1-hour window next cycle".
func (col *Collector) perfRead(ctx context.Context, now time.Time, a, cat, key string, filters []string) (m CategoryMetrics, msg string, err error) {
	if err := ctx.Err(); err != nil {
		return m, "", err // the cycle's time is up: not this key's fault, its window stays
	}
	var learned time.Duration
	if s := col.slow[key]; s != nil {
		learned = s.callTO
		if s.parts > 1 && cat == "StorageGroup" && len(col.sgIDs[a]) > 0 && now.Sub(s.at) < slowFor {
			m, msg, err = col.readSplit(ctx, a, cat, s, col.sgIDs[a], filters, s.kpi)
			col.stepNotes = append(col.stepNotes, fmt.Sprintf("slow array %s: %s performance read in smaller steps (%d groups per call, %d calls per round)", a, cat, (len(col.sgIDs[a])+s.parts-1)/s.parts, s.parts))
			if err == nil {
				s.at = now // the array is still slow: learned for another day
			}
			return m, msg, err
		}
	}
	cctx, cancel := perfCtxFor(ctx, learned)
	defer cancel()
	t0 := time.Now()
	kpi := col.slow[key] != nil && col.slow[key].kpi
	var left time.Duration
	if dl, ok := ctx.Deadline(); ok {
		left = time.Until(dl)
	}
	m, err = col.c.categoryAsk(cctx, a, cat, filters, keepDecode(cat), kpi)
	if err == nil {
		if s := col.slow[key]; s != nil {
			s.good++
			if s.newest && s.good >= slowGoodToGrow {
				s.newest, s.good = false, 0
			}
		}
		return m, "", nil
	}
	if !isTimeout(cctx, err) {
		return m, "", err
	}
	s := col.slow[key]
	if s == nil {
		if col.slow == nil {
			col.slow = map[string]*slowKey{}
		}
		s = &slowKey{}
		col.slow[key] = s
	}
	used := time.Since(t0)
	// Next call may wait longer (doubling, to maxCallTimeout and 3/4 of what the
	// cycle has left; only once the window is the newest interval); when it cannot, the smallest read is split by ids.
	grow := min(used*2, maxCallTimeout)
	canGrow := windowHours(filters) == 0 && grow > s.callTO && grow <= left*3/4 // after the window is as small as it gets, and never more than 3/4 of the cycle for one call
	if canGrow {
		s.callTO = grow
	}
	h := windowHours(filters)
	asked := fmt.Sprintf("a %d-hour window", h)
	if h == 0 {
		asked = "only the newest interval"
	}
	next := "a 1-hour window at most"
	if h <= 1 {
		next = "only the newest interval (the gap is reported, not refilled)"
	}
	if h == 0 {
		// The smallest window with every metric (metric_type=All, 134 per
		// storage group) still timed out: ask the KPI metrics only (26).
		if !s.kpi {
			s.kpi = true
			next = "only the newest interval with the KPI metrics only (no allocated capacity) for a day"
		} else {
			next = "the same (the smallest read SANset can ask: Unisphere is too slow for this array; check its performance database and load)"
		}
	}
	if h <= 1 {
		s.newest = true
	}
	if kpi {
		asked += " (KPI metrics only)"
	}
	s.at, s.good = now, 0
	if h == 0 && kpi && !canGrow && cat == "StorageGroup" && len(col.sgIDs[a]) > 1 {
		// Even the KPI metrics of the newest interval do not fit the longest
		// call this cycle allows: read the groups in smaller batches, a few
		// per cycle in turn (last values stay for the others, rule 1).
		s.parts = 2
		col.stepNotes = append(col.stepNotes, fmt.Sprintf("slow array %s: %s performance read in smaller steps (after a %s time out)", a, cat, used.Round(time.Second)))
		return CategoryMetrics{}, "", nil
	}
	msg = fmt.Sprintf("array %s %s: read timed out after %s with %s; asking %s next cycle", a, cat, time.Since(t0).Round(time.Second), asked, next)
	return m, msg, err
}

// slowNote is the probe line for a newest-interval read that took long: a
// refill asks up to 288 intervals, so a slow newest answer means refills
// will run out of time. "" when the read was quick.
func slowNote(a, cat string, took, deadline time.Duration) string {
	hour := took * 12 // a 1-hour window: 12 intervals
	if hour <= deadline/3 {
		return ""
	}
	return fmt.Sprintf("array %s %s: the newest interval took %s; a 1-hour refill (12 intervals) would take about %s, more than one call may use in a %s cycle: after a timed-out read the collector asks 1 hour at most, then only the newest interval (gaps are reported, not refilled)",
		a, cat, took.Round(100*time.Millisecond), hour.Round(time.Second), deadline.Round(time.Second))
}
