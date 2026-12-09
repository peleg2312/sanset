package mds

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The same switch configured under two names is polled twice: after the
// inventory both sources say so (reason, problem, probe), nothing is dropped.
func TestSameSwitchTwoNames(t *testing.T) {
	ResetIdentities()
	defer ResetIdentities()
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	cycle := func(name string, at time.Time) string {
		src := testSource(t, srv.URL)
		src.Name = name
		src.Budget.MaxCallsPerSecond = 1000
		src.MDS.Optics, src.MDS.Health = new(bool), new(bool)
		c, _ := New(src, nil)
		r, err := NewCollector(c, "").Cycle(context.Background(), at)
		if err != nil {
			t.Fatal(err)
		}
		return r.Pull.Reason
	}
	tests := []struct {
		name, src string
		at        time.Duration
		want      string
	}{
		{"first name alone", "mds-a1", 0, ""},
		{"second name: same switch", "mds-a1-by-ip", time.Minute, "same switch as source mds-a1"},
		{"first name again sees the second", "mds-a1", 5 * time.Minute, "same switch as source mds-a1-by-ip"},
		{"other one gone for hours: fine", "mds-a1", 5 * time.Hour, ""},
	}
	for _, tc := range tests {
		got := cycle(tc.src, now.Add(tc.at))
		if (tc.want == "") != !strings.Contains(got, "same switch as") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: reason %q, want %q", tc.name, got, tc.want)
		}
	}
}
