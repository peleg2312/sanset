package sim

import (
	"net/http"
	"strings"
)

// PowerMax end-to-end fault modes (round 3, docs/vendor/powermax-e2e.md):
// half-working Unisphere answers whose effect shows on the pages, not on
// the collector's return value.
const (
	// FaultUniReplRefused: unisphere-1's first array answers 403 with
	// Unisphere's error body ({"message", "httpStatusCode", "errorCode"},
	// gopowermax types/v100 Error) on every /replication/symmetrix/{id}/...
	// call (a monitor role without replication rights, or no SRDF/SnapVX
	// licence on that array). Every other call of the array answers.
	FaultUniReplRefused = "unisphere-repl-refused"
	// FaultUniPortsNone: unisphere-1's first array answers [] for its
	// front-end port list (/systems/{id}/ports) and 404 for the classic one
	// (sloprovisioning/symmetrix/{id}/port), while its FEPort and FEDirector
	// numbers still come.
	FaultUniPortsNone = "unisphere-ports-none"
)

func init() {
	FaultModes = append(FaultModes, FaultUniReplRefused, FaultUniPortsNone)
}

// uniE2E wraps unisphere-1's handler when a mode above is on (and keeps the
// round-2 wrapper, uniHunt2, under it); nil when none applies.
func (e *Estate) uniE2E(idx int, arrays []int, mux http.Handler) http.Handler {
	if !e.Fault(FaultUniReplRefused) && !e.Fault(FaultUniPortsNone) || idx != 0 || len(arrays) == 0 {
		return nil
	}
	next := mux
	if h := e.uniHunt2(idx, arrays, mux); h != nil {
		next = h
	}
	first := e.ArrayIDs[arrays[0]]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.Fault(FaultUniPortsNone) && r.URL.Path == "/univmax/rest/v1/systems/"+first+"/ports" {
			writeJSON(w, []any{})
			return
		}
		if e.Fault(FaultUniPortsNone) && strings.HasPrefix(r.URL.Path, "/univmax/restapi/101/sloprovisioning/symmetrix/"+first+"/port") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"Port not found (sansim unisphere-ports-none)","httpStatusCode":404,"errorCode":404}`))
			return
		}
		if e.Fault(FaultUniReplRefused) && strings.Contains(r.URL.Path, "/replication/symmetrix/"+first) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"message":"Access is denied: the user does not have the required role for replication on Symmetrix ` + first +
				` (sansim unisphere-repl-refused)","httpStatusCode":403,"errorCode":403}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}
