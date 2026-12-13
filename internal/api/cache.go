package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/topology"
)

// cache keeps answers built from VictoriaMetrics for a minute and makes
// identical concurrent requests share one load (the per-source rule: on-demand
// requests are coalesced and cached). After the minute an answer is still
// served, up to cacheStale old, while one load refreshes it in the
// background, so no request waits on VictoriaMetrics for a key in use.
//
// At most max entries are kept (cacheMax when zero); past that the oldest
// answer goes first, so odd query strings cannot grow the map without end.
type cache[T any] struct {
	max      int // entries kept; 0 means cacheMax
	mu       sync.Mutex
	at       map[string]time.Time
	val      map[string]T
	inflight map[string]*call[T]
	keep     time.Duration // the longest ttl asked for beyond cacheTTL: entries live that much longer
	gen      uint64        // bumped by reset: a load that started before it is not kept
	// thin says an answer was built from an empty metrics window (no array
	// numbers yet: the first minutes after a start, a source not in yet).
	// Such an answer is fresh for cacheThinTTL only and never served stale,
	// so it is rebuilt as soon as the numbers arrive, not minutes later.
	thin   func(T) bool
	isThin map[string]bool
}

type call[T any] struct {
	done    chan struct{}
	val     T
	err     error
	gen     uint64    // the cache's gen when the load started
	started time.Time // when the load started (stuck loads, cacheLoadStuck)
}

// newCall is a load starting now.
func newCall[T any](gen uint64) *call[T] {
	return &call[T]{done: make(chan struct{}), gen: gen, started: time.Now()}
}

// A request never waits on another request's load for ever: after
// cacheWaitMax it gets the last answer if there is one, else an error, and a
// load running longer than cacheLoadStuck no longer counts as in flight (the
// next request starts a new one). Before (v1.1.2 at a site), a load that
// never returned, or two loads waiting on each other through two caches
// (health waits on freshness, ...), held every page that reads those
// answers until the browser gave up (HTTP 504), with the api idle.
var (
	cacheWaitMax   = 60 * time.Second
	cacheLoadStuck = 3 * time.Minute
)

// errLoadSlow: the shared load did not finish within cacheWaitMax.
var errLoadSlow = errors.New("this answer is still being built (the load is slow or stuck); try again in a minute")

// stuck says whether cl has run so long it no longer counts as in flight.
func (cl *call[T]) stuck(key string) bool {
	if cl == nil || time.Since(cl.started) < cacheLoadStuck {
		return false
	}
	slog.Warn("cache: a load is taking too long, starting a new one", "key", key, "running", time.Since(cl.started).Round(time.Second).String())
	return true
}

// waitCall waits for cl, at most cacheWaitMax.
func waitCall[T any](cl *call[T]) bool {
	t := time.NewTimer(cacheWaitMax)
	defer t.Stop()
	select {
	case <-cl.done:
		return true
	case <-t.C:
		return false
	}
}

const cacheMax = 64 // default entry bound of a cache

var (
	cacheTTL   = time.Minute
	cacheStale = 10 * time.Minute // served while a refresh runs; older answers are loaded again
	// cacheThinTTL: how long an answer built from an empty metrics window is kept (see cache.thin).
	cacheThinTTL = 20 * time.Second
	// cacheLead: getFresh answers in use reload this long before they expire.
	cacheLead = 10 * time.Second
	// cacheFreshStaleMax: how old a getFresh answer may be when it is served
	// because its reload failed (a sort must not use numbers older than this).
	cacheFreshStaleMax = 2 * time.Minute
)

// SetCacheTimes sets how long answers stay fresh and how long a stale one is
// still served while it refreshes. Only the browser demo calls it, before
// Handler: its API runs on the page's one worker thread, where a refresh of
// every estate-wide answer each minute held up the page being opened.
func SetCacheTimes(fresh, stale time.Duration) { cacheTTL, cacheStale = fresh, stale }

// get returns the answer for key. load must not use a request's context:
// callers waiting on it (and background refreshes) would get that request's
// cancellation. Errors (timeouts included) are never cached.
func (c *cache[T]) get(key string, load func() (T, error)) (T, error) {
	return c.getTTL(key, cacheTTL, load)
}

// getTTL is get with answers fresh for ttl instead of cacheTTL (the stale
// window grows by as much): for expensive answers that change slowly, such
// as 30-day windows.
func (c *cache[T]) getTTL(key string, ttl time.Duration, load func() (T, error)) (T, error) {
	return c.lookup(key, ttl, false, load)
}

// getFresh is get for a load that builds another cached answer from this
// one (a sorted list from the latency map, freshness from the sources): a
// stale answer is not handed out, the caller waits for the reload instead.
// Otherwise the outer answer would be rebuilt from the old numbers and kept
// as new for another minute, so each level of nesting lagged one refresh
// (the VM list sorted by latency disagreed with the latencies it showed).
// When the reload fails, the stale answer is returned as get would.
func (c *cache[T]) getFresh(key string, load func() (T, error)) (T, error) {
	return c.lookup(key, cacheTTL, true, load)
}

