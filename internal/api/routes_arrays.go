package api

import "net/http"

// Array pages (arrays.go): the list of every PowerMax array, PowerFlex system
// and NetApp cluster, and one array's page.
func (s *Server) arraysRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/arrays", s.arrays)
	mux.HandleFunc("GET /api/arrays/{name}", s.array)
	// Decommission check (decommission.go) and migration waves (migration.go).
	mux.HandleFunc("GET /api/arrays/{name}/decommission", s.arrayDecommission)
	mux.HandleFunc("GET /api/arrays/{name}/decommission/devices", s.arrayDecomDevices)
	s.migrationRoutes(mux)
}
