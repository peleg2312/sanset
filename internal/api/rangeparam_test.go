package api

import (
	"testing"
	"time"
)

// A VM page bookmark with range=7d read 6 h; days are accepted now.
func TestRangeParam(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"": 6 * time.Hour, "6h": 6 * time.Hour, "168h": 168 * time.Hour, "7d": 168 * time.Hour, "30d": 720 * time.Hour,
		"1d": 24 * time.Hour, "32d": 6 * time.Hour, "0d": 6 * time.Hour, "-1h": 6 * time.Hour, "xd": 6 * time.Hour, "week": 6 * time.Hour,
	} {
		if got := rangeParam(in); got != want {
			t.Errorf("rangeParam(%q) = %v, want %v", in, got, want)
		}
	}
}
