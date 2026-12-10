package sched

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// A source failing the same way every cycle writes one line, then one an
// hour; a new error and the recovery are logged at once.
func TestFailLogQuiet(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	var f failLog
	t0 := time.Unix(0, 0)
	refused := func(port int) error {
		return errors.New("dial tcp 10.0.0.1:" + strings.Repeat("4", port) + ": connect: connection refused")
	}
	for i := range 12 { // one hour of 5-minute cycles
		f.log("aria-1", refused(1+i%3), t0.Add(time.Duration(i)*5*time.Minute), 0, 0)
	}
	if n := strings.Count(buf.String(), "cycle failed"); n != 1 {
		t.Fatalf("12 identical failures: %d lines, want 1:\n%s", n, buf.String())
	}
	f.log("aria-1", refused(1), t0.Add(time.Hour), 0, 0)
	if n := strings.Count(buf.String(), "cycle failed"); n != 2 {
		t.Fatalf("after an hour: %d lines, want 2", n)
	}
	if !strings.Contains(buf.String(), "failed_cycles=13") {
		t.Errorf("repeat line should say how many cycles failed:\n%s", buf.String())
	}
	f.log("aria-1", errors.New("HTTP 401"), t0.Add(65*time.Minute), 0, 0)
	if n := strings.Count(buf.String(), "cycle failed"); n != 3 {
		t.Fatalf("a new error is logged at once: %d lines", n)
	}
	f.log("aria-1", Partial(errors.New("HTTP 401")), t0.Add(70*time.Minute), 0, 0)
	if !strings.Contains(buf.String(), "cycle partly failed") {
		t.Error("a partial cycle is a new kind of failure")
	}
	f.log("aria-1", nil, t0.Add(75*time.Minute), 0, 0)
	if !strings.Contains(buf.String(), "cycle succeeded again") {
		t.Error("recovery not logged")
	}
	buf.Reset()
	f.log("aria-1", nil, t0.Add(80*time.Minute), 0, 0)
	if buf.Len() != 0 {
		t.Errorf("a success after a success logs nothing: %s", buf.String())
	}
}

func TestBreakerOnChange(t *testing.T) {
	var got []time.Time
	b := &Breaker{Threshold: 2, Cooldown: time.Minute, MaxCooldown: time.Hour, OnChange: func(u time.Time, _ int) { got = append(got, u) }}
	now := time.Unix(1000, 0)
	b.Record(now, errors.New("x"))
	b.Record(now, errors.New("x"))
	b.Record(now.Add(2*time.Minute), nil)
	b.Record(now.Add(3*time.Minute), nil)
	if len(got) != 2 || !got[0].Equal(now.Add(time.Minute)) || !got[1].IsZero() {
		t.Fatalf("want open then closed once, got %v", got)
	}
}

// EveryFrom with now runs one cycle at once, then waits for the grid.
func TestEveryFromNow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	runs := 0
	EveryFrom(ctx, "x", time.Hour, 0, nil, func(context.Context, time.Time) error { runs++; return nil }, true)
	if runs != 1 {
		t.Fatalf("%d runs, want 1 at once and none until the next hour", runs)
	}
}