func (c *cache[T]) lookup(key string, ttl time.Duration, wait bool, load func() (T, error)) (T, error) {
	c.mu.Lock()
	if c.val == nil {
		c.val, c.at, c.inflight = map[string]T{}, map[string]time.Time{}, map[string]*call[T]{}
	}
	v, ok := c.val[key]
	age := time.Since(c.at[key])
	if ok && c.isThin[key] { // no stale serving: wait for the rebuild past cacheThinTTL
		ttl, wait = min(ttl, cacheThinTTL), true
	}
	if ok && age < ttl {
		// getFresh answers are never served stale, so the first request after
		// expiry would wait on the whole load (0.4-1.8 s at full scale). Reload
		// them in the background shortly before expiry: one load per key
		// (inflight), and the old answer stands until the new one lands.
		if cur, running := c.inflight[key]; wait && (!running || cur.stuck(key)) && age >= ttl-min(cacheLead, ttl/2) {
			cl := newCall[T](c.gen)
			c.inflight[key] = cl
			done := refreshes.start()
			go func() {
				defer logx.Recover("cache:early")
				defer done()
				c.run(key, cl, load)
			}()
		}
		c.mu.Unlock()
		return v, nil
	}
	if d := ttl - cacheTTL; d > c.keep {
		c.keep = d
	}
	cl, running := c.inflight[key]
	if running && cl.stuck(key) {
		running = false
	}
	servable := ok && age < cacheStale+max(ttl, cacheTTL)-cacheTTL
	if wait && !c.isThin[key] && age >= cacheFreshStaleMax+ttl-cacheTTL {
		servable = false
	}
	if servable && !wait {
		if !running {
			cl = newCall[T](c.gen)
			c.inflight[key] = cl
			done := refreshes.start() // before returning, so a warm pass sees it
			go func() {
				defer logx.Recover("cache:109")
				defer done()
				c.run(key, cl, load)
			}()
		}
		c.mu.Unlock()
		return v, nil
	}
	if !running {
		cl = newCall[T](c.gen)
		c.inflight[key] = cl
		c.mu.Unlock()
		c.run(key, cl, load)
	} else {
		c.mu.Unlock()
		if !waitCall(cl) {
			if ok {
				return v, nil // the last answer, however old, beats no page
			}
			var zero T
			return zero, errLoadSlow
		}
	}
	if cl.err != nil && servable {
		return v, nil // getFresh: the reload failed, the last answer still stands
	}
	return cl.val, cl.err
}

// refreshes tracks the background refreshes of every cache, so a warm pass
// can wait for the ones its requests started: a stale answer is returned at
// once and reloaded behind it, and without the wait a pass would end before
// any answer is new, and would start every reload at the same moment.
var refreshes refreshTracker

type refreshTracker struct {
	mu      sync.Mutex
	next    uint64
	running map[uint64]chan struct{}
}

// start records a refresh; call the returned func when it ends.
func (r *refreshTracker) start() func() {
	r.mu.Lock()
	if r.running == nil {
		r.running = map[uint64]chan struct{}{}
	}
	id, ch := r.next, make(chan struct{})
	r.next++
	r.running[id] = ch
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.running, id)
		r.mu.Unlock()
		close(ch)
	}
}

// mark is the id the next refresh gets.
func (r *refreshTracker) mark() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.next
}

