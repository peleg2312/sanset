package powerflex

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
	g := &fakeGateway{t: t, dropVol: "4a1b3c2d00000006"} // dropped once, re-fetched: not missing
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	// A volume that is listed but reports no numbers is missing; one
	// deleted since the inventory is not (gone_test.go).
	steps := []struct {
		name   string
		silent map[string]bool
		want   float64
	}{
		{"all reported", nil, 0},
		{"one volume silent", map[string]bool{"4a1b3c2d00000008": true}, 1},
		{"fixed", nil, 0},
	}
	for i, s := range steps {
		g.silent = s.silent
		r, _ := col.Cycle(context.Background(), now.Add(time.Duration(i)*5*time.Minute))
		if got := missingObjects(t, r.State); got != s.want {
			t.Errorf("%s: missing %v, want %v", s.name, got, s.want)
		}
	}
}
