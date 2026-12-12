package api

import (
	"net/http"
)

// Performance (latency, diagnosis, estate, flows, heatmap, insights, neighbours): topology plus VictoriaMetrics.
// Routes live by area so parallel work on different pages does not edit one list (docs/dev-areas.md).
func (s *Server) perfRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/vms/{vc}/{name}/latency", s.latency)
	mux.HandleFunc("GET /api/vms/{vc}/{name}/arrayview", s.arrayView)
	mux.HandleFunc("GET /api/vms/{vc}/{name}/hops", s.hops)
	mux.HandleFunc("GET /api/vms/{vc}/{name}/diagnosis", s.diagnose)
	mux.HandleFunc("GET /api/vms/{vc}/{name}/budget", s.vmBudget)
	mux.HandleFunc("GET /api/vms/{vc}/{name}/rises", s.vmRises) // what changed around it, last 1-12 h (?window=, default 6 h)
	mux.HandleFunc("GET /api/vms/{vc}/{name}/live", s.vmLive)   // vcenter source: last 5 min at 20 s
	mux.HandleFunc("GET /api/hosts/{vc}/{name}/target-ports", s.snap(s.hostPortPerf))
	mux.HandleFunc("GET /api/hosts/{vc}/{name}/aria-paths", s.snap(s.esxPaths))
	mux.HandleFunc("GET /api/hosts/{vc}/{name}/paths/io", s.snap(s.hostPathsIO)) // per-path I/O stored by the cycle (pathio.go)
	mux.HandleFunc("GET /api/hosts/{vc}/{name}/paths/live", s.hostPathsLive)     // per-path I/O read now from vCenter
	mux.HandleFunc("GET /api/estate", s.estate)
	mux.HandleFunc("GET /api/estate/slow", s.slowList)
	mux.HandleFunc("GET /api/estate/slow/shared", s.slowShared)
	mux.HandleFunc("GET /api/outliers", s.outliers)
	mux.HandleFunc("GET /api/contention", s.contention)
	mux.HandleFunc("GET /api/rootcause/walk", s.rootcauseWalk)
	mux.HandleFunc("GET /api/flows", s.flows)
	mux.HandleFunc("GET /api/flows/luns", s.flowLUNs)
	mux.HandleFunc("GET /api/paths/latency", s.snap(s.pathLatency))
	mux.HandleFunc("GET /api/luns/{naa}/device-latency", s.deviceLatency)
	mux.HandleFunc("GET /api/luns/{naa}/health", s.deviceHealth)
	mux.HandleFunc("GET /api/luns/{naa}/load", s.lunPageLoad)
	mux.HandleFunc("GET /api/luns/{naa}/netapp-qos", s.snap(s.lunQoS)) // NetApp LUN: QoS policy use and misaligned writes (lunqos.go)
	mux.HandleFunc("GET /api/vmstats", s.vmStats)
	mux.HandleFunc("GET /api/insights", s.insights)
	mux.HandleFunc("GET /api/neighbours", s.neighbours)
	mux.HandleFunc("GET /api/netapp/pressure", s.naPressure) // NetApp headroom and consistency points (netapp_pressure.go)
	mux.HandleFunc("GET /api/heatmap", s.heatmap)
	mux.HandleFunc("GET /api/heatmap/patterns", s.heatPatterns) // recurring patterns, last 4 weeks (heatpatterns.go)
	mux.HandleFunc("GET /api/luns/{naa}/latency", s.objLatency)
	mux.HandleFunc("GET /api/fingerprints", s.fingerprints)
	mux.HandleFunc("GET /api/fingerprints/{kind}/{system}/{id...}", s.fingerprint)
}
