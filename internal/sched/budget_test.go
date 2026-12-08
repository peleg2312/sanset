package sched

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBudgetCapsSessions(t *testing.T) {
	b := NewBudget(2, 0)
	var cur, peak int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := b.Acquire(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			n := atomic.AddInt32(&cur, 1)
			for {
				p := atomic.LoadInt32(&peak)
				if n <= p || atomic.CompareAndSwapInt32(&peak, p, n) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			atomic.AddInt32(&cur, -1)
			rel()
		}()
	}
	wg.Wait()
	if peak > 2 {
		t.Fatalf("peak concurrency %d, want <= 2", peak)
	}
}

func TestBudgetSpacesCalls(t *testing.T) {
	tests := []struct {
		rate  float64
		calls int
		want  []time.Duration
	}{
		{rate: 10, calls: 3, want: []time.Duration{0, 100 * time.Millisecond, 200 * time.Millisecond}},
		{rate: 0, calls: 2, want: []time.Duration{0, 0}},
	}
	for _, tc := range tests {
		b := NewBudget(1, tc.rate)
		fixed := time.Unix(0, 0)
		b.now = func() time.Time { return fixed }
		for i := 0; i < tc.calls; i++ {
			if got := b.reserve(); got != tc.want[i] {
				t.Errorf("rate %v call %d: wait %v, want %v", tc.rate, i, got, tc.want[i])
			}
		}
	}
}

func TestBudgetHonoursContext(t *testing.T) {
	b := NewBudget(1, 0)
	rel, _ := b.Acquire(context.Background())
	defer rel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := b.Acquire(ctx); err == nil {
		t.Fatal("expected context error while the only session is held")
	}
}

func TestBudgetSlowPausesAndHalvesRate(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBudget(4, 10) // 100 ms apart
	b.now = func() time.Time { return now }
	if w := b.reserve(); w != 0 {
		t.Fatalf("first call waits %v", w)
	}
	b.Slow(3 * time.Second)
	if w := b.reserve(); w != 3*time.Second {
		t.Fatalf("after Slow(3s) the next call waits %v, want 3s", w)
	}
	// While slowed, calls are 200 ms apart instead of 100 ms.
	if w := b.reserve(); w != 3*time.Second+200*time.Millisecond {
		t.Fatalf("second call while slowed waits %v, want 3.2s", w)
	}
	st := b.State()
	if st.Slowed != 1 || st.SlowedUntil.IsZero() || st.CallsPerSecond != 10 || st.Sessions != 4 {
		t.Fatalf("state %+v", st)
	}
	// After the slow window the normal rate is back.
	now = now.Add(3*time.Second + SlowFor + time.Minute)
	b.reserve()
	if w := b.reserve(); w != 100*time.Millisecond {
		t.Fatalf("after the window calls wait %v, want 100ms", w)
	}
	if !b.State().SlowedUntil.IsZero() {
		t.Fatal("still marked slowed")
	}
}

func TestBudgetSlowWithoutRateCap(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBudget(1, 0)
	b.now = func() time.Time { return now }
	b.Slow(0)
	if w := b.reserve(); w != MinPause {
		t.Fatalf("uncapped budget after Slow(0) waits %v, want %v", w, MinPause)
	}
}

func TestBudgetSlowCompounds(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBudget(1, 10) // 100 ms apart
	b.now = func() time.Time { return now }
	for i, want := range []int{2, 4, 8, 8} {
		b.Slow(0)
		if got := b.State().SlowBy; got != want {
			t.Fatalf("busy answer %d: slowed by %d, want %d", i+1, got, want)
		}
	}
	now = now.Add(time.Hour)
	b.Slow(0)
	if got := b.State().SlowBy; got != 2 {
		t.Fatalf("a busy answer after the window starts again at 2, got %d", got)
	}
}
