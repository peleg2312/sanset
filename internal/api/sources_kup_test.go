package api

import (
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// The kuparashit API answering every hour does not make it healthy: its lag
// is the inventory's age, and a day without one change is stale.
func TestClassifyKuparashitStale(t *testing.T) {
	now := time.Unix(1e9, 0)
	last := now.Add(-10 * time.Minute).Unix()
	f := func(v float64) *float64 { return &v }
	tests := []struct {
		name, typ, interval string
		lag                 float64
		want, why           string
	}{
		{"fresh inventory", config.TypeKuparashit, "1h", 3600, "healthy", ""},
		{"unchanged 3 h is normal", config.TypeKuparashit, "1h", 3 * 3600, "healthy", ""},
		{"unchanged 2 days is stale", config.TypeKuparashit, "1h", 2 * 86400, "late", "has not changed for 48h"},
		{"other sources keep the 2-interval rule", config.TypeAria, "1h", 3 * 3600, "late", "newest data"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := &SourceStatus{Type: tc.typ, Interval: tc.interval, LastSuccess: &last, LagSeconds: f(tc.lag)}
			got, why := classify(st, time.Hour, now)
			if got != tc.want || !strings.Contains(why, tc.why) {
				t.Errorf("got %s %q, want %s %q", got, why, tc.want, tc.why)
			}
		})
	}
}
