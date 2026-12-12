package api

import (
	"net/http"

	"github.com/peleg2312/sanset/internal/topology"
)

// Capacity and reclaim, surges and PVC fullness (the owner and storage-group breakdown is capRoutes in breakdown.go).
// Routes live by area so parallel work on different pages does not edit one list (docs/dev-areas.md).
func (s *Server) capacityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/capacity", s.capacity)
	mux.HandleFunc("GET /api/capacity/surges", s.surges)
	mux.HandleFunc("GET /api/capacity/history", s.capHist)       // capacity graphs (caphist.go)
	mux.HandleFunc("GET /api/capacity/headroom", s.perfHeadroom) // performance headroom (headroom.go)
	mux.HandleFunc("GET /api/ocp/pvcfull", s.pvcFull)
	mux.HandleFunc("GET /api/reclaim", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		site, err := siteParam(w, r, t)
		if err != nil {
			return nil, err
		}
		return s.reclaimPage(r, t, site)
	}))
	mux.HandleFunc("GET /api/reclaim/netapp", s.netappSizing)
	mux.HandleFunc("GET /api/reclaim/idle", s.idleInactive)
	s.capFindRoutes(mux) // capacity search and overview (capfind.go)
}
