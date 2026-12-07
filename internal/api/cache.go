package api

import (
	"sync"
	"time"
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
