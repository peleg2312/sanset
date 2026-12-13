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
	EveryFrom(ctx, name, interval, offset, br, job, false)
}

// EveryFrom is Every that, with now, first runs one cycle at once (a source
// whose password or CA was just fixed, or just added: the person who fixed
// it sees the result now, not an hour later). It runs in the same loop, so
// it never overlaps the scheduled cycles.
func EveryFrom(ctx context.Context, name string, interval, offset time.Duration, br *Breaker, job Job, now bool) {
	var last time.Time
	var fl failLog
	skipping := false // the breaker's skip is logged once per open period
	deadline := interval * 6 / 10
	record := func(err error, took time.Duration) {
		// A cycle stopped by its owner (source removed or changed, leadership
		// lost) failed because it was cut off: counting it opened the breaker
		// of a source that is gone, and its "breaker open" series came back
		// after the source's metrics were dropped.
		if br != nil && ctx.Err() == nil {
			before := br.openUntil
			br.Record(time.Now(), err)
			if br.openUntil.After(before) {
				slog.Error("circuit opened: source skipped until the cool-down ends", "job", name, "failures_in_a_row", br.fails,
					"cooldown", br.cur.String(), "retry_at", br.openUntil.UTC().Format(time.RFC3339), "err", err)
			}
		}
		if ctx.Err() == nil {
			var pe *PanicError
			if errors.As(err, &pe) {
				slog.Error("cycle panicked", "job", name, "panic", pe.Value, "stack", pe.Stack)
			}
			fl.log(name, err, time.Now(), took, deadline)
		}
	}
	if now {
		cctx, cancel := context.WithTimeout(ctx, deadline)
		t0 := time.Now()
		err := runWatched(name, deadline, Recover(job), cctx, wallNow())
		cancel()
		record(err, time.Since(t0).Round(time.Millisecond))
	}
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
			if !skipping {
				slog.Warn("circuit open, skipping cycles", "job", name, "failures_in_a_row", br.Fails(), "retry_at", br.OpenUntil().UTC().Format(time.RFC3339))
			}
			skipping = true
			continue
		}
		skipping = false
		cctx, cancel := context.WithTimeout(ctx, deadline)
		t0 := time.Now()
		err := runWatched(name, deadline, Recover(job), cctx, next)
		took := time.Since(t0).Round(time.Millisecond)
		cancel()
		record(err, took)
	}
}

// failLog keeps a failing job from writing the same error line every cycle
// (every 30 s for some jobs): the first failure, a changed error and the
// recovery are logged at once; the same error again only once an hour, with
// how many cycles it has failed since.
type failLog struct {
	key    string // the last error with its digits taken out
	since  time.Time
	n      int // failed cycles in a row
	logged time.Time
}

// failRepeatEvery is how often an unchanged error is logged again.
const failRepeatEvery = time.Hour

func (f *failLog) log(name string, err error, now time.Time, took, deadline time.Duration) {
	if err == nil {
		if f.n > 0 {
			slog.Info("cycle succeeded again", "job", name, "failed_cycles", f.n, "failing_for", now.Sub(f.since).Round(time.Second).String(), "duration", took.String())
		}
		*f = failLog{}
		return
	}
	if f.n == 0 {
		f.since = now
	}
	f.n++
	k := errKey(err)
	if k == f.key && now.Sub(f.logged) < failRepeatEvery {
		return
	}
	attrs := []any{"job", name, "err", err, "duration", took.String(), "deadline", deadline.String()}
	if f.n > 1 {
		attrs = append(attrs, "failed_cycles", f.n, "failing_for", now.Sub(f.since).Round(time.Second).String())
	}
	if IsPartial(err) {
		slog.Warn("cycle partly failed", attrs...)
	} else {
		slog.Error("cycle failed", attrs...)
	}
	f.key, f.logged = k, now
}

// errKey is an error's text without digits, so "took 3.2s" and "took 4.1s"
// or a changing port number count as the same error.
func errKey(err error) string {
	b := []byte(err.Error())
	out := b[:0]
	for _, c := range b {
		if c < '0' || c > '9' {
			out = append(out, c)
		}
	}
	return string(out)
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

	// OnChange, when set, is told each time the breaker opens (until is
	// when it lets a call out again) and when a success closes it (zero
	// until), so the reason a source is not polled can be shown.
	OnChange func(until time.Time, fails int)

	fails     int
	openUntil time.Time
	cur       time.Duration
}

// OpenUntil is when the breaker lets the next call out (zero: closed).
func (b *Breaker) OpenUntil() time.Time { return b.openUntil }

// Fails is the number of failed cycles in a row.
func (b *Breaker) Fails() int { return b.fails }

// Allow reports whether a call may go out at now.
func (b *Breaker) Allow(now time.Time) bool { return !now.Before(b.openUntil) }

// Record notes the result of a call. A partial error counts as success:
// only a cycle that got nothing (connection, auth, server errors) opens it.
func (b *Breaker) Record(now time.Time, err error) {
	if err == nil || IsPartial(err) {
		wasOpen := !b.openUntil.IsZero()
		b.fails, b.cur, b.openUntil = 0, 0, time.Time{}
		if wasOpen && b.OnChange != nil {
			b.OnChange(time.Time{}, 0)
		}
		return
	}
	b.fails++
	if b.fails < b.Threshold {
		return
	}
	if b.cur == 0 {
		b.cur = b.Cooldown
	} else {
		// A cooldown that starts above MaxCooldown (an hourly job: its
		// cooldown is its interval) never shrinks on the next failure.
		b.cur = min(b.cur*2, max(b.MaxCooldown, b.Cooldown))
	}
	b.openUntil = now.Add(b.cur)
	if b.OnChange != nil {
		b.OnChange(b.openUntil, b.fails)
	}
}

// OnStuck, if set, is told how long a cycle has run past its deadline
// (running > 0) and, once it returns, 0. Every runs a job in its own loop, so
// a job that ignores its context and never returns stops that source for
// good with no failure to log: nothing else says so.
var OnStuck func(job string, overrun time.Duration)

// stuckGrace is how long past its deadline a cycle may run before it is
// called stuck (a cycle normally returns within moments of its deadline).
var stuckGrace = time.Minute

// runWatched runs job and, while it is still running stuckGrace after its
// deadline, logs it (error, then every 10 minutes) and reports it to OnStuck.
func runWatched(name string, deadline time.Duration, job Job, ctx context.Context, now time.Time) error {
	done := make(chan struct{})
	t0 := time.Now()
	go func() {
		t := time.NewTimer(deadline + stuckGrace)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			over := time.Since(t0) - deadline
			slog.Error("cycle stuck: still running long after its deadline; this source gets no new cycles until it returns",
				"job", name, "running", time.Since(t0).Round(time.Second).String(), "deadline", deadline.String())
			if OnStuck != nil {
				OnStuck(name, over)
			}
			t.Reset(10 * time.Minute)
		}
	}()
	err := job(ctx, now)
	close(done)
	if OnStuck != nil && time.Since(t0) > deadline+stuckGrace {
		OnStuck(name, 0)
	}
	return err
}
