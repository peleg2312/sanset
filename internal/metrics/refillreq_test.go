package metrics

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestAskRefillKeepsEarliest(t *testing.T) {
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	var p atomic.Pointer[time.Time]
	for _, d := range []time.Duration{10, 5, 20, 0, 30} {
		AskRefill(&p, base.Add(d*time.Minute))
	}
	if got := p.Load(); got == nil || !got.Equal(base) {
		t.Fatalf("kept %v, want %v", got, base)
	}
	if p.Swap(nil) == nil || p.Load() != nil {
		t.Fatal("taken request not cleared")
	}
	AskRefill(&p, base.Add(time.Hour))
	if got := p.Load(); got == nil || !got.Equal(base.Add(time.Hour)) {
		t.Fatalf("after take: %v", got)
	}
}
