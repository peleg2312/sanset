package sim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// vm-write-429: vmauth's concurrency limit refuses every other write; the
// collector's writer waits (Retry-After) and sends again: nothing is lost.
func TestVMWrite429NothingLost(t *testing.T) {
	px, up := vmProxy(t, FaultVMWrite429)
	w := &metrics.Writer{URL: px.URL + "/api/v1/import/prometheus", BatchSize: 10}
	ss := make([]metrics.Sample, 30)
	for i := range ss {
		ss[i] = metrics.NewSample("m", float64(i), time.Unix(int64(i), 0))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := w.Write(ctx, ss); err != nil {
		t.Fatal(err)
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.lines != 30 {
		t.Fatalf("stored %d lines, want 30", up.lines)
	}
}

// vm-read-401: every query says to check the credentials.
func TestVMRead401(t *testing.T) {
	px, _ := vmProxy(t, FaultVMRead401)
	_, err := (&metrics.VMClient{URL: px.URL}).QueryRange(context.Background(), "up", time.Unix(0, 0), time.Unix(60, 0), time.Minute)
	if err == nil || !strings.Contains(err.Error(), "username and password") {
		t.Fatalf("err %v", err)
	}
}
