package metrics

// A short-lived answer cache for range queries, for the API's object pages
// (internal/api/obj.go): a page asks dozens of queries, a reload or a tab
// switch asks them all again, and pages that sit side by side (an array and
// its pools, a node and its aggregates) ask some of the same ones. Identical
// queries in flight at once are asked once (singleflight).
//
// The key is the query with its window aligned to the step, as
// VictoriaMetrics aligns it itself before answering (start rounded down,
// end rounded up to a step multiple, for 50 points or more; its rollup
// result cache relies on it): two asks within one step get the same answer
// from VictoriaMetrics anyway, so this cache hands out nothing it would not
// have. Shorter windows (instant reads) are keyed by their exact time.
//
// Only callers that opt in use it (WithQueryCache on the context). Errors
// are never kept. Answers are copied out, so a caller may change its copy.

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// QueryCache keeps answers for RecentTTL (a window that ends within the last
// hour: the numbers move) or PastTTL (a window that ended over an hour ago,
// such as the 7 days a normal is the median of).
type QueryCache struct {
	RecentTTL time.Duration // 0: 30 s
	PastTTL   time.Duration // 0: 5 minutes
	// MaxPoints bounds the points kept in all (0: 6M, about 100 MB of
	// samples); an answer over a quarter of it is shared in flight only.
	MaxPoints int

	mu     sync.Mutex
	m      map[string]*qcEntry
	points int
}

type qcEntry struct {
	done   chan struct{}
	ser    []Series
	err    error
	exp    time.Time
	points int
	kept   bool
}

type qcKey struct{}

// WithQueryCache makes the range queries asked with the returned context
// go through c.
func WithQueryCache(ctx context.Context, c *QueryCache) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, qcKey{}, c)
}

func queryCacheOf(ctx context.Context) *QueryCache {
	c, _ := ctx.Value(qcKey{}).(*QueryCache)
	return c
}

// minAlignPoints is VictoriaMetrics' minTimeseriesPointsForTimeRounding:
// windows with fewer points are answered at the times asked.
const minAlignPoints = 50

// qcWindow is the window VictoriaMetrics answers for start..end at step.
func qcWindow(start, end time.Time, step time.Duration) (int64, int64) {
	s, e, st := start.UnixMilli(), end.UnixMilli(), step.Milliseconds()
	if st <= 0 || (e-s)/st+1 < minAlignPoints {
		return s, e
	}
	s -= s % st
	if a := e % st; a > 0 {
		e += st - a
	}
	return s, e
}

func (c *QueryCache) ttl(end time.Time) time.Duration {
	if time.Since(end) > time.Hour {
		return orDur(c.PastTTL, 5*time.Minute)
	}
	return orDur(c.RecentTTL, 30*time.Second)
}

func orDur(a, b time.Duration) time.Duration {
	if a > 0 {
		return a
	}
	return b
}

// get answers from the cache, or runs load once for everyone asking the same.
func (c *QueryCache) get(ctx context.Context, owner *VMClient, q string, start, end time.Time, step time.Duration, load func() ([]Series, error)) ([]Series, error) {
	s, e := qcWindow(start, end, step)
	key := fmt.Sprintf("%p", owner) + "|" + strconv.FormatInt(s, 36) + "|" + strconv.FormatInt(e, 36) + "|" +
		strconv.FormatInt(step.Milliseconds(), 36) + "|" + q
	now := time.Now()
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]*qcEntry{}
	}
	if en, ok := c.m[key]; ok {
		select {
		case <-en.done:
			if now.Before(en.exp) && en.err == nil {
				c.mu.Unlock()
				return copySeries(en.ser), nil
			}
			c.dropLocked(key, en)
		default:
			c.mu.Unlock()
			select { // one load runs for everyone asking the same
			case <-en.done:
				if en.err != nil { // the asker's own error (its page closed): ask again
					return load()
				}
				return copySeries(en.ser), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	en := &qcEntry{done: make(chan struct{})}
	c.m[key] = en
	c.mu.Unlock()

	var ser []Series
	var err error
	func() {
		// A panicking load must still release the askers waiting on it and
		// drop its key; the panic goes on to the caller.
		ok := false
		defer func() {
			if !ok {
				err = fmt.Errorf("metrics: query load panicked")
				c.mu.Lock()
				en.err = err
				close(en.done)
				c.dropLocked(key, en)
				c.mu.Unlock()
			}
		}()
		ser, err = load()
		ok = true
	}()
	n := 0
	for _, x := range ser {
		n += len(x.Points) + 1
	}
	max := c.MaxPoints
	if max <= 0 {
		max = 6 << 20
	}
	c.mu.Lock()
	en.ser, en.err, en.points = ser, err, n
	en.exp = time.Now().Add(c.ttl(end))
	close(en.done)
	if err != nil || n > max/4 {
		c.dropLocked(key, en) // waiting askers have it; nothing is kept
	} else {
		en.kept = true
		c.points += n
		c.evictLocked(max)
	}
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return copySeries(ser), nil
}

func (c *QueryCache) dropLocked(key string, en *qcEntry) {
	if c.m[key] == en {
		delete(c.m, key)
	}
	if en.kept {
		c.points -= en.points
		en.kept = false
	}
}

// evictLocked drops expired answers, then the ones nearest expiry, until
// the points kept fit in max.
func (c *QueryCache) evictLocked(max int) {
	now := time.Now()
	for k, en := range c.m {
		if en.kept && now.After(en.exp) {
			c.dropLocked(k, en)
		}
	}
	for c.points > max {
		var ok string
		var first *qcEntry
		for k, en := range c.m {
			if en.kept && (first == nil || en.exp.Before(first.exp)) {
				ok, first = k, en
			}
		}
		if first == nil {
			return
		}
		c.dropLocked(ok, first)
	}
}

// copySeries is a copy of ser a caller may change (labels and points).
func copySeries(ser []Series) []Series {
	if ser == nil {
		return nil
	}
	out := make([]Series, len(ser))
	for i, x := range ser {
		l := make(map[string]string, len(x.Labels))
		for k, v := range x.Labels {
			l[k] = v
		}
		out[i] = Series{Labels: l, Points: append([][2]float64(nil), x.Points...)}
	}
	return out
}

type partsKey struct{}

// WithPartsParallel lets a query cut into parts (splitQuery) send up to n
// parts at once instead of one after another: for a page a person waits
// on. The per-process query slots (MaxConcurrent) still bound them.
func WithPartsParallel(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, partsKey{}, n)
}

func partsParallelOf(ctx context.Context) int {
	n, _ := ctx.Value(partsKey{}).(int)
	return n
}

// queryParts sends the parts of one query, n at a time, and joins their
// answers in the parts' order (the same answer as one after another).
func (c *VMClient) queryParts(ctx context.Context, parts []string, n int, start, end time.Time, step time.Duration) ([]Series, error) {
	res := make([][]Series, len(parts))
	errs := make([]error, len(parts))
	sem := make(chan struct{}, n)
	var wg sync.WaitGroup
	for i, p := range parts {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			res[i], errs[i] = c.queryRange(ctx, p, start, end, step)
		}()
	}
	wg.Wait()
	var out []Series
	for i := range parts {
		if errs[i] != nil {
			return nil, errs[i]
		}
		out = append(out, res[i]...)
	}
	return out, nil
}

// Reset drops every kept answer (answers in flight still reach their askers).
func (c *QueryCache) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, en := range c.m {
		select {
		case <-en.done:
			c.dropLocked(k, en)
		default:
		}
	}
}
