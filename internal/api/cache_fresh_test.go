package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

func ageEntry[T any](c *cache[T], key string, by time.Duration) {
	c.mu.Lock()
	c.at[key] = time.Now().Add(-by)
	c.mu.Unlock()
}

// getFresh never hands out a stale answer: it waits for the reload. A failed
// reload still returns the last answer, as get would.
func TestCacheGetFresh(t *testing.T) {
	tests := []struct {
		name    string
		age     time.Duration
		reload  func() (int, error)
		want    int
		wantErr bool
	}{
		{"fresh: kept", cacheTTL / 2, func() (int, error) { return 2, nil }, 1, false},
		{"stale: reloaded before answering", 2 * cacheTTL, func() (int, error) { return 2, nil }, 2, false},
		{"stale, reload fails: last answer", 2 * cacheTTL, func() (int, error) { return 0, errors.New("vm down") }, 1, false},
		{"too old to serve, reload fails: error", 2 * cacheStale, func() (int, error) { return 0, errors.New("vm down") }, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c cache[int]
			c.get("k", func() (int, error) { return 1, nil })
			ageEntry(&c, "k", tt.age)
			v, err := c.getFresh("k", tt.reload)
			if v != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("getFresh = %d, %v; want %d, error %t", v, err, tt.want, tt.wantErr)
			}
		})
	}
}

// An answer built from another cached answer (the VM list sorted by
// latency, from the latency map) is rebuilt from the new numbers when both
// are stale: one refresh of the outer one (as a warm pass makes) must not
// keep the outer answer built on the old inner one for another minute.
func TestNestedRefreshUsesNewNumbers(t *testing.T) {
	var inner, outer cache[int]
	var latency atomic.Int32 // what VictoriaMetrics says now
	latency.Store(1)
	innerLoad := func() (int, error) { return int(latency.Load()), nil }
	outerLoad := func() (int, error) {
		v, err := inner.getFresh("lat", innerLoad)
		return v * 10, err // the "sorted list" of the latency map
	}
	if v, _ := outer.get("sorted", outerLoad); v != 10 {
		t.Fatalf("first answer %d", v)
	}
	// Five minutes on: both stale, and the numbers have moved.
	ageEntry(&inner, "lat", 5*time.Minute)
	ageEntry(&outer, "sorted", 5*time.Minute)
	latency.Store(2)
	mark := refreshes.mark()
	if v, _ := outer.get("sorted", outerLoad); v != 10 {
		t.Fatalf("stale answer %d, want the old 10 at once", v)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := refreshes.wait(ctx, mark); err != nil {
		t.Fatal(err)
	}
	if v, _ := outer.get("sorted", outerLoad); v != 20 {
		t.Errorf("after one refresh: %d, want 20 (built from the new latency)", v)
	}
}

// A settings change drops the answers; a load that was running then was
// built on the old settings: its callers get it, but it is not kept, and
// the next request loads again.
func TestCacheResetDropsRunningLoad(t *testing.T) {
	var c cache[int]
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan int)
	go func() {
		v, _ := c.get("k", func() (int, error) { close(started); <-release; return 1, nil })
		done <- v
	}()
	<-started
	c.reset()
	var loads atomic.Int32
	newLoad := func() (int, error) { loads.Add(1); return 2, nil }
	if v, _ := c.get("k", newLoad); v != 2 {
		t.Errorf("after reset: %d, want a new load (2), not the running old one", v)
	}
	close(release)
	if v := <-done; v != 1 {
		t.Errorf("the caller of the old load got %d, want 1", v)
	}
	if v, _ := c.get("k", newLoad); v != 2 || loads.Load() != 1 {
		t.Errorf("kept %d after %d loads; want 2 kept from one load (the old load must not overwrite it)", v, loads.Load())
	}
}

// A settings change drops every answer that reads the thresholds (the slow
// VM set and the morning brief among them) and asks for a warm pass now.
func TestApplyConfigDropsThresholdAnswers(t *testing.T) {
	s := &Server{}
	s.slowCache.get("slow|x|", func() (*slowSet, error) { return &slowSet{}, nil })
	s.briefCache.get("12|x|", func() (*Brief, error) { return &Brief{}, nil })
	s.estateCache.get("estate|", func() (*Estate, error) { return &Estate{}, nil })
	// Thresholds and stale-after times are process-wide: apply the defaults
	// and put back what the other tests run with.
	old := *lim()
	defer SetThresholds(old)
	c := config.Config{}
	c.API.Thresholds = config.DefaultThresholds
	s.ApplyConfig(&c)
	for name, has := range map[string]bool{
		"slow VMs": s.slowCache.peek("slow|x|"), "brief": s.briefCache.peek("12|x|"), "estate": s.estateCache.peek("estate|"),
	} {
		if has {
			t.Errorf("%s answer kept after a settings change", name)
		}
	}
	select {
	case <-s.warmCh():
	default:
		t.Error("no warm pass asked for after a settings change")
	}
	s.warmSoon() // never blocks, even with one pending
	s.warmSoon()
}

// Warm runs a pass when asked (warmSoon), not only on a swap or the 5-minute mark.
func TestWarmSoonRunsAPass(t *testing.T) {
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	s := &Server{Snaps: snaps, inner: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/summary" {
			asked.Add(1)
		}
	})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Warm(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for asked.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	s.warmSoon()
	for asked.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := asked.Load(); n < 2 {
		t.Errorf("%d passes, want a second one after warmSoon", n)
	}
}

// The VM list sorted by latency keeps every VM after a background refresh.
// The refresh used to read the request's filter after the request had
// narrowed it to its own page's names, so the cached order shrank to that
// page (Total 100, then a handful) until the next topology swap.
func TestVMSortRefreshKeepsEveryVM(t *testing.T) {
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	ref, err := snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	all, err := ref.Snap.VMKeys(context.Background(), topology.VMFilter{})
	ref.Release()
	if err != nil || len(all) < 3 {
		t.Fatalf("fixture VMs: %d, %v", len(all), err)
	}
	var slow atomic.Bool
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slow.Load() {
			time.Sleep(50 * time.Millisecond) // the refresh reads the filter after the request is done with it
		}
		var b strings.Builder
		b.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
		for i, k := range all {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"metric":{"vc":%q,"vm":%q},"values":[[%d,"%d"]]}`, k.VC, k.Name, time.Now().Unix(), i+1)
		}
		b.WriteString(`]}}`)
		w.Write([]byte(b.String()))
	}))
	defer vm.Close()
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := s.Handler()
	var page struct {
		Rows  []topology.VMRow
		Total int
	}
	if get(t, h, "/api/vms?sort=-lat&offset=0&limit=1", &page); page.Total != len(all) {
		t.Fatalf("first answer: Total %d, want %d", page.Total, len(all))
	}
	for _, c := range []interface{ age(time.Duration) }{&s.vmSortCache, &s.vmMetricCache} {
		c.age(2 * cacheTTL)
	}
	slow.Store(true)
	mark := refreshes.mark()
	get(t, h, "/api/vms?sort=-lat&offset=0&limit=1", &page) // stale: answered at once, refreshed behind
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := refreshes.wait(ctx, mark); err != nil {
		t.Fatal(err)
	}
	if get(t, h, "/api/vms?sort=-lat&offset=0&limit=1", &page); page.Total != len(all) {
		t.Errorf("after a refresh: Total %d, want every VM (%d)", page.Total, len(all))
	}
}
