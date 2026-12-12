package sched

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestNextTick(t *testing.T) {
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		now    time.Time
		offset time.Duration
		want   time.Time
	}{
		{base, 30 * time.Second, base.Add(30 * time.Second)},
		{base.Add(31 * time.Second), 30 * time.Second, base.Add(5*time.Minute + 30*time.Second)},
		{base.Add(30 * time.Second), 30 * time.Second, base.Add(5*time.Minute + 30*time.Second)}, // strictly after
		{base.Add(2 * time.Minute), time.Minute, base.Add(6 * time.Minute)},
	}
	for _, tc := range tests {
		if got := nextTick(tc.now, 5*time.Minute, tc.offset); !got.Equal(tc.want) {
			t.Errorf("now %v offset %v: %v, want %v", tc.now, tc.offset, got, tc.want)
		}
	}
}

func TestBreaker(t *testing.T) {
	b := &Breaker{Threshold: 2, Cooldown: time.Minute, MaxCooldown: 3 * time.Minute}
	now := time.Unix(0, 0)
	fail := errors.New("x")
	b.Record(now, fail)
	if !b.Allow(now) {
		t.Fatal("open after 1 failure, threshold is 2")
	}
	b.Record(now, fail)
	if b.Allow(now.Add(59*time.Second)) || !b.Allow(now.Add(time.Minute)) {
		t.Fatal("want open for exactly 1m")
	}
	b.Record(now, fail) // reopen: 2m
	b.Record(now, fail) // 4m capped to 3m
	if b.Allow(now.Add(170*time.Second)) || !b.Allow(now.Add(3*time.Minute)) {
		t.Fatal("want cooldown capped at 3m")
	}
	b.Record(now, nil)
	b.Record(now, fail)
	if !b.Allow(now.Add(3 * time.Minute)) {
		t.Fatal("success should reset the count")
	}
}

func TestBreakerIgnoresPartial(t *testing.T) {
	fail := errors.New("connection refused")
	tests := []struct {
		name     string
		errs     []error
		wantOpen bool
	}{
		{"three hard failures open", []error{fail, fail, fail}, true},
		{"three partial never open", []error{Partial(fail), Partial(fail), Partial(fail)}, false},
		{"wrapped partial counts as partial", []error{fmt.Errorf("x: %w", Partial(fail)), fail, fail}, false},
		{"partial resets the count", []error{fail, fail, Partial(fail), fail}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := &Breaker{Threshold: 3, Cooldown: time.Minute, MaxCooldown: time.Hour}
			now := time.Unix(0, 0)
			for _, e := range tc.errs {
				b.Record(now, e)
			}
			if open := !b.Allow(now); open != tc.wantOpen {
				t.Fatalf("open = %v, want %v", open, tc.wantOpen)
			}
		})
	}
	if Partial(nil) != nil || IsPartial(nil) || IsPartial(fail) || !IsPartial(Partial(fail)) {
		t.Fatal("Partial/IsPartial basics")
	}
}

// TestEveryClockBack sets the wall clock back mid-run: the ticks handed to
// the job must keep moving forward (a tick run twice writes a second value
// at a time that already has one), and a step past maxClockBack is followed.
func TestEveryClockBack(t *testing.T) {
	const interval = 20 * time.Millisecond
	tests := []struct {
		name      string
		back      time.Duration
		wantAhead bool // every tick after the step is later than every tick before it
	}{
		{"three intervals back: waits", 3 * interval, true},
		{"past maxClockBack: follows the clock", maxClockBack + 10*interval, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var skew atomic.Int64
			wallNow = func() time.Time { return time.Now().Add(-time.Duration(skew.Load())) }
			defer func() { wallNow = time.Now }()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var ticks []time.Time // written by the job goroutine only, read after done
			const stepAfter = 3
			done := make(chan struct{})
			go func() {
				defer close(done)
				Every(ctx, "t", interval, 0, nil, func(_ context.Context, now time.Time) error {
					ticks = append(ticks, now)
					switch len(ticks) {
					case stepAfter:
						skew.Store(int64(tc.back))
					case 2 * stepAfter:
						cancel()
					}
					return nil
				})
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("Every did not come back after the clock step")
			}
			before := ticks[stepAfter-1]
			ahead := true
			for _, tk := range ticks[stepAfter:] {
				ahead = ahead && tk.After(before)
			}
			if ahead != tc.wantAhead {
				t.Errorf("ticks %v (clock back %v after tick %d): all later = %v, want %v", ticks, tc.back, stepAfter, ahead, tc.wantAhead)
			}
		})
	}
}

// A cycle cut off because its source was removed is not a failure of the source.
func TestCancelledCycleDoesNotCountForBreaker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	opened := false
	br := &Breaker{Threshold: 1, Cooldown: time.Minute, MaxCooldown: time.Hour, OnChange: func(time.Time, int) { opened = true }}
	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		EveryFrom(ctx, "x", time.Hour, 0, br, func(c context.Context, _ time.Time) error {
			close(started)
			<-c.Done()
			return c.Err()
		}, true)
	}()
	<-started
	cancel()
	<-done
	if opened || br.Fails() != 0 {
		t.Errorf("breaker opened=%v fails=%d after the source was stopped", opened, br.Fails())
	}
}

// An hourly source's cooldown is its interval (1 h), above MaxCooldown (30 min):
// the second opening used to shrink it to 30 min.
func TestBreakerCooldownNeverShrinks(t *testing.T) {
	b := &Breaker{Threshold: 1, Cooldown: time.Hour, MaxCooldown: 30 * time.Minute}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var prev time.Duration
	for i := 0; i < 4; i++ {
		b.Record(now, errors.New("down"))
		d := b.OpenUntil().Sub(now)
		if d < prev || d < time.Hour {
			t.Fatalf("opening %d: cooldown %v after %v, want it never below 1h", i, d, prev)
		}
		prev = d
	}
}
