package unisphere

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
)

// shrinkTimeouts makes the per-array and per-call floors fit a test cycle.
func shrinkTimeouts(t *testing.T) {
	a, c := minArrayTimeout, minCallTimeout
	minArrayTimeout, minCallTimeout = 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { minArrayTimeout, minCallTimeout = a, c })
}

// cycleCtx is the scheduler's cycle deadline, scaled down (3 min -> d).
func cycle(col *Collector, now time.Time, d time.Duration) (Result, error, time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	t0 := time.Now()
	r, err := col.Cycle(ctx, now)
	return r, err, time.Since(t0)
}

// Site bug 2026-12-09: a StorageGroup answer that takes time in proportion
// to its window timed out, its window grew, it timed out again: partial
// every cycle. Now a timed-out key asks 1 hour, then the newest interval,
// and the cycle is clean again within a few cycles; the other category of
// the same array is read in the cycle that timed out.
func TestSlowStorageGroupRecovers(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	shrinkTimeouts(t)
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	u, _ := url.Parse(inner.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	const perInterval = 150 * time.Millisecond // 1 hour = 1.8 s, newest = 0.15 s
	var srcNow, feCalls atomic.Int64
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/performance-categories/StorageGroup") {
			if strings.Contains(r.URL.Path, "/performance-categories/FEPort") {
				feCalls.Add(1)
			}
			proxy.ServeHTTP(w, r)
			return
		}
		f := r.URL.Query().Get("filter")
		mu.Lock()
		asked = append(asked, f)
		mu.Unlock()
		n := 1
		if v, ok := strings.CutPrefix(f, "time_range eq "); ok {
			fmt.Sscan(v, &n)
			n *= 12
		}
		select {
		case <-time.After(time.Duration(n) * perInterval):
		case <-r.Context().Done():
			return
		}
		last := time.UnixMilli(srcNow.Load()).Add(-time.Minute).Truncate(5 * time.Minute)
		var rows []string
		for i := n - 1; i >= 0; i-- {
			rows = append(rows, fmt.Sprintf(`{"Timestamp":%d,"HostIOs":%d}`, last.Add(-time.Duration(i)*5*time.Minute).UnixMilli(), i))
		}
		fmt.Fprintf(w, `{"id":"StorageGroup","metric_instances":[{"id":"SG_APP01","metrics":[%s]},{"id":"SG_DB01","metrics":[%s]}]}`,
			strings.Join(rows, ","), strings.Join(rows, ","))
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	const deadline = 3 * time.Second // the 3-minute cycle deadline, scaled
	now := time.UnixMilli(1765087560000)
	run := func(at time.Time) (Result, error, time.Duration) {
		srcNow.Store(at.UnixMilli())
		mu.Lock()
		asked = nil
		mu.Unlock()
		feCalls.Store(0)
		r, err, took := cycle(col, at, deadline)
		r.Commit()
		return r, err, took
	}
	if _, err, _ := run(now); err != nil {
		t.Fatalf("first cycle: %v", err)
	}
	// Six hours without data (an outage): an 8-hour window that cannot answer in time.
	now = now.Add(6 * time.Hour)
	var clean int
	for i := range 5 {
		at := now.Add(time.Duration(i) * 5 * time.Minute)
		r, err, took := run(at)
		mu.Lock()
		a := append([]string{}, asked...)
		mu.Unlock()
		_ = r
		fe := feCalls.Load()
		t.Logf("cycle %d: asked %q, took %v, err %v", i+1, a, took.Round(10*time.Millisecond), err)
		if took > deadline {
			t.Errorf("cycle %d took %v, over the deadline", i+1, took)
		}
		if fe != 2 {
			t.Errorf("cycle %d: FEPort read on %d of 2 arrays (one slow call starved the others)", i+1, fe)
		}
		switch i {
		case 0:
			if err == nil || !sched.IsPartial(err) || !strings.Contains(err.Error(), "StorageGroup: read timed out after") || !strings.Contains(err.Error(), "with a 8-hour window; asking a 1-hour window at most next cycle") {
				t.Errorf("cycle 1: err %v, want a partial naming the array and the 8-hour window", err)
			}
		case 1:
			if len(a) == 0 || a[0] != "time_range eq 1" {
				t.Errorf("cycle 2 asked %q, want time_range eq 1", a)
			}
		}
		if err == nil {
			clean++
		} else if clean > 0 {
			t.Errorf("cycle %d partial again after a clean one: %v", i+1, err)
		}
	}
	if clean < 2 {
		t.Errorf("only %d clean cycles of 5 after the outage: the cycle did not recover", clean)
	}
	// The newest interval moved the window forward; for the rest of the
	// day a gap is asked at most 1 hour at a time.
	if w := col.window("000120000001/StorageGroup", now.Add(30*time.Minute)); len(w) != 0 && w[0] != "time_range eq 1" {
		t.Errorf("window after recovery %q, want 1 hour at most", w)
	}
}

