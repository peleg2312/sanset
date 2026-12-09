package sched

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// A panic in one source's parser must not take the process (and every other
// source) down: it is an error for that cycle, logged with its stack.
func TestRunJobRecoversPanic(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)

	err := runJob(context.Background(), "aria-vc1", func(context.Context, time.Time) error {
		var m map[string]int
		m["x"] = 1 // assignment to a nil map
		return nil
	}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "aria-vc1") || !strings.Contains(err.Error(), "panicked") {
		t.Fatalf("err = %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "cycle panicked") || !strings.Contains(out, "stack=") || !strings.Contains(out, "panic_test.go") {
		t.Fatalf("log lacks the panic and its stack:\n%s", out)
	}
	if err := runJob(context.Background(), "x", func(context.Context, time.Time) error { return nil }, time.Now()); err != nil {
		t.Fatal(err)
	}
}
