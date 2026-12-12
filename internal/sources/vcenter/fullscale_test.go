package vcenter

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

// The whole site (36,180 VMs, 2,540 hosts, 14 vCenters) against the fake
// vCenters, counted by sansim's meter: the first cycle (full inventory and
// numbers) and a steady cycle (changes and numbers) of every vCenter at
// once must end inside the cycle deadline (60% of 5 minutes) and stay
// within the calls computed in docs/vcenter.md (bytes are wire bytes:
// the fake compresses as vCenter does when asked for gzip).
//
//	SANSET_BIG=1 go test ./internal/sources/vcenter -run FullScale -v
func TestFullScale(t *testing.T) {
	if os.Getenv("SANSET_BIG") == "" {
		t.Skip("SANSET_BIG=1 runs the full-scale vCenter test (about a minute)")
	}
	e := sim.New(sim.Full, 1)
	meter := sim.NewMeter()
	var skew atomic.Int64 // the fakes' clock runs ahead for the steady cycle
	clock := func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
	cols := make([]*Collector, e.Scale.VCenters)
	for i := range cols {
		name := fmt.Sprintf("vcenter-%02d", i+1)
		srv := httptest.NewTLSServer(meter.Wrap(name, e.VCenterAt(i, clock)))
		defer srv.Close()
		src := simSource(t, name, srv.URL)
		src.Budget.MaxCallsPerSecond = 5 // the default
		cl, err := New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		cols[i] = NewCollector(cl)
		cols[i].Dir = t.TempDir()
	}
	deadline := 3 * time.Minute
	run := func(now time.Time, label string) {
		var wg sync.WaitGroup
		t0 := time.Now()
		var mu sync.Mutex
		var worst time.Duration
		samples := 0
		for _, col := range cols {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), deadline)
				defer cancel()
				r, err := col.Cycle(ctx, now)
				if err != nil {
					t.Errorf("%s %s: %v", label, col.c.src.Name, err)
					return
				}
				r.Commit()
				mu.Lock()
				worst = max(worst, r.Pull.Duration)
				samples += len(r.Samples)
				mu.Unlock()
			}()
		}
		wg.Wait()
		t.Logf("%s: all 14 vCenters in %v (slowest %v), %d samples", label, time.Since(t0).Round(time.Millisecond), worst.Round(time.Millisecond), samples)
		if worst > deadline {
			t.Errorf("%s: slowest cycle %v over the deadline %v", label, worst, deadline)
		}
	}
	now := time.Now()
	run(now, "first cycle")
	first := meter.Report(true)
	meter.Reset()
	skew.Store(int64(5 * time.Minute))
	run(now.Add(5*time.Minute), "steady cycle")
	steady := meter.Report(true)
	var maxSteady, maxFirst int64
	for i, r := range steady {
		maxFirst = max(maxFirst, first[i].Calls)
		t.Logf("%s: first cycle %d calls (%d logins, %d KB out, %d KB in), steady cycle %d calls (%d KB out, %d KB in), max %d at once; first %v; steady %v",
			r.Source, first[i].Calls, first[i].Logins, first[i].BytesOut>>10, first[i].BytesIn>>10, r.Calls, r.BytesOut>>10, r.BytesIn>>10, r.MaxConcurrent, first[i].TopPaths, r.TopPaths)
		maxSteady = max(maxSteady, r.Calls)
		if r.MaxConcurrent > 1 {
			t.Errorf("%s: %d calls at once in the steady cycle, want one at a time", r.Source, r.MaxConcurrent)
		}
		if r.Logins != 0 {
			t.Errorf("%s: %d logins in the steady cycle (one session, reused)", r.Source, r.Logins)
		}
	}
	// docs/vcenter.md: 14-15 calls per vCenter per steady 5-minute cycle
	// (2 WaitForUpdatesEx + 11-12 QueryPerf of up to 250 entities, one at a
	// time, + 1 QueryEvents; 13-14 with vcenter.events off), 35-37 on the first.
	if maxSteady > 17 {
		t.Errorf("busiest vCenter: %d calls in a steady cycle, budget 17", maxSteady)
	}
	if maxFirst > 41 {
		t.Errorf("busiest vCenter: %d calls in the first cycle, budget 41", maxFirst)
	}
}
