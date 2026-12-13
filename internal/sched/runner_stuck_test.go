package sched

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A job that ignores its context and never returns used to stop its source
// with nothing logged or exported.
func TestStuckCycleIsReported(t *testing.T) {
	old := stuckGrace
	stuckGrace = 20 * time.Millisecond
	defer func() { stuckGrace = old }()
	var got atomic.Int64
	OnStuck = func(job string, over time.Duration) { got.Store(int64(over) + 1) }
	defer func() { OnStuck = nil }()
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		_ = runWatched("x", 10*time.Millisecond, func(context.Context, time.Time) error { <-release; return nil }, context.Background(), time.Now())
		close(done)
	}()
	time.Sleep(150 * time.Millisecond)
	if got.Load() == 0 {
		t.Fatal("a cycle past its deadline was not reported as stuck")
	}
	close(release)
	<-done
	if got.Load() != 1 { // reset to 0 (+1 in the test's encoding)
		t.Fatalf("stuck not cleared after return: %d", got.Load())
	}
}

// A worker that panics must come back as an error, not end the process.
func TestCatchIntoTurnsPanicIntoError(t *testing.T) {
	var short []int
	err := func() (err error) {
		defer CatchInto(&err)
		_ = short[3]
		return nil
	}()
	if !IsPanic(err) {
		t.Fatalf("want a PanicError, got %v", err)
	}
}
