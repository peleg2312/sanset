package api

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// failPF answers every query except PowerFlex's.
type failPF struct{}

func (failPF) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]Series, error) {
	if strings.Contains(q, "powerflex") {
		return nil, errors.New("boom")
	}
	return nil, nil
}

func TestLunMetricPartial(t *testing.T) {
	s := &Server{Metrics: &VMClient{Direct: failPF{}}}
	s.vmMetricCache.setThin(func(m map[string]float64) bool { return lunPartial(m) != "" })
	m, err := s.lunMetric("iops")
	if err != nil {
		t.Fatal(err)
	}
	if got := lunPartial(m); got != "PowerFlex" {
		t.Fatalf("partial = %q", got)
	}
	// kept for the thin time only: an old partial answer is rebuilt before it is served
	ageEntry(&s.vmMetricCache, "lun:iops", cacheThinTTL+time.Second)
	s.Metrics = &VMClient{Direct: &queryRec{}}
	m, _ = s.lunMetric("iops")
	if lunPartial(m) != "" {
		t.Fatal("partial answer was served after its short time")
	}
}

// A getFresh answer in use reloads shortly before expiry, once, and a failed
// reload is not served past two minutes.
func TestCacheEarlyRefresh(t *testing.T) {
	var c cache[int]
	var n atomic.Int32
	load := func() (int, error) { return int(n.Add(1)), nil }
	c.getFresh("k", load)
	ageEntry(&c, "k", cacheTTL-cacheLead/2)
	for i := 0; i < 5; i++ {
		c.getFresh("k", load)
	}
	if err := refreshes.wait(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 {
		t.Fatalf("loads = %d, want 2 (one early reload)", n.Load())
	}
	if v, _ := c.getFresh("k", load); v != 2 {
		t.Fatalf("v = %d, want the early reload's answer", v)
	}
	ageEntry(&c, "k", cacheFreshStaleMax+time.Minute)
	if _, err := c.getFresh("k", func() (int, error) { return 0, errors.New("down") }); err == nil {
		t.Fatal("answer older than the stale cap served after a failed reload")
	}
}
