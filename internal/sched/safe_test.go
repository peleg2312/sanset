package sched

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A job that panics (an odd source answer hitting a parser bug) fails its
// cycle; the schedule goes on and the process stays up. Before, the panic
// ended the collector process, and the standby, reading the same answer,
// ended the same way.
func TestEverySurvivesPanic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		Every(ctx, "t", 10*time.Millisecond, 0, nil, func(context.Context, time.Time) error {
			switch calls.Add(1) {
			case 1:
				var m map[string]int
				m["x"] = 1 // nil map write: panics
			case 3:
				cancel()
			}
			return nil
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Every stopped after the panic")
	}
	if calls.Load() < 3 {
		t.Fatalf("%d calls, want the schedule to go on after the panic", calls.Load())
	}
}

func TestRecover(t *testing.T) {
	err := Recover(func(context.Context, time.Time) error { panic("boom") })(context.Background(), time.Now())
	if !IsPanic(err) || err.Error() != "cycle panicked: boom" {
		t.Fatalf("got %v", err)
	}
	if err := Recover(func(context.Context, time.Time) error { return nil })(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	// A panicking cycle counts against the breaker like a failed one.
	b := &Breaker{Threshold: 1, Cooldown: time.Minute, MaxCooldown: time.Minute}
	b.Record(time.Unix(0, 0), err)
	if b.Allow(time.Unix(1, 0)) {
		t.Fatal("a panic must open the breaker like a failure")
	}
}

// The same job called from two places at once (first fetch at start and the
// scheduled tick) runs once; the second call is skipped.
func TestExclusive(t *testing.T) {
	var running, maxRunning, runs atomic.Int32
	release := make(chan struct{})
	job := Exclusive("t", func(context.Context, time.Time) error {
		n := running.Add(1)
		if n > maxRunning.Load() {
			maxRunning.Store(n)
		}
		runs.Add(1)
		<-release
		running.Add(-1)
		return nil
	})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); job(context.Background(), time.Now()) }()
	for running.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if err := job(context.Background(), time.Now()); err != nil { // skipped while the first runs
		t.Fatal(err)
	}
	close(release)
	wg.Wait()
	if runs.Load() != 1 || maxRunning.Load() != 1 {
		t.Fatalf("runs %d, at once %d; want 1, 1", runs.Load(), maxRunning.Load())
	}
	job(context.Background(), time.Now()) // free again afterwards
	if runs.Load() != 2 {
		t.Fatalf("runs %d after the first ended, want 2", runs.Load())
	}
}

// The first cycle at start (EveryFrom with now: a source just added or fixed)
// must survive a panic too; it ran without Recover and ended the process.
func TestEveryFromNowSurvivesPanic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		EveryFrom(ctx, "t", 10*time.Millisecond, 0, nil, func(context.Context, time.Time) error {
			if calls.Add(1) == 1 {
				var m map[string]int
				m["x"] = 1
			}
			if calls.Load() >= 3 {
				cancel()
			}
			return nil
		}, true)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("EveryFrom stopped after the first-cycle panic")
	}
}
