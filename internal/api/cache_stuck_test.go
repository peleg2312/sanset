package api

import (
	"errors"
	"testing"
	"time"
)

// A load that never returns must not hold every later request: they get
// the last answer or an error after cacheWaitMax, and once it has run for
// cacheLoadStuck a new load starts (v1.1.2 site: pages hung until HTTP 504).
func TestCacheStuckLoad(t *testing.T) {
	oldW, oldS := cacheWaitMax, cacheLoadStuck
	cacheWaitMax, cacheLoadStuck = 50*time.Millisecond, 200*time.Millisecond
	defer func() { cacheWaitMax, cacheLoadStuck = oldW, oldS }()

	var c cache[int]
	block := make(chan struct{})
	defer close(block)
	go c.get("k", func() (int, error) { <-block; return 1, nil })
	time.Sleep(10 * time.Millisecond)
	t0 := time.Now()
	if _, err := c.get("k", func() (int, error) { return 2, nil }); !errors.Is(err, errLoadSlow) {
		t.Fatalf("waiter: err %v, want errLoadSlow", err)
	}
	if d := time.Since(t0); d > time.Second {
		t.Fatalf("waiter held %v", d)
	}
	time.Sleep(250 * time.Millisecond)
	if v, err := c.get("k", func() (int, error) { return 3, nil }); err != nil || v != 3 {
		t.Fatalf("after the stuck time: %d %v, want a new load (3)", v, err)
	}
}

// Two caches whose loads wait on each other (A's load reads B, B's reads A)
// end in an error instead of holding both for ever.
func TestCacheCrossWait(t *testing.T) {
	oldW := cacheWaitMax
	cacheWaitMax = 50 * time.Millisecond
	defer func() { cacheWaitMax = oldW }()
	var a, b cache[int]
	startedA, startedB := make(chan struct{}), make(chan struct{})
	done := make(chan struct{}, 2)
	go func() {
		a.get("x", func() (int, error) {
			close(startedA)
			<-startedB
			return b.get("y", func() (int, error) { return 1, nil })
		})
		done <- struct{}{}
	}()
	go func() {
		b.get("y", func() (int, error) {
			close(startedB)
			<-startedA
			return a.get("x", func() (int, error) { return 1, nil })
		})
		done <- struct{}{}
	}()
	for range 2 {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("loads waiting on each other never ended")
		}
	}
}
