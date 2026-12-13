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
	t.Cleanup(snaps.Close)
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
	t.Cleanup(snaps.Close)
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
	t.Cleanup(snaps.Close)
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

func TestCacheMaxEntries(t *testing.T) {
	var c cache[int]
	for i := range cacheMax + 10 {
		c.get(fmt.Sprint(i), func() (int, error) { return i, nil })
	}
	if len(c.val) != cacheMax || len(c.at) != cacheMax {
		t.Fatalf("%d entries (%d times), want %d", len(c.val), len(c.at), cacheMax)
	}
	if _, ok := c.val["0"]; ok {
		t.Error("oldest entry kept")
	}
	if _, ok := c.val[fmt.Sprint(cacheMax+9)]; !ok {
		t.Error("newest entry dropped")
	}

	var small cache[int]
	small.setMax(3)
	for i := range 5 {
		small.get(fmt.Sprint(i), func() (int, error) { return i, nil })
	}
	if len(small.val) != 3 {
		t.Fatalf("custom bound: %d entries, want 3", len(small.val))
	}
	for _, k := range []string{"2", "3", "4"} {
		if _, ok := small.val[k]; !ok {
			t.Errorf("entry %s dropped, want the oldest ones gone", k)
		}
	}
}

func TestSnapCacheCustomMax(t *testing.T) {
	var c snapCache[int]
	c.setMax(2)
	s := &topology.Snapshot{}
	for i := range 4 {
		c.get(s, fmt.Sprint(i), func() (int, error) { return i, nil })
	}
	if len(c.val) != 2 || len(c.order) != 2 || c.order[0] != "2" {
		t.Fatalf("entries %v order %v", c.val, c.order)
	}
}

// Whole-fabric impact answers are tens of thousands of VMs: few are kept.
func TestImpactCacheBounded(t *testing.T) {
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps}
	h := srv.Handler()
	t1, _ := snaps.Get()
	for i := range impactCacheMax + 4 {
		srv.impCache.get(t1, fmt.Sprintf("host|vc-a/h-%d", i), func() (*topology.Impact, error) { return &topology.Impact{}, nil })
	}
	get(t, h, "/api/impact?kind=host&value=vc-a/esx-a1", nil)
	// An unknown name is a 404 and takes no room in the cache.
	if code := get(t, h, "/api/impact?kind=host&value=vc-a/nohost", nil); code != http.StatusNotFound {
		t.Errorf("unknown host: %d, want 404", code)
	}
	srv.impCache.mu.Lock()
	n := len(srv.impCache.val)
	srv.impCache.mu.Unlock()
	if n != impactCacheMax {
		t.Fatalf("impact cache holds %d answers, want %d", n, impactCacheMax)
	}
}

// Sorted VM and LUN lists and the capacity breakdown are loaded once for
// every caller (and refreshed in the background), so the load must not run
// on the first caller's context: a cancelled request still fills the cache.
func TestSharedLoadsIgnoreCallerCancel(t *testing.T) {
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
	}))
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, p := range []string{"/api/vms?sort=-lat", "/api/luns?sort=-lat", "/api/capacity/summary"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil).WithContext(ctx))
	}
	count := func(mu *sync.Mutex, n func() int) int { mu.Lock(); defer mu.Unlock(); return n() }
	if n := count(&srv.vmSortCache.mu, func() int { return len(srv.vmSortCache.val) }); n != 1 {
		t.Errorf("VM sort load died with the caller: %d cached", n)
	}
	if n := count(&srv.lunSortCache.mu, func() int { return len(srv.lunSortCache.val) }); n != 1 {
		t.Errorf("LUN sort load died with the caller: %d cached", n)
	}
	if n := count(&srv.breakCache.mu, func() int { return len(srv.breakCache.val) }); n != 1 {
		t.Errorf("capacity breakdown load died with the caller: %d cached", n)
	}
}

// A load that panics must release its waiters and its key: before, the key
// stayed in flight and every later request for it hung (the VM page's
// diagnosis of a slow VM with no 4-week normal yet never finished).
func TestCacheLoadPanicReleasesKey(t *testing.T) {
	var c cache[int]
	_, err := c.get("k", func() (int, error) { panic("boom") })
	if err == nil {
		t.Fatal("panicking load returned no error")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if v, err := c.get("k", func() (int, error) { return 7, nil }); err != nil || v != 7 {
			t.Errorf("after a panic: %d, %v", v, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("key still in flight after a panicking load")
	}
	var sc snapCache[int]
	if _, err := sc.get(nil, "k", func() (int, error) { panic("boom") }); err == nil {
		t.Fatal("snapCache: panicking load returned no error")
	}
	if v, err := sc.get(nil, "k", func() (int, error) { return 3, nil }); err != nil || v != 3 {
		t.Errorf("snapCache after a panic: %d, %v", v, err)
	}
}

func TestNormNote(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		now, norm *float64
		want      string
	}{
		{nil, nil, ""},
		{f(12), nil, "no 4-week normal yet"}, // slow on the absolute mark, first weeks after install
		{f(12), f(0), "no 4-week normal yet"},
		{f(12), f(3), "×4.0 its 4-week normal"},
	} {
		if got := normNote(c.now, c.norm); got != c.want {
			t.Errorf("normNote(%v, %v) = %q, want %q", c.now, c.norm, got, c.want)
		}
	}
}

func TestAgainstNorm(t *testing.T) {
	n := 1.25
	if got := againstNorm(&n); got != " against 1.2 ms normally" && got != " against 1.3 ms normally" {
		t.Errorf("againstNorm(1.25) = %q", got)
	}
	if got := againstNorm(nil); got != " (no 4-week normal yet)" {
		t.Errorf("againstNorm(nil) = %q, want no normal yet (not \"against unknown normally\")", got)
	}
}

// A background refresh of the VM list's metric order must reload every VM
// that matches, not the page the request that started it was reading: the
// load shared the request's filter, which is then narrowed to the page's
// names, so after a minute "slowest first" listed 100 (or 5) VMs of 36k.
func TestVMSortRefreshKeepsEveryVM(t *testing.T) {
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
	}))
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()
	total := func() int {
		var l struct{ Total int }
		if code := get(t, h, "/api/vms?sort=-lat&offset=0&limit=1", &l); code != 200 {
			t.Fatalf("vms %d", code)
		}
		return l.Total
	}
	want := total()
	if want < 2 {
		t.Fatalf("fixture has %d VMs, need 2 or more", want)
	}
	srv.vmSortCache.mu.Lock()
	for k := range srv.vmSortCache.at {
		srv.vmSortCache.at[k] = time.Now().Add(-2 * cacheTTL) // stale: the next request refreshes it behind
	}
	srv.vmSortCache.mu.Unlock()
	mark := refreshes.mark()
	total() // served stale, starts the refresh
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := refreshes.wait(ctx, mark); err != nil {
		t.Fatal(err)
	}
	if got := total(); got != want {
		t.Errorf("after a background refresh the list has %d VMs, want %d", got, want)
	}
}
