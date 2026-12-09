package sim

import (
	"net/http"
	"sync/atomic"
)

// Connection-layer fault modes, round 3 (docs/simulation.md, docs/vendor/connections.md).
const (
	// FaultUniWrongPassword: the last Unisphere (unisphere-2 in Small) refuses every call with 401 and the
	// body Unisphere sends (gopowermax types.Error: message, httpStatusCode,
	// errorCode). SANset must stop after one refusal and one version check
	// (httpx.AuthPause), not send ~100 failed sign-ins a cycle.
	FaultUniWrongPassword = "unisphere-wrong-password"
	// FaultPFWrongPassword: the last PowerFlex system (pflex-02 in Small) refuses both logins (4.x
	// /rest/auth/login and 3.x /api/login) with 401.
	FaultPFWrongPassword = "pflex-wrong-password"
	// FaultUniConnClose: the last Unisphere closes the connection without an answer
	// on every 4th call (a load balancer or the server's connection limit).
	FaultUniConnClose = "unisphere-conn-close"
)

func init() {
	FaultModes = append(FaultModes, FaultUniWrongPassword, FaultPFWrongPassword, FaultUniConnClose)
}

// Refused401 counts the 401s these modes answered (what a site's lockout counts).
var Refused401 atomic.Int64

// uniConn3 wraps the last Unisphere (the other modes hit the first) under the round-3 connection modes; nil when off.
func (e *Estate) uniConn3(idx int, arrays []int, h http.Handler) http.Handler {
	if idx != e.Scale.Unispheres-1 || !(e.Fault(FaultUniWrongPassword) || e.Fault(FaultUniConnClose)) {
		return nil
	}
	if x := e.uniHunt2(idx, arrays, h); x != nil { // the other modes still apply
		h = x
	}
	var n atomic.Int64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.Fault(FaultUniWrongPassword) {
			Refused401.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"message":"Unauthorized","httpStatusCode":401,"errorCode":0}`))
			return
		}
		if n.Add(1)%4 == 0 {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
					return
				}
			}
		}
		h.ServeHTTP(w, r)
	})
}

// pfConn3 wraps the last PowerFlex system under pflex-wrong-password; nil when off.
func (e *Estate) pfConn3(idx int, h http.Handler) http.Handler {
	if idx != e.Scale.PowerFlex-1 || !e.Fault(FaultPFWrongPassword) {
		return nil
	}
	if x := e.pfExpiring(idx, h); x != nil {
		h = x
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/auth/login" || r.URL.Path == "/api/login" {
			Refused401.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"message":"Unauthorized","httpStatusCode":401,"errorCode":0}`))
			return
		}
		h.ServeHTTP(w, r)
	})
}
