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
	// Rollouts (docs/rollouts.md); triage, end dates and protection gaps (docs/triage.md, expiry.md, protection.md).
	mux.HandleFunc("GET /api/rollouts", s.rollouts)
	mux.HandleFunc("POST /api/rollouts/note", s.rolloutNote)
	// "Definition changed" markers at source upgrades (docs/definition-changes.md, defchange.go).
	mux.HandleFunc("GET /api/defchanges", s.defchanges)
	mux.HandleFunc("POST /api/defchanges/dismiss", s.defDismiss)
	defUseSnaps(s.Metrics, s.Snaps) // ESXi builds per host from the topology's version history
	mux.HandleFunc("GET /api/triage", s.getTriage)
	mux.HandleFunc("POST /api/triage", s.postTriage)
	mux.HandleFunc("GET /api/triage/store", s.getTeamStore) // team store use, Settings > System
	mux.HandleFunc("GET /api/expiries", s.expiryList)
	mux.HandleFunc("GET /api/protection", s.protection)
	mux.HandleFunc("GET /api/sources", s.sources)
	mux.HandleFunc("GET /api/sources/fields", s.sourceFields) // site assumptions (sourcefields.go)
	mux.HandleFunc("GET /api/freshness", s.freshness)
	mux.HandleFunc("GET /api/report", s.report)
	// The estate as an Excel workbook or one CSV sheet (docs/report.md, "Estate export").
	mux.HandleFunc("GET /api/export/estate.xlsx", s.exportXLSX)
	mux.HandleFunc("GET /api/export/estate/{sheet}", s.exportCSV)
	mux.HandleFunc("GET /api/brief", s.brief)
	mux.HandleFunc("GET /api/ticket", s.ticket) // copy as ticket (ticket.go, docs/tickets.md)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("POST /api/settings/metrics/test", s.testMetrics)
	mux.HandleFunc("POST /api/settings/auth/test", s.testAuth)
	mux.HandleFunc("POST /api/settings/game_lab/test", s.testGameLab) // settings_gamelab.go
	mux.HandleFunc("POST /api/settings/sources/test", s.testSource)   // settings_passwords.go
	mux.HandleFunc("GET /api/settings/metrics/stats", s.metricsStats)
	mux.HandleFunc("GET /api/system/metrics-storage", s.getMetricsStorage)
	mux.HandleFunc("GET /api/settings/netapp", s.netappFound) // settings_netapp.go
	mux.HandleFunc("PUT /api/settings/{section}", s.putSettings)
	mux.HandleFunc("DELETE /api/settings/{section}", s.putSettings)
}
