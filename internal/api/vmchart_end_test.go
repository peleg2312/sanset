package api

import (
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
		got := stepEnd(c.t, c.step)
		if !got.Equal(c.want) {
			t.Errorf("%s: stepEnd = %s, want %s", c.name, got.UTC(), c.want.UTC())
		}
		if c.step > 0 && (got.Before(c.t) || got.Unix()%int64(c.step/time.Second) != 0 || got.Sub(c.t) >= c.step) {
			t.Errorf("%s: %s is not the first grid point at or after %s", c.name, got.UTC(), c.t.UTC())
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
