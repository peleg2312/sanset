package mds

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

func missingObjects(t *testing.T, state []metrics.Sample) float64 {
	t.Helper()
	n, v := 0, 0.0
	for _, s := range state {
		if s.Name == "sanset_pull_missing_objects" {
			n, v = n+1, s.Value
		}
	}
	if n != 1 {
		t.Fatalf("want one sanset_pull_missing_objects sample, got %d", n)
	}
	return v
}

// The count is written every cycle, 0 included, so an old count is not re-emitted after a fix.
func TestMissingObjects(t *testing.T) {
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	steps := []struct {
		name  string
		extra []Port // ports the inventory knows that the counters do not report
		want  float64
	}{
		{"all reported", nil, 0},
		{"two ports gone", []Port{{Name: "fc9/1"}, {Name: "fc9/2"}}, 2},
		{"fixed", nil, 0},
	}
	var ports []Port
	for i, s := range steps {
		if col.inv != nil {
			if ports == nil {
				ports = col.inv.Ports
			}
			col.inv.Ports = append(append([]Port{}, ports...), s.extra...)
		}
		r, _ := col.Cycle(context.Background(), now.Add(time.Duration(i)*5*time.Minute))
		if got := missingObjects(t, r.State); got != s.want {
			t.Errorf("%s: missing %v, want %v", s.name, got, s.want)
		}
	}
}
