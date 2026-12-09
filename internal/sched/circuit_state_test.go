package sched

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// A breaker that opens tells OnState after the failing cycle and again for
// every cycle it then skips, and says closed once a cycle goes well.
func TestBreakerOnStateInEvery(t *testing.T) {
	var mu sync.Mutex
	var seen []bool
	br := &Breaker{Threshold: 1, Cooldown: 250 * time.Millisecond, MaxCooldown: time.Second,
		OnState: func(open bool, until time.Time) {
			mu.Lock()
			seen = append(seen, open)
			if open && until.IsZero() {
				t.Error("open without a time")
			}
			mu.Unlock()
		}}
	calls := 0
	job := func(ctx context.Context, now time.Time) error {
		calls++
		if calls == 1 {
			return errors.New("connection refused")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	Every(ctx, "t", 100*time.Millisecond, 0, br, job)
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 4 || !seen[0] || !seen[1] || seen[len(seen)-1] {
		t.Fatalf("want open (failed cycle), open (skipped cycles) ... then closed; got %v", seen)
	}
}
