package api

import (
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// cache keeps answers built from VictoriaMetrics for a minute and makes
// identical concurrent requests share one load (the per-source rule: on-demand
// requests are coalesced and cached).
type cache[T any] struct {
	mu       sync.Mutex
	at       map[string]time.Time
	val      map[string]T
	inflight map[string]*call[T]
}

type call[T any] struct {
	done chan struct{}
	val  T
	err  error
}

const cacheTTL = time.Minute

func (c *cache[T]) get(key string, load func() (T, error)) (T, error) {
	c.mu.Lock()
	if c.val == nil {
		c.val, c.at, c.inflight = map[string]T{}, map[string]time.Time{}, map[string]*call[T]{}
	}
	if v, ok := c.val[key]; ok && time.Since(c.at[key]) < cacheTTL {
		c.mu.Unlock()
		return v, nil
	}
	if cl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-cl.done
		return cl.val, cl.err
	}
	cl := &call[T]{done: make(chan struct{})}
	c.inflight[key] = cl
	c.mu.Unlock()

	// load must not use a request's context: callers waiting on it would get
	// that request's cancellation. Errors (timeouts included) are never cached.
	cl.val, cl.err = load()
	c.mu.Lock()
	delete(c.inflight, key)
	if cl.err == nil {
		c.val[key], c.at[key] = cl.val, time.Now()
		for k, t := range c.at { // drop old keys so odd query strings cannot grow the map
			if time.Since(t) >= cacheTTL {
				delete(c.val, k)
				delete(c.at, k)
			}
		}
	}
	c.mu.Unlock()
	close(cl.done)
	return cl.val, cl.err
}

// snapCache keeps answers computed from the topology snapshot alone. A
// snapshot never changes, so they live as long as it is the one served and
// are dropped when another is swapped in. At most snapCacheMax entries (the
// oldest goes first), because some keys come from query strings. Identical
// concurrent loads are shared, as in cache.
type snapCache[T any] struct {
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
	if cl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-cl.done
		return cl.val, cl.err
	}
	cl := &call[T]{done: make(chan struct{})}
	c.inflight[key] = cl
	inflight := c.inflight
	c.mu.Unlock()

	cl.val, cl.err = load() // not on a request's context (see cache.get)
	c.mu.Lock()
	delete(inflight, key)
	if cl.err == nil && c.snap == t {
		c.val[key] = cl.val
		c.order = append(c.order, key)
		if limit := snapCacheMax; len(c.order) > limit {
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
