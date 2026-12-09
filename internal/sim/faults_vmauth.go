package sim

import (
	"net/http"
	"strings"
	"sync/atomic"
)

// Fault modes of a vmauth in front of the metrics database (docs/simulation.md).
// Measured answers: vmauth answers 429 "Too Many Requests" once its
// concurrency limit (max_concurrent_requests, -maxConcurrentPerUserRequests)
// is passed for longer than -maxQueueDuration
// (docs.victoriametrics.com/victoriametrics/vmauth/), and 401 to a reader
// whose password is wrong.
const (
	// FaultVMWrite429: every other write (import) is answered 429.
	FaultVMWrite429 = "vm-write-429"
	// FaultVMRead401: every query is answered 401 (a rotated password).
	FaultVMRead401 = "vm-read-401"
)

func init() {
	FaultModes = append(FaultModes, FaultVMWrite429, FaultVMRead401)
}

var vmWrites atomic.Int64

// vmauthFault answers a request as vmauth would under the vmauth fault
// modes that are on; false when the request goes on to VictoriaMetrics.
func (e *Estate) vmauthFault(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	if e.Fault(FaultVMWrite429) && strings.Contains(p, "/import") && vmWrites.Add(1)%2 == 1 {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "remoteAddr: \"127.0.0.1\"; requestURI: "+r.URL.RequestURI()+"; too many concurrent requests (8)", http.StatusTooManyRequests)
		return true
	}
	if e.Fault(FaultVMRead401) && strings.Contains(p, "/api/v1/query") {
		w.Header().Set("WWW-Authenticate", `Basic realm="Restricted"`)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return true
	}
	return false
}
