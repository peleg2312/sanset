package api

import "net/http"

// Dell gaps (docs/powermax-alerts.md, docs/powermax-slo.md, docs/capacity.md):
// PowerMax alerts, service levels, PowerFlex MDM/SDS/disk state, capacity in
// Dell terms. Every answer is built from data SANset already reads.
func (s *Server) dellRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/powermax/alerts", s.pmaxAlertsAPI)
	mux.HandleFunc("GET /api/powermax/slo", s.sloAPI)
	mux.HandleFunc("GET /api/powermax/slo/compliance", s.sloComplianceAPI)
	mux.HandleFunc("GET /api/powerflex/state", s.pflexStateAPI)
	mux.HandleFunc("GET /api/dell/capacity", s.dellCapAPI)
}
