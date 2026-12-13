package sched

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

// PanicError is a cycle that panicked. Recover turns the panic into this
// error, so one source's odd answer (an index out of range, a nil map in a
// parser) fails that source's cycle instead of the whole collector process:
// the standby would take over, read the same answer, panic the same way, and
// both replicas would crash-loop with no source polled at all.
type PanicError struct {
	Value any
	Stack string
}

func (p *PanicError) Error() string { return fmt.Sprintf("cycle panicked: %v", p.Value) }

// IsPanic reports whether err is (or wraps) a PanicError.
func IsPanic(err error) bool {
	var p *PanicError
	return errors.As(err, &p)
}

// Recover wraps job so that a panic in it comes back as a *PanicError.
func Recover(job Job) Job {
	return func(ctx context.Context, now time.Time) (err error) {
		defer func() {
			if v := recover(); v != nil {
				err = &PanicError{Value: v, Stack: string(debug.Stack())}
			}
		}()
		return job(ctx, now)
	}
}

// Exclusive wraps job so that two calls never run at once: a call made while
// another is still running is skipped (nil error) and logged. A job that is
// also run outside its schedule (a first fetch at start next to the
// scheduled tick) would otherwise run twice in parallel: two full downloads
// from one source, and two writers of its files.
func Exclusive(name string, job Job) Job {
	var mu sync.Mutex
	return func(ctx context.Context, now time.Time) error {
		if !mu.TryLock() {
			slog.Warn("previous cycle still running; this one skipped", "job", name)
			return nil
		}
		defer mu.Unlock()
		return job(ctx, now)
	}
}

// CatchInto is deferred at the top of a worker goroutine (or a callback run
// in one) that parses a source's answer: a panic there is not caught by
// Recover, which only guards the cycle's own goroutine, and ends the whole
// process. It comes back as a *PanicError in *err (and a log line with the
// stack), so that batch fails like any other failed call.
func CatchInto(err *error) {
	if v := recover(); v != nil {
		pe := &PanicError{Value: v, Stack: string(debug.Stack())}
		slog.Error("worker panicked; its batch is counted as failed", "panic", pe.Value, "stack", pe.Stack)
		*err = pe
	}
}
