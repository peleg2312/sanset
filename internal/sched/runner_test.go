package sched

import (
	"errors"
	"testing"
	"time"
)

func TestNextTick(t *testing.T) {
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		now    time.Time
		offset time.Duration
		want   time.Time
	}{
		{base, 30 * time.Second, base.Add(30 * time.Second)},
		{base.Add(31 * time.Second), 30 * time.Second, base.Add(5*time.Minute + 30*time.Second)},
		{base.Add(30 * time.Second), 30 * time.Second, base.Add(5*time.Minute + 30*time.Second)}, // strictly after
		{base.Add(2 * time.Minute), time.Minute, base.Add(6 * time.Minute)},
	}
	for _, tc := range tests {
		if got := nextTick(tc.now, 5*time.Minute, tc.offset); !got.Equal(tc.want) {
			t.Errorf("now %v offset %v: %v, want %v", tc.now, tc.offset, got, tc.want)
		}
	}
}

func TestBreaker(t *testing.T) {
	b := &Breaker{Threshold: 2, Cooldown: time.Minute, MaxCooldown: 3 * time.Minute}
	now := time.Unix(0, 0)
	fail := errors.New("x")
	b.Record(now, fail)
	if !b.Allow(now) {
		t.Fatal("open after 1 failure, threshold is 2")
	}
	b.Record(now, fail)
	if b.Allow(now.Add(59*time.Second)) || !b.Allow(now.Add(time.Minute)) {
		t.Fatal("want open for exactly 1m")
	}
	b.Record(now, fail) // reopen: 2m
	b.Record(now, fail) // 4m capped to 3m
	if b.Allow(now.Add(170*time.Second)) || !b.Allow(now.Add(3*time.Minute)) {
		t.Fatal("want cooldown capped at 3m")
	}
	b.Record(now, nil)
	b.Record(now, fail)
	if !b.Allow(now.Add(3 * time.Minute)) {
		t.Fatal("success should reset the count")
	}
}