// wait returns when every refresh started at or after mark has ended,
// including refreshes those start (an answer built from other cached
// answers), or when ctx ends.
func (r *refreshTracker) wait(ctx context.Context, mark uint64) error {
	for {
		r.mu.Lock()
		var ch chan struct{}
		for id, c := range r.running {
			if id >= mark {
				ch = c
				break
			}
		}
		r.mu.Unlock()
		if ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// peek reports whether key has an answer (of any age still kept), without loading.
func (c *cache[T]) peek(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.val[key]
	return ok
}

// safeLoad runs a shared load, turning a panic into an error so the callers
// waiting on it are released.
func safeLoad[T any](key string, load func() (T, error)) (v T, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero T
			v, err = zero, fmt.Errorf("internal error: %v", r)
			slog.Error("shared load panicked", "key", key, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
		}
	}()
	return load()
}

// run loads key and stores the answer for the callers waiting on cl.
//
// A load that panics becomes an error: without that its key stayed in
// flight for ever, so every later request for it hung (a VM page whose
// "Why is it slow" never finished), and a panic in a background refresh
// took the whole process down.
func (c *cache[T]) run(key string, cl *call[T], load func() (T, error)) {
	cl.val, cl.err = safeLoad(key, load)
	c.mu.Lock()
	if c.inflight[key] == cl {
		delete(c.inflight, key)
	}
	// A reset (settings changed) while it ran: the answer may be built on the
	// old settings, so it goes to the callers waiting on it but is not kept.
	if cl.err == nil && cl.gen == c.gen {
		c.val[key], c.at[key] = cl.val, time.Now()
		if c.thin != nil {
			if c.isThin == nil {
				c.isThin = map[string]bool{}
			}
			if c.thin(cl.val) {
				c.isThin[key] = true
			} else {
				delete(c.isThin, key)
			}
		}
		for k, t := range c.at { // drop old keys so odd query strings cannot grow the map
			if time.Since(t) >= cacheStale+c.keep {
				delete(c.val, k)
				delete(c.at, k)
				delete(c.isThin, k)
			}
		}
		limit := c.max
		if limit <= 0 {
			limit = cacheMax
		}
		for len(c.val) > limit { // still too many: the oldest answers go
			oldest, first := "", true
			for k, t := range c.at {
				if first || t.Before(c.at[oldest]) {
					oldest, first = k, false
				}
			}
			delete(c.val, oldest)
			delete(c.at, oldest)
			delete(c.isThin, oldest)
		}
	}
	c.mu.Unlock()
	close(cl.done)
}

// snapCache keeps answers computed from the topology snapshot alone. A
// snapshot never changes, so they live as long as it is the one served and
// are dropped when another is swapped in. At most snapCacheMax entries (the
// oldest goes first), because some keys come from query strings. Identical
// concurrent loads are shared, as in cache.
type snapCache[T any] struct {
	max      int // entries kept; 0 means snapCacheMax
	mu       sync.Mutex
	snap     *topology.Snapshot
	val      map[string]T
	order    []string // keys, oldest first
	inflight map[string]*call[T]
}

// snapCacheMax bounds a snapCache. An impact answer for a whole fabric
// lists ~36k VMs (a few MB), so a few dozen at most.
const snapCacheMax = 32

func (c *snapCache[T]) get(t *topology.Snapshot, key string, load func() (T, error)) (T, error) {
	c.mu.Lock()
	if c.snap != t || c.val == nil {
		c.snap, c.val, c.order, c.inflight = t, map[string]T{}, nil, map[string]*call[T]{}
	}
	if v, ok := c.val[key]; ok {
		c.mu.Unlock()
		return v, nil
	}
	if cl, ok := c.inflight[key]; ok && !cl.stuck(key) {
		c.mu.Unlock()
		if !waitCall(cl) {
			var zero T
			return zero, errLoadSlow
		}
		return cl.val, cl.err
	}
	cl := newCall[T](0)
	c.inflight[key] = cl
	inflight := c.inflight
	c.mu.Unlock()

	cl.val, cl.err = safeLoad(key, load) // not on a request's context (see cache.get)
	c.mu.Lock()
	if inflight[key] == cl { // a stuck load replaced by a newer one leaves the newer in place
		delete(inflight, key)
	}
	if cl.err == nil && c.snap == t {
		c.val[key] = cl.val
		c.order = append(c.order, key)
		limit := c.max
		if limit <= 0 {
			limit = snapCacheMax
		}
		if len(c.order) > limit {
			for _, k := range c.order[:len(c.order)-limit] {
				delete(c.val, k)
			}
			c.order = append([]string(nil), c.order[len(c.order)-limit:]...)
		}
	}
	c.mu.Unlock()
	close(cl.done)
	return cl.val, cl.err
}

// reset drops every stored answer (a settings change). Running loads finish
// for their callers but are not kept, and the next get loads again rather
// than joining them: they may have read the old settings.
func (c *cache[T]) reset() {
	c.mu.Lock()
	c.val, c.at, c.inflight = map[string]T{}, map[string]time.Time{}, map[string]*call[T]{}
	c.isThin = nil
	c.gen++
	c.mu.Unlock()
}

// put stores v as the fresh answer for key (a reload run on demand). Loads
// already running for it finish for their callers but are not kept.
func (c *cache[T]) put(key string, v T) {
	c.mu.Lock()
	if c.val == nil {
		c.val, c.at, c.inflight = map[string]T{}, map[string]time.Time{}, map[string]*call[T]{}
	}
	c.val[key], c.at[key] = v, time.Now()
	delete(c.isThin, key)
	delete(c.inflight, key)
	c.gen++
	c.mu.Unlock()
}

// setThin marks the answers that were built from an empty metrics window
// (see cache.thin).
func (c *cache[T]) setThin(thin func(T) bool) {
	c.mu.Lock()
	c.thin = thin
	c.mu.Unlock()
}

// setMax sets the entry bound (0: the default).
func (c *cache[T]) setMax(n int) {
	c.mu.Lock()
	c.max = n
	c.mu.Unlock()
}

// setMax sets the entry bound (0: the default).
func (c *snapCache[T]) setMax(n int) {
	c.mu.Lock()
	c.max = n
	c.mu.Unlock()
}

// peek returns a stored answer without loading it.
func (c *snapCache[T]) peek(t *topology.Snapshot, key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var zero T
	if c.snap != t || c.val == nil {
		return zero, false
	}
	v, ok := c.val[key]
	return v, ok
}
