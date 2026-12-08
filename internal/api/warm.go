package api

// Warm keeps the heavy estate-wide answers loaded, so the first person to
// open Home, Health, Insights, the report or a metric-sorted VM list after a
// topology swap or a quiet spell does not wait a second or more for them.
// It asks the same routes the UI asks, through the unguarded mux (same code,
// same cache keys), one at a time so it never adds a burst to
// VictoriaMetrics. Answers already cached are served stale and refreshed in
// the background (cache[T]), so a warm pass costs one load per answer.

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"time"
)

// warmPaths are the answers that are slow cold (over 300 ms at full scale).
var warmPaths = []string{
	"/api/summary",
	"/api/estate",
	"/api/insights",
	"/api/capacity?window=30d",
	"/api/problems", // the health scores: also replication, congestion, optics, switch health, neighbours
	"/api/health/scores",
	"/api/report",
	"/api/brief",
	"/api/vms?sort=-iops&limit=50",
	"/api/vms?sort=-lat&limit=50",
	"/api/heatmap", // one answer per range serves every platform and array filter
	"/api/heatmap?range=7d",
	"/api/heatmap?range=30d",
}

// Warm timing: after every topology swap, and every 5 minutes at 90 s past
// the boundary (after Aria at +30 s and Unisphere at +60 s have landed).
const (
	warmEvery  = 5 * time.Minute
	warmOffset = 90 * time.Second
	warmPoll   = 10 * time.Second // how often a swap is looked for
)

// Warm runs until ctx ends. Call after Handler.
func (s *Server) Warm(ctx context.Context) {
	var lastSHA string
	next := nextWarm(time.Now())
	t := time.NewTicker(warmPoll)
	defer t.Stop()
	for {
		sha, _ := s.Snaps.Info()
		if now := time.Now(); sha != "" && (sha != lastSHA || !now.Before(next)) {
			lastSHA, next = sha, nextWarm(now)
			s.warmOnce(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func nextWarm(now time.Time) time.Time {
	n := now.Truncate(warmEvery).Add(warmOffset)
	for !n.After(now) {
		n = n.Add(warmEvery)
	}
	return n
}

// warmOnce asks every warm path once, in order.
func (s *Server) warmOnce(ctx context.Context) {
	h := s.inner
	if h == nil {
		return
	}
	t0 := time.Now()
	for _, p := range warmPaths {
		if ctx.Err() != nil {
			return
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, p, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code >= 500 && w.Code != http.StatusServiceUnavailable {
			slog.Debug("warm", "path", p, "code", w.Code)
		}
	}
	slog.Debug("warm pass", "took", time.Since(t0))
}
