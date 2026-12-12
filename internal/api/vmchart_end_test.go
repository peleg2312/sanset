package api

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The last point of a range query covers now and sits on the step grid:
// truncating dropped up to a whole step (5 h on 30 days: "No latency").
func TestStepEnd(t *testing.T) {
	at := time.Date(2026, 12, 12, 12, 13, 27, 0, time.UTC)
	for _, c := range []struct {
		name string
		t    time.Time
		step time.Duration
		want time.Time
	}{
		{"5m chart: newest 5-min sample time", at.Truncate(5 * time.Minute), 5 * time.Minute, time.Date(2026, 12, 12, 12, 10, 0, 0, time.UTC)},
		{"5m, on the grid", time.Date(2026, 12, 12, 12, 15, 0, 0, time.UTC), 5 * time.Minute, time.Date(2026, 12, 12, 12, 15, 0, 0, time.UTC)},
		{"30d budget: 5h step rounds up", at, 5 * time.Hour, time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)}, // 5 h steps from the Unix epoch
		{"7d budget: 70 min step rounds up", at, 70 * time.Minute, time.Unix((at.Unix()/4200+1)*4200, 0)},
		{"no step", at, 0, at},
	} {
		got := stepEndAt(c.t, c.step, at.Add(24*time.Hour))
		if !got.Equal(c.want) {
			t.Errorf("%s: stepEnd = %s, want %s", c.name, got.UTC(), c.want.UTC())
		}
		if c.step > 0 && (got.Before(c.t) || got.Unix()%int64(c.step/time.Second) != 0 || got.Sub(c.t) >= c.step) {
			t.Errorf("%s: %s is not the first grid point at or after %s", c.name, got.UTC(), c.t.UTC())
		}
	}
}

// stepEnd never asks for a time after now: the step grid point at or before
// now then (an uncached answer drew a point whose window was mostly empty,
// repeating the previous step's value through the lookback).
func TestStepEndNotFuture(t *testing.T) {
	now := time.Date(2026, 12, 12, 13, 20, 0, 0, time.UTC)
	step := 33 * time.Minute
	got := stepEndAt(now, step, now)
	if got.After(now) || got.Unix()%int64(step/time.Second) != 0 || now.Sub(got) >= step {
		t.Errorf("stepEnd = %s, want the last grid point at or before %s", got.UTC(), now.UTC())
	}
	if s := stepStart(got, 7*24*time.Hour, step); got.Sub(s)%step != 0 || got.Sub(s) < 7*24*time.Hour {
		t.Errorf("stepStart %s not on end's grid or short", s.UTC())
	}
}

// A chart answer that is empty or ends long before its last step is short
// (asked again past VictoriaMetrics' cache).
func TestChartShort(t *testing.T) {
	const step = 5 * time.Minute
	end := time.Unix(1_800_000_000/300*300, 0)
	start := end.Add(-6 * time.Hour)
	// pts: one point per step from from to to before end, skipping holes.
	pts := func(from, to time.Duration, holes ...int) []Series {
		var p [][2]float64
		for i, a := 0, from; a >= to; i, a = i+1, a-step {
			if !slices.Contains(holes, i) {
				p = append(p, [2]float64{float64(end.Add(-a).Unix()), 1})
			}
		}
		return []Series{{Points: p}}
	}
	for _, c := range []struct {
		name  string
		main  [][]Series
		short bool
	}{
		{"empty", nil, true},
		{"no points", [][]Series{{}, {}}, true},
		{"whole range, samples 10 min late", [][]Series{nil, pts(6*time.Hour, 10*time.Minute)}, false},
		{"ends 3 h early", [][]Series{pts(6*time.Hour, 3*time.Hour)}, true},
		{"only the last 3 h (cached before a refill)", [][]Series{pts(3*time.Hour, 0)}, true},
		{"a refilled hour missing", [][]Series{pts(6*time.Hour, 0, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21)}, true},
		{"one step missing", [][]Series{pts(6*time.Hour, 0, 30)}, false},
	} {
		if got := chartShort(c.main, start, end, step); got != c.short {
			t.Errorf("%s: short = %v", c.name, got)
		}
	}
}

// With no 4-week normal the verdict must not claim a comparison with it.
func TestNoNormalWording(t *testing.T) {
	n := 1.2
	for _, c := range []struct {
		norm     *float64
		has, not string
	}{
		{nil, "slow too", "normal"},
		{&n, "slower than its normal", ""},
	} {
		if s := slowerThanNormal(c.norm); !strings.Contains(s, c.has) || (c.not != "" && strings.Contains(s, c.not)) {
			t.Errorf("slowerThanNormal(%v) = %q", c.norm, s)
		}
	}
	if s := poolSlowText("000197900123", nil); strings.Contains(s, "slower than its normal") || strings.Contains(s, "unknown") {
		t.Errorf("poolSlowText without normal = %q", s)
	}
	if s := poolSlowText("000197900123", &n); !strings.Contains(s, "slower than its normal (1.2 ms)") {
		t.Errorf("poolSlowText with normal = %q", s)
	}
}
