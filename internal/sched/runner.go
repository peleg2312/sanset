package sched

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// PartialError marks a cycle that made progress but did not get everything
// (one array or category failed, some objects missing). It is logged and
// counted in pull metrics, but it does not count against the breaker: the
// source answered, and skipping whole cycles would lose the parts that work.
type PartialError struct{ Err error }

func (p *PartialError) Error() string { return "partial: " + p.Err.Error() }
func (p *PartialError) Unwrap() error { return p.Err }

// Partial wraps err as a PartialError; nil stays nil.
func Partial(err error) error {
	if err == nil {
		return nil
	}
	return &PartialError{Err: err}
}

// IsPartial reports whether err is (or wraps) a PartialError.
func IsPartial(err error) bool {
	var p *PartialError
	return errors.As(err, &p)
}

// Job is one source's cycle. It must return before ctx's deadline.
type Job func(ctx context.Context, now time.Time) error

// Every runs job aligned to the wall clock: at each interval boundary plus
// offset (so Aria runs at :00:30, :05:30 ...; Unisphere at :01:00, :06:00 ...).
// The cycle gets a deadline of 60% of the interval. A cycle never overlaps
// itself: a cycle that overruns makes the next tick be skipped, not queued.
// The breaker, if set, stops calling a failing source for a cool-down.
//
// The ticks handed to job only move forward. When the wall clock is set back
// (a VM time sync, chrony stepping a clock that was ahead), the next tick is
// the first one after the last tick already run, not the first one after the
// new clock: running ticks again would stamp a second, later-read value at a
// time that already has one. Counters (MDS, PowerFlex) would then go down
// and up again, which rate() reads as a reset, and state samples would be
// written twice per time. A clock set back by more than maxClockBack is
// followed instead (an hour without data is worse than one odd rate).
func Every(ctx context.Context, name string, interval, offset time.Duration, br *Breaker, job Job) {
	var last time.Time
	fails := 0
	for {
		now := wallNow()
		if !last.IsZero() && now.Before(last) {
			if back := last.Sub(now); back <= maxClockBack {
				slog.Warn("clock went back; waiting for it to pass the last cycle", "job", name, "last", last, "by", back.Round(time.Second))
				now = last
			} else {
				slog.Error("clock went back further than we wait; following it", "job", name, "last", last, "by", back.Round(time.Second))
			}
		}
		next := nextTick(now, interval, offset)
		t := time.NewTimer(next.Sub(wallNow()))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		last = next
		if br != nil && !br.Allow(next) {
			br.notify(next)
			slog.Warn("circuit open, skipping cycle", "job", name, "failures_in_a_row", br.fails, "retry_at", br.openUntil.UTC().Format(time.RFC3339))
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, interval*6/10)
		t0 := time.Now()
		err := Recover(job)(cctx, next)
		took := time.Since(t0).Round(time.Millisecond)
		cancel()
		if br != nil {
			before := br.openUntil
			br.Record(time.Now(), err)
			br.notify(time.Now())
			if br.openUntil.After(before) {
				slog.Error("circuit opened: source skipped until the cool-down ends", "job", name, "failures_in_a_row", br.fails,
					"cooldown", br.cur.String(), "retry_at", br.openUntil.UTC().Format(time.RFC3339), "err", err)
			}
		}
		var pe *PanicError
		switch {
		case err != nil && ctx.Err() == nil:
			fails++
			if errors.As(err, &pe) {
				slog.Error("cycle panicked", "job", name, "panic", pe.Value, "stack", pe.Stack, "failures_in_a_row", fails)
			} else if IsPartial(err) {
				slog.Warn("cycle partly failed", "job", name, "duration", took.String(), "deadline", (interval * 6 / 10).String(), "err", err)
			} else {
				slog.Error("cycle failed", "job", name, "duration", took.String(), "deadline", (interval * 6 / 10).String(), "failures_in_a_row", fails, "err", err)
			}
		case err == nil:
			if fails > 0 {
				slog.Info("cycle recovered", "job", name, "after_failed_cycles", fails, "duration", took.String())
			} else {
				slog.Debug("cycle ok", "job", name, "duration", took.String())
			}
			fails = 0
		}
	}
}

// maxClockBack is how far back a wall clock may be set for Every to wait for
// it rather than follow it.
const maxClockBack = 15 * time.Minute

// wallNow is the clock Every reads (tests move it).
var wallNow = time.Now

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

	// OnState, if set, is told after every cycle and every skipped cycle
	// whether the breaker is open and until when: a skipped cycle records
	// no pull metrics, so without it every pull gauge freezes at the last
	// failure and nothing says the source is paused on purpose.
	OnState func(open bool, until time.Time)

	fails     int
	openUntil time.Time
	cur       time.Duration
}

func (b *Breaker) notify(now time.Time) {
	if b.OnState != nil {
		b.OnState(now.Before(b.openUntil), b.openUntil)
	}
}

// Allow reports whether a call may go out at now.
func (b *Breaker) Allow(now time.Time) bool { return !now.Before(b.openUntil) }

// Record notes the result of a call. A partial error counts as success:
// only a cycle that got nothing (connection, auth, server errors) opens it.
func (b *Breaker) Record(now time.Time, err error) {
	if err == nil || IsPartial(err) {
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
