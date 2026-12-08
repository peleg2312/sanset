package metrics

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGapChecker(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 3, 0, 0, time.UTC)
	// 100 series per bucket, except one bucket with 40 and one with nothing.
	short := now.Truncate(5 * time.Minute).Add(-2 * 5 * time.Minute).Add(-60 * time.Minute) // a bucket end
	empty := short.Add(-30 * time.Minute)
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.FormValue("query")
		start, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		end, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		var vals [][2]any
		for ts := start; ts <= end; ts += 300 {
			switch ts {
			case empty.Unix():
				continue // VictoriaMetrics returns no point for an empty bucket
			case short.Unix():
				vals = append(vals, [2]any{float64(ts), "40"})
			default:
				vals = append(vals, [2]any{float64(ts), "100"})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{map[string]any{"metric": map[string]string{}, "values": vals}}}})
	}))
	defer srv.Close()

	var logs strings.Builder
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	var refill time.Time
	g := &GapChecker{Q: &VMClient{URL: srv.URL}, Checks: []GapCheck{{Source: "aria", Instance: "aria-dc1", Metric: "sanset_vm_read_latency_ms", By: "aria_id", Refill: func(t time.Time) { refill = t }}}}
	res := g.Run(context.Background(), now)
	if len(res) != 1 || res[0].Err != nil {
		t.Fatalf("%+v", res)
	}
	r := res[0]
	if r.Expected != 100 || len(r.Gaps) != 2 || r.Latest != 1 {
		t.Fatalf("result %+v", r)
	}
	if !r.Gaps[0].Equal(empty.Add(-5*time.Minute)) || !refill.Equal(r.Gaps[0]) {
		t.Errorf("earliest gap %v, refill %v, want %v", r.Gaps[0], refill, empty.Add(-5*time.Minute))
	}
	// Same holes on the next run (beyond the source's history): no second refill.
	refill = time.Time{}
	if r2 := g.Run(context.Background(), now)[0]; len(r2.Gaps) != 2 || !r2.Refilled.IsZero() || !refill.IsZero() {
		t.Errorf("repeated refill for a permanent gap: %+v", r2)
	}
	// Logged once: a hole that cannot be refilled does not warn every 5 minutes.
	if n := strings.Count(logs.String(), "gaps found"); n != 1 {
		t.Errorf("logged %d times, want once:\n%s", n, logs.String())
	}
	// Objects, not series: a VM whose labels change (vc added) counts once.
	if !strings.Contains(gotQuery, `count(count by (aria_id) (count_over_time(sanset_vm_read_latency_ms{instance="aria-dc1"}[300s])))`) {
		t.Errorf("query %s", gotQuery)
	}
}

// A source polled for only the last 15 minutes has no gaps before that: the
// hours before it were added are not refilled or alerted on.
func TestGapCheckerNewSource(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 3, 0, 0, time.UTC)
	first := now.Truncate(5 * time.Minute).Add(-15 * time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		end, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		var vals [][2]any
		for ts := start; ts <= end; ts += 300 {
			if ts >= first.Unix() {
				vals = append(vals, [2]any{float64(ts), "100"})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{map[string]any{"metric": map[string]string{}, "values": vals}}}})
	}))
	defer srv.Close()
	called := false
	g := &GapChecker{Q: &VMClient{URL: srv.URL}, Checks: []GapCheck{{Source: "aria", Instance: "a", Metric: "m", Refill: func(time.Time) { called = true }}}}
	r := g.Run(context.Background(), now)[0]
	if len(r.Gaps) != 0 || called || r.Latest != 1 {
		t.Fatalf("new source reported gaps: %+v refill=%v", r, called)
	}
}

// Nothing stored yet in the settled window (the first minutes of a new
// install): coverage is reported as 1, not 0, so no gap alert fires.
func TestGapCheckerNothingYet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{}}})
	}))
	defer srv.Close()
	g := &GapChecker{Q: &VMClient{URL: srv.URL}, Checks: []GapCheck{{Source: "mds", Instance: "mds-a01", Metric: "m"}}}
	if r := g.Run(context.Background(), time.Now())[0]; r.Latest != 1 || len(r.Gaps) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestExpectedMedianOfRecent(t *testing.T) {
	series := func(vals ...float64) map[int64]float64 {
		m := map[int64]float64{}
		for i, v := range vals {
			m[int64(i)*300] = v
		}
		return m
	}
	tests := []struct {
		name string
		got  map[int64]float64
		want int
	}{
		{"empty", map[int64]float64{}, 0},
		{"steady", series(100, 100, 100), 100},
		{"VMs retired 6h ago: recent count, not the old max", series(append(repeat(1000, 200), repeat(900, 72)...)...), 900},
		{"a few short recent buckets do not lower it", series(append(repeat(100, 9), 40, 50, 0, 60)...), 100},
		{"empty buckets ignored", series(append(repeat(100, 20), 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)...), 100},
	}
	for _, tc := range tests {
		if got := expected(tc.got); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

func repeat(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// A new checker sharing GapMemory (config reload) does not ask again.
func TestGapMemorySurvivesReload(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 3, 0, 0, time.UTC)
	hole := now.Truncate(5 * time.Minute).Add(-60 * time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		end, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		var vals [][2]any
		for ts := start; ts <= end; ts += 300 {
			if ts != hole.Unix() {
				vals = append(vals, [2]any{float64(ts), "100"})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{map[string]any{"metric": map[string]string{}, "values": vals}}}})
	}))
	defer srv.Close()
	mem := &GapMemory{}
	refills := 0
	for range 3 { // three reloads, three new checkers
		g := &GapChecker{Q: &VMClient{URL: srv.URL}, Mem: mem, Checks: []GapCheck{{Source: "aria", Instance: "a", Metric: "m", Refill: func(time.Time) { refills++ }}}}
		if r := g.Run(context.Background(), now)[0]; len(r.Gaps) != 1 {
			t.Fatalf("gaps %v", r.Gaps)
		}
	}
	if refills != 1 {
		t.Fatalf("refilled %d times, want once", refills)
	}
}
