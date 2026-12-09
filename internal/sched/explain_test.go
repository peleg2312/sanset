package sched

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type explainedErr struct{ error }

func (e explainedErr) LogAttrs() []any { return []any{"host", "u1:8443", "hint", "check the port"} }

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// "cycle failed" carries what the job's error explains (host, hint).
func TestEveryLogsExplainedError(t *testing.T) {
	var buf syncBuf
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Every(ctx, "src", 20*time.Millisecond, 0, nil, func(context.Context, time.Time) error {
			return explainedErr{errors.New("connection refused")}
		})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(buf.String(), "cycle failed") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if s := buf.String(); !strings.Contains(s, "host=u1:8443") || !strings.Contains(s, `hint="check the port"`) {
		t.Fatalf("log: %s", s)
	}
}
