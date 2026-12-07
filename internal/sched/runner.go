package sched

import (
	"context"
	"log/slog"
	"time"
)

// Job is one source's cycle. It must return before ctx's deadline.
type Job func(ctx context.Context, now time.Time) error

// Every runs job aligned to the wall clock: at each interval boundary plus
// offset (so Aria runs at :00:30, :05:30 ...; Unisphere at :01:00, :06:00 ...).
// The cycle gets a deadline of 60% of the interval. A cycle never overlaps
// itself: a cycle that overruns makes the next tick be skipped, not queued.
// The breaker, if set, stops calling a failing source for a cool-down.
func Every(ctx context.Context, name string, interval, offset time.Duration, br *Breaker, job Job) {
	for {
		next := nextTick(time.Now(), interval, offset)
		t := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if br != nil && !br.Allow(next) {
			slog.Warn("circuit open, skipping cycle", "job", name)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, interval*6/10)
		err := job(cctx, next)
		cancel()
		if br != nil {
			br.Record(time.Now(), err)
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("cycle failed", "job", name, "err", err)
		}
	}
}

// nextTick is the first boundary+offset strictly after now.
func nextTick(now time.Time, interval, offset time.Duration) time.Time {
	t := now.Truncate(interval).Add(offset)
	for !t.After(now) {
		t = t.Add(interval)
	}
	return t
}

// Breaker opens after Threshold consecutive failures and stays open for
// Cooldown, doubling each time it reopens, up to MaxCooldown.
type Breaker struct {
	Threshold   int
	Cooldown    time.Duration
	MaxCooldown time.Duration

	fails     int
	openUntil time.Time
	cur       time.Duration
}

// Allow reports whether a call may go out at now.
func (b *Breaker) Allow(now time.Time) bool { return !now.Before(b.openUntil) }

// Record notes the result of a call.
func (b *Breaker) Record(now time.Time, err error) {
	if err == nil {
		b.fails, b.cur = 0, 0
		return
	}
	b.fails++
	if b.fails < b.Threshold {
		return
	}
	if b.cur == 0 {
		b.cur = b.Cooldown
	} else {
		b.cur = min(b.cur*2, b.MaxCooldown)
	}
	b.openUntil = now.Add(b.cur)
}
