package metrics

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

type flakySink struct {
	mu   sync.Mutex
	fail bool
	n    int
}

func (f *flakySink) Write(context.Context, []Sample) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if f.fail {
		return errors.New("metrics write to vm01:8428: HTTP 401: Unauthorized")
	}
	return nil
}

func (f *flakySink) count() int { f.mu.Lock(); defer f.mu.Unlock(); return f.n }

// A down external target logs once per teeLogEvery with the count, not one
// line per batch, and says when it works again.
func TestTeeExtraLogsOncePerInterval(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&buf, &mu}, nil)))
	defer slog.SetDefault(old)
	sink := &flakySink{fail: true}
	a := newAsync(sink, "vm01", 64)
	defer a.stop()
	for range 50 {
		a.push([]Sample{NewSample("x", 1, time.Now())})
	}
	waitFor(t, func() bool { return sink.count() >= 50 })
	sink.mu.Lock()
	sink.fail = false
	sink.mu.Unlock()
	a.push([]Sample{NewSample("x", 1, time.Now())})
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return strings.Contains(buf.String(), "works again") })
	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if n := strings.Count(out, "external VictoriaMetrics write\""); n != 1 {
		t.Fatalf("%d failure lines, want 1:\n%s", n, out)
	}
	if !strings.Contains(out, "failed_batches_since_last_log=49") || !strings.Contains(out, "HTTP 401") {
		t.Fatalf("log:\n%s", out)
	}
}

type lockedWriter struct {
	b  *bytes.Buffer
	mu *sync.Mutex
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}
