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
}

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
	dl, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	left := time.Until(dl)
	return context.WithTimeout(ctx, min(max(left/3, minCallTimeout), left))
}

// perfRead asks one array/category with its own time. A read that ran out
// of time shrinks the key's next window; msg is then the plain line for
// the Sources page and the logs, e.g. "array X StorageGroup: read timed
// out with a 4-hour window; asking a 1-hour window next cycle".
func (col *Collector) perfRead(ctx context.Context, now time.Time, a, cat, key string, filters []string) (m CategoryMetrics, msg string, err error) {
	if err := ctx.Err(); err != nil {
		return m, "", err // the cycle's time is up: not this key's fault, its window stays
	}
	cctx, cancel := perfCtx(ctx)
	defer cancel()
	t0 := time.Now()
	kpi := col.slow[key] != nil && col.slow[key].kpi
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
