package metrics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// An outage longer than the lookback (both collectors down overnight; the
// new leader does not know its window) left the window's first buckets
// empty. They were taken for "before the source existed", so nothing was
// refilled although Aria keeps the history. Now the checker asks whether
// the instance wrote before the window, and refills from the window start.
func TestGapCheckerOutageLongerThanWindow(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 3, 0, 0, time.UTC)
	back := now.Truncate(5 * time.Minute).Add(-30 * time.Minute) // data again from here
	for _, wrote := range []bool{true, false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.FormValue("query")
			start, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
			end, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
			var vals [][2]any
			if strings.Contains(q, "tlast_over_time") {
				if wrote {
					vals = append(vals, [2]any{float64(start), strconv.FormatInt(start-3*3600, 10)})
				}
			} else {
				for ts := start; ts <= end; ts += 300 {
					if ts >= back.Unix() {
						vals = append(vals, [2]any{float64(ts), "100"})
					}
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{map[string]any{"metric": map[string]string{}, "values": vals}}}})
		}))
		var refill time.Time
		g := &GapChecker{Q: &VMClient{URL: srv.URL}, Lookback: 6 * time.Hour,
			Checks: []GapCheck{{Source: "aria", Instance: "a", Metric: "m", Refill: func(t time.Time) { refill = t }}}}
		r := g.Run(context.Background(), now)[0]
		srv.Close()
		start := now.Truncate(5 * time.Minute).Add(-10 * time.Minute).Add(-6 * time.Hour)
		if wrote && (len(r.Gaps) == 0 || !refill.Equal(start)) {
			t.Errorf("outage: gaps %d refill %v, want a refill from the window start %v", len(r.Gaps), refill, start)
		}
		if !wrote && (len(r.Gaps) != 0 || !refill.IsZero()) {
			t.Errorf("new source: gaps %d refill %v, want none", len(r.Gaps), refill)
		}
	}
}
