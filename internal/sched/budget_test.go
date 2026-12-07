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
