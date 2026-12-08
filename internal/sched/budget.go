// Package sched holds the per-source load controls: call budgets, the
// source-wide slow-down after the source says it is busy, wall-clock
// staggering, leader election and the circuit breaker (docs/source-load.md).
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
	// slowUntil: after the source answered 429 or 503, every call of this
	// source (every worker, on-demand reads too) goes at 1/slowBy of the
	// rate until then. Each new busy answer inside the window halves the
	// rate again (down to 1/MaxSlowBy) and pushes the window out.
	slowUntil time.Time
	slowBy    int
	slowed    int64 // times Slow was called
}

// MaxSlowBy is the most a source is slowed: 1/8 of its configured rate.
const MaxSlowBy = 8

// SlowFor is how long a source stays slowed after it last said it is busy.
const SlowFor = 5 * time.Minute

// MinPause is the least a busy answer pauses the whole source when it gives
// no Retry-After.
const MinPause = 2 * time.Second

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

// Slow is called when the source answers 429 (too many requests) or 503
// (busy): no call of this source starts before pause has passed, and for
// SlowFor after that calls go at half the configured rate; each further busy
// answer in that time halves it again, down to 1/MaxSlowBy. One worker's
// busy answer slows all of them; retries alone would let the others keep going.
func (b *Budget) Slow(pause time.Duration) {
	pause = max(pause, MinPause)
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if at := now.Add(pause); b.next.Before(at) {
		b.next = at
	}
	if now.Before(b.slowUntil) {
		b.slowBy = min(b.slowBy*2, MaxSlowBy)
	} else {
		b.slowBy = 2
	}
	b.slowUntil = now.Add(pause + SlowFor)
	b.slowed++
}

// BudgetState is what Settings and the metrics show for one budget.
type BudgetState struct {
	Sessions       int
	CallsPerSecond float64 // configured; 0 = no rate cap
	InUse          int     // calls in flight now
	SlowedUntil    time.Time
	SlowBy         int   // the rate is divided by this until SlowedUntil
	Slowed         int64 // busy answers since start
}

// State reports the budget's limits and current use.
func (b *Budget) State() BudgetState {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := BudgetState{Sessions: cap(b.sessions), InUse: len(b.sessions), Slowed: b.slowed}
	if b.interval > 0 {
		st.CallsPerSecond = float64(time.Second) / float64(b.interval)
	}
	if b.slowUntil.After(b.now()) {
		st.SlowedUntil, st.SlowBy = b.slowUntil, b.slowBy
	}
	return st
}

// reserve books the next free slot on the rate line and returns how long to wait for it.
func (b *Budget) reserve() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if b.interval == 0 { // no rate cap: only a pause after a busy answer holds calls
		return max(b.next.Sub(now), 0)
	}
	if b.next.Before(now) {
		b.next = now
	}
	wait := b.next.Sub(now)
	step := b.interval
	if now.Before(b.slowUntil) {
		step *= time.Duration(b.slowBy)
	}
	b.next = b.next.Add(step)
	return wait
}