// Inventory where array 2 of 3 is slow: arrays 1 and 3 are saved with their
// NAAs in the first cycle, array 2 in the next; no array waits an hour.
func TestInventorySlowArray(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	shrinkTimeouts(t)
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	u, _ := url.Parse(inner.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	const slow = 1400 * time.Millisecond // > a third of the cycle, < the inventory's share of the next one
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/systems/000120000002/volumes") {
			select {
			case <-time.After(slow):
			case <-r.Context().Done():
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	src.Unisphere.Arrays = []string{"000120000001", "000120000002", "000120000003"}
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	dir := t.TempDir()
	col.Dir = dir
	saved := func() map[string]int {
		out := map[string]int{}
		invs, _ := LoadDir(dir)
		for _, inv := range invs {
			for _, a := range inv.Arrays {
				for _, v := range a.Volumes {
					if strings.HasPrefix(v.NAA, "naa.") {
						out[a.Array]++
					}
				}
			}
		}
		return out
	}
	now := time.UnixMilli(1765087560000)
	_, err, took := cycle(col, now, 3*time.Second)
	got := saved()
	t.Logf("cycle 1: took %v, saved NAAs %v, err %v", took.Round(10*time.Millisecond), got, err)
	if got["000120000001"] == 0 || got["000120000003"] == 0 || got["000120000002"] != 0 {
		t.Errorf("cycle 1 saved %v, want arrays 1 and 3 with NAAs", got)
	}
	if err == nil || !sched.IsPartial(err) || !strings.Contains(err.Error(), "array 000120000002: device list read timed out") {
		t.Errorf("cycle 1 err %v, want a partial naming array 2", err)
	}
	invAt := col.invAt
	_, err, took = cycle(col, now.Add(5*time.Minute), 3*time.Second)
	got = saved()
	t.Logf("cycle 2: took %v, saved NAAs %v, err %v", took.Round(10*time.Millisecond), got, err)
	if len(got) != 3 || got["000120000002"] == 0 {
		t.Errorf("cycle 2 saved %v, want all three arrays", got)
	}
	if err != nil {
		t.Errorf("cycle 2: %v", err)
	}
	if !col.invAt.Equal(invAt) || col.pass != nil {
		t.Errorf("cycle 2 started a new pass (invAt %v -> %v) or left one pending (%+v)", invAt, col.invAt, col.pass)
	}
	if len(col.arrays) != 3 {
		t.Errorf("performance arrays %v, want 3", col.arrays)
	}
}

func TestSlowNote(t *testing.T) {
	for _, tc := range []struct {
		took time.Duration
		want string
	}{
		{2 * time.Second, ""},
		{9 * time.Second, "array A StorageGroup: the newest interval took 9s; a 1-hour refill (12 intervals) would take about 1m48s, more than one call may use in a 3m0s cycle"},
	} {
		got := slowNote("A", "StorageGroup", tc.took, 3*time.Minute)
		if tc.want == "" && got != "" || !strings.HasPrefix(got, tc.want) {
			t.Errorf("%v: %q", tc.took, got)
		}
	}
}
