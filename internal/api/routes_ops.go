package api

import (
	"net/http"
)

// Checks, changes, health scores, report, brief, sources, freshness and settings.
// Routes live by area so parallel work on different pages does not edit one list (docs/dev-areas.md).
func (s *Server) opsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/health/scores", s.healthScores)
	mux.HandleFunc("GET /api/problems", s.problems)
	mux.HandleFunc("GET /api/health/scores/{kind}/{name...}", s.healthScore)
	mux.HandleFunc("GET /api/changes", s.snap(s.changes))
	mux.HandleFunc("GET /api/ontap/events", s.ontapEvents)
	mux.HandleFunc("GET /api/checks", s.snap(s.checks))
	mux.HandleFunc("GET /api/checks/{id}", s.snap(s.checkFindings))
	mux.HandleFunc("GET /api/sources", s.sources)
	mux.HandleFunc("GET /api/freshness", s.freshness)
	mux.HandleFunc("GET /api/report", s.report)
	mux.HandleFunc("GET /api/brief", s.brief)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("POST /api/settings/metrics/test", s.testMetrics)
	mux.HandleFunc("POST /api/settings/auth/test", s.testAuth)
	mux.HandleFunc("GET /api/settings/metrics/stats", s.metricsStats)
	mux.HandleFunc("PUT /api/settings/{section}", s.putSettings)
	mux.HandleFunc("DELETE /api/settings/{section}", s.putSettings)
}
