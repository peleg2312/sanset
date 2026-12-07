// Package sched holds the per-source load controls: call budgets now;
// staggering, leader election, singleflight and circuit breaking come in step 2.
package sched

import (
	"context"
	"sync"
	"time"
)

// Budget limits one source to MaxSessions concurrent calls and a steady
// calls-per-second rate (token bucket, burst 1 so calls are spread evenly).
type Budget struct {
	sessions chan struct{}

	mu       sync.Mutex
	interval time.Duration
	next     time.Time
	now      func() time.Time
}

// NewBudget returns a budget. maxSessions < 1 is treated as 1.
func NewBudget(maxSessions int, callsPerSecond float64) *Budget {
	if maxSessions < 1 {
		maxSessions = 1
	}
	b := &Budget{sessions: make(chan struct{}, maxSessions), now: time.Now}
	if callsPerSecond > 0 {
		b.interval = time.Duration(float64(time.Second) / callsPerSecond)
	}
	return b
}

// Acquire waits for a session slot and a rate token. Call the returned
// release when the call (including reading its body) is done.
func (b *Budget) Acquire(ctx context.Context) (release func(), err error) {
	select {
	case b.sessions <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release = func() { <-b.sessions }

	if wait := b.reserve(); wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			release()
			return nil, ctx.Err()
		}
	}
	return release, nil
}

// reserve books the next free slot on the rate line and returns how long to wait for it.
func (b *Budget) reserve() time.Duration {
	if b.interval == 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if b.next.Before(now) {
		b.next = now
	}
	wait := b.next.Sub(now)
	b.next = b.next.Add(b.interval)
	return wait
}
