package sim

import (
	"net/http"
	"strings"
)

// MDS faults about a whole switch or one hourly command failing, to see what
// an operator sees in Settings > Sources, the collector log and sanset probe
// (docs/simulation.md).
const (
	// FaultMDSAuth: switch 2 refuses every call with HTTP 401 (password
	// rotated on the switch, account locked, or its TACACS server down).
	FaultMDSAuth = "mds-auth"
	// FaultMDSFLOGIFail: switch 3 refuses "show flogi database" (JSON and
	// text) with a CLI error while its counters answer: the hourly inventory
	// cannot be read and the last one must be kept and shown as old.
	FaultMDSFLOGIFail = "mds-flogi-fail"
)

func init() { FaultModes = append(FaultModes, FaultMDSAuth, FaultMDSFLOGIFail) }

// mdsAuthFault answers 401 for switch i under FaultMDSAuth; true when it did.
func (e *Estate) mdsAuthFault(i int, w http.ResponseWriter) bool {
	if i != 2 || !e.Fault(FaultMDSAuth) {
		return false
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="nxapi"`)
	http.Error(w, "Unauthorized", http.StatusUnauthorized)
	return true
}

// mdsCmdFault returns the refused output of cmd on switch i under
// FaultMDSFLOGIFail; ok false when the command answers as usual.
func (e *Estate) mdsCmdFault(i int, cmd string) (map[string]any, bool) {
	if i != 3 || !e.Fault(FaultMDSFLOGIFail) || strings.TrimSpace(cmd) != "show flogi database" {
		return nil, false
	}
	return map[string]any{"code": "400", "msg": "Input CLI command error", "input": cmd, "body": "", "clierror": "% Internal error: fcflogi not responding"}, true
}
