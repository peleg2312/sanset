package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// A request that goes away while its load is running must not leave an
// all-null "context canceled" answer in the cache for the next caller.
func TestHopsCancelledRequestNotCached(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
		fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{},"values":[[%d,"3.5"]]}]}}`, time.Now().Unix())
	}))
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/vms/vc-a/db01/hops", nil).WithContext(ctx))
	}()
	<-started
	cancel()
	time.Sleep(50 * time.Millisecond)
	close(release)
	<-done

	var hh HopHealth
	if code := get(t, h, "/api/vms/vc-a/db01/hops", &hh); code != 200 {
		t.Fatalf("hops: %d", code)
	}
	if hh.Write.Now == nil || *hh.Write.Now != 3.5 || len(hh.Errors) != 0 {
		t.Fatalf("second caller got the cancelled load: now %v, errors %v", hh.Write.Now, hh.Errors)
	}
}

// The impact load is shared by every caller asking the same question, so it
// must not run on (and die with) the first caller's context.
func TestImpactIgnoresCallerCancel(t *testing.T) {
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Snaps: snaps}).Handler()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/impact?kind=host&value=vc-a/esx-a1", nil).WithContext(ctx))
	if rec.Code != 200 {
		t.Fatalf("impact with a cancelled first caller: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCacheDoesNotKeepErrors(t *testing.T) {
	var c cache[int]
	n := 0
	load := func() (int, error) {
		n++
		if n == 1 {
			return 1, context.Canceled
		}
		return 2, nil
	}
	if _, err := c.get("k", load); err == nil {
		t.Fatal("want the first load's error")
	}
	if v, err := c.get("k", load); err != nil || v != 2 {
		t.Fatalf("second get: %d %v", v, err)
	}
}

func TestSnapCache(t *testing.T) {
	var c snapCache[int]
	a, b := &topology.Snapshot{}, &topology.Snapshot{}
	loads := 0
	load := func(v int) func() (int, error) { return func() (int, error) { loads++; return v, nil } }
	c.get(a, "k", load(1))
	if v, _ := c.get(a, "k", load(2)); v != 1 || loads != 1 {
		t.Fatalf("same snapshot: %d after %d loads", v, loads)
	}
	if v, _ := c.get(b, "k", load(3)); v != 3 {
		t.Fatalf("new snapshot served the old answer: %d", v)
	}
	for i := range snapCacheMax + 5 {
		c.get(b, fmt.Sprint(i), load(i))
	}
	if len(c.val) != snapCacheMax || len(c.order) != snapCacheMax {
		t.Fatalf("%d entries, %d keys, max %d", len(c.val), len(c.order), snapCacheMax)
	}
	if _, ok := c.val["k"]; ok {
		t.Error("oldest entry kept")
	}
}

func TestCacheServesStaleWhileRefreshing(t *testing.T) {
	var c cache[int]
	c.get("k", func() (int, error) { return 1, nil })
	c.mu.Lock()
	c.at["k"] = time.Now().Add(-2 * cacheTTL)
	c.mu.Unlock()

	release, loads := make(chan struct{}), make(chan int, 4)
	slow := func() (int, error) { loads <- 1; <-release; return 2, nil }
	for range 3 { // stale: answered at once, one refresh in the background
		if v, err := c.get("k", slow); v != 1 || err != nil {
			t.Fatalf("stale get: %d %v", v, err)
		}
	}
	<-loads
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if v, _ := c.get("k", slow); v == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("refresh never landed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(loads) != 0 {
		t.Errorf("%d extra loads", len(loads))
	}

	c.mu.Lock()
	c.at["k"] = time.Now().Add(-2 * cacheStale)
	c.mu.Unlock()
	if v, _ := c.get("k", func() (int, error) { return 3, nil }); v != 3 {
		t.Errorf("too old to serve: got %d, want a fresh load", v)
	}
}

// The VM hops answer belongs to one snapshot: after a topology rebuild the
// VM's path may differ, so a new snapshot must not get the old answer.
func TestHopsCacheKeyedBySnapshot(t *testing.T) {
	var calls atomic.Int32
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{},"values":[[%d,"3.5"]]}]}}`, time.Now().Unix())
	}))
	defer vm.Close()
	fixture := fixtureDB(t)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixture); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	for _, tc := range []struct {
		name    string
		swapSHA string // "" keeps the snapshot
		load    bool   // the answer is loaded again
	}{
		{"first request loads", "", true},
		{"same snapshot: cached", "", false},
		{"new snapshot: loaded again", "rebuilt-1", true},
		{"same new snapshot: cached", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.swapSHA != "" {
				snap, err := topology.Open(fixture)
				if err != nil {
					t.Fatal(err)
				}
				snaps.swap(&current{snap: snap, sha: tc.swapSHA, path: fixture, at: time.Now()}, false)
			}
			before := calls.Load()
			var hh HopHealth
			if code := get(t, h, "/api/vms/vc-a/db01/hops", &hh); code != 200 {
				t.Fatalf("hops: %d", code)
			}
			if loaded := calls.Load() > before; loaded != tc.load {
				t.Fatalf("loaded %v, want %v", loaded, tc.load)
			}
		})
	}
}
