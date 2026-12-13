package metrics

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The object pages' answer cache: one load for identical queries, windows
// keyed as VictoriaMetrics aligns them, copies out, errors never kept.
func TestQueryCache(t *testing.T) {
	c := &QueryCache{}
	owner := &VMClient{}
	var loads atomic.Int32
	gate := make(chan struct{})
	load := func() ([]Series, error) {
		loads.Add(1)
		<-gate
		return []Series{{Labels: map[string]string{"a": "1"}, Points: [][2]float64{{1, 2}}}}, nil
	}
	ctx := context.Background()
	end := time.Unix(1_800_000_030, 0) // 30 s past a minute
	start := end.Add(-6 * time.Hour)
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ser, err := c.get(ctx, owner, "q", start, end, time.Minute, load); err != nil || len(ser) != 1 {
				t.Errorf("%v %v", ser, err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("5 asks at once loaded %d times", n)
	}
	// 20 s later, the same step: VictoriaMetrics answers the same window.
	ser, _ := c.get(ctx, owner, "q", start.Add(20*time.Second), end.Add(20*time.Second), time.Minute, load)
	if n := loads.Load(); n != 1 {
		t.Fatalf("same aligned window loaded again (%d)", n)
	}
	ser[0].Labels["a"], ser[0].Points[0][1] = "x", 9 // a caller's copy
	again, _ := c.get(ctx, owner, "q", start, end, time.Minute, load)
	if again[0].Labels["a"] != "1" || again[0].Points[0][1] != 2 {
		t.Fatalf("a caller changed the kept answer: %+v", again)
	}
	// The next step, another query or another client: a load of its own.
	c.get(ctx, owner, "q", start.Add(time.Minute), end.Add(time.Minute), time.Minute, load)
	c.get(ctx, owner, "q2", start, end, time.Minute, load)
	c.get(ctx, &VMClient{}, "q", start, end, time.Minute, load)
	if n := loads.Load(); n != 4 {
		t.Fatalf("loads %d, want 4", n)
	}
	// Instant reads (under 50 points) are keyed by their exact time.
	c.get(ctx, owner, "i", end, end, time.Minute, load)
	c.get(ctx, owner, "i", end.Add(time.Second), end.Add(time.Second), time.Minute, load)
	if n := loads.Load(); n != 6 {
		t.Fatalf("loads %d, want 6", n)
	}
	// Errors are not kept.
	bad := errors.New("boom")
	fail := func() ([]Series, error) { loads.Add(1); return nil, bad }
	if _, err := c.get(ctx, owner, "e", start, end, time.Minute, fail); err != bad {
		t.Fatal(err)
	}
	c.get(ctx, owner, "e", start, end, time.Minute, fail)
	if n := loads.Load(); n != 8 {
		t.Fatalf("an error was kept (loads %d)", n)
	}
	// Expired answers load again; Reset drops them all.
	c.RecentTTL = time.Millisecond
	c.get(ctx, owner, "t", start, end, time.Minute, load) // end is long past: PastTTL
	c.Reset()
	c.get(ctx, owner, "t", start, end, time.Minute, load)
	if n := loads.Load(); n != 10 {
		t.Fatalf("loads %d, want 10", n)
	}
}

func TestQCWindow(t *testing.T) {
	end := time.Unix(1_800_000_030, 0)
	s, e := qcWindow(end.Add(-6*time.Hour), end, time.Minute)
	if s%60000 != 0 || e%60000 != 0 || e < end.UnixMilli() || e-end.UnixMilli() >= 60000 {
		t.Fatalf("%d %d", s, e)
	}
	if s, e := qcWindow(end, end, time.Minute); s != end.UnixMilli() || e != end.UnixMilli() {
		t.Fatalf("instant moved: %d %d", s, e)
	}
}

// A load that panics (a decoder bug on odd data; net/http recovers the
// handler) must not leave its key in flight: every later ask of the same
// query waited on it until its own context ended.
func TestQueryCachePanicReleasesKey(t *testing.T) {
	c := &QueryCache{}
	owner := &VMClient{}
	end := time.Unix(1_800_000_030, 0)
	start := end.Add(-time.Hour)
	func() {
		defer func() { _ = recover() }()
		_, _ = c.get(context.Background(), owner, "q", start, end, time.Minute, func() ([]Series, error) { panic("boom") })
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	t0 := time.Now()
	ser, err := c.get(ctx, owner, "q", start, end, time.Minute, func() ([]Series, error) { return []Series{{}}, nil })
	if err != nil || len(ser) != 1 || time.Since(t0) > time.Second {
		t.Fatalf("later ask waited %v: %v %v", time.Since(t0), ser, err)
	}
}
