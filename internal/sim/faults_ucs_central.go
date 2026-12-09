package sim

import (
	"bytes"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// UCS Central session and availability faults (docs/ucs.md,
// docs/simulation.md). The fake Central always counts sessions (aaaLogin
// opens one, aaaLogout closes it, aaaRefresh swaps the cookie), so a test can
// check that SANset leaves none open: Estate.UCSOpenSessions.
const (
	// FaultUCSSessionLimit: Central caps sessions at 32 per user, as UCS
	// does by default, and the user starts with 32 open sessions another
	// tool left behind; they end UCSLeakedSessionLife after the faults were
	// set. Until then aaaLogin answers 572 "User reached maximum session
	// limit". Reads with a cookie that was logged out (or refreshed away)
	// answer 552.
	FaultUCSSessionLimit = "ucs-session-limit"
	// FaultUCSError200: computeSystem reads go in threes: good, an
	// "<error errorCode=...>" answer, an HTML sign-in page (a proxy), all
	// with HTTP 200.
	FaultUCSError200 = "ucs-error-200"
	// FaultUCSLostVisibility: Central lost sight of ucs-02 (sys-1002):
	// extpolClient says lost-visibility / lost-connectivity, and every class
	// answers no object under compute/sys-1002 (computeSystem still lists it).
	// Off while ucs-empty is on (a small estate would have no vHBAs left).
	FaultUCSLostVisibility = "ucs-lost-visibility"
	// FaultUCSSlow: every call waits UCSSlowDelay before answering (a busy
	// Central building a big answer).
	FaultUCSSlow = "ucs-slow"
)

// UCSSessionCap is UCS's default sessions per user.
const UCSSessionCap = 32

// UCSLeakedSessionLife is how long the sessions ucs-session-limit starts
// with stay open.
var UCSLeakedSessionLife = 10 * time.Minute

// UCSSlowDelay is the wait of every call under ucs-slow.
var UCSSlowDelay = 3 * time.Second

func init() {
	FaultModes = append(FaultModes, FaultUCSSessionLimit, FaultUCSError200, FaultUCSLostVisibility, FaultUCSSlow)
}

// ucsSessions is per-estate session state of the fake Central.
type ucsSessions struct {
	n       int             // cookies issued
	open    map[string]bool // cookie -> open
	closed  map[string]bool // cookies logged out or refreshed away
	systems int             // computeSystem reads (ucs-error-200)
}

var ucsSess = struct {
	sync.Mutex
	m map[*Estate]*ucsSessions
}{m: map[*Estate]*ucsSessions{}}

func (e *Estate) ucsSessionState() *ucsSessions {
	st := ucsSess.m[e]
	if st == nil {
		st = &ucsSessions{open: map[string]bool{}, closed: map[string]bool{}}
		ucsSess.m[e] = st
	}
	return st
}

// UCSOpenSessions is how many sessions SANset has open on the fake Central
// (logged in, not logged out).
func (e *Estate) UCSOpenSessions() int {
	ucsSess.Lock()
	defer ucsSess.Unlock()
	return len(e.ucsSessionState().open)
}

// ucsLeaked is how many sessions another tool holds now (ucs-session-limit).
func (e *Estate) ucsLeaked() int {
	if !e.Fault(FaultUCSSessionLimit) || time.Since(e.started) >= UCSLeakedSessionLife {
		return 0
	}
	return UCSSessionCap
}

// ucsCentralSession answers the session methods (aaaLogin, aaaRefresh,
// aaaLogout) and the session and availability faults; true: answered.
func (e *Estate) ucsCentralSession(w http.ResponseWriter, method, class, cookie, inCookie string) bool {
	if e.Fault(FaultUCSSlow) {
		time.Sleep(UCSSlowDelay)
	}
	ucsSess.Lock()
	defer ucsSess.Unlock()
	st := e.ucsSessionState()
	switch method {
	case "aaaLogin":
		if len(st.open)+e.ucsLeaked() >= UCSSessionCap {
			fmt.Fprint(w, `<aaaLogin cookie="" response="yes" errorCode="572" invocationResult="unidentified-fail" errorDescr="User reached maximum session limit"/>`)
			return true
		}
		st.n++
		c := fmt.Sprintf("sim-cookie-%d", st.n)
		st.open[c] = true
		fmt.Fprintf(w, `<aaaLogin cookie="" response="yes" outCookie="%s" outRefreshPeriod="600" outPriv="read-only" outDomains="" outChannel="noencssl" outEvtChannel="noencssl" outSessionId="" outVersion="2.0(1q)"/>`, c)
		return true
	case "aaaRefresh":
		if !st.open[inCookie] && (e.Fault(FaultUCSSessionLimit) || inCookie == "") {
			fmt.Fprint(w, `<aaaRefresh cookie="" response="yes" errorCode="552" invocationResult="unidentified-fail" errorDescr="Authorization required"/>`)
			return true
		}
		delete(st.open, inCookie)
		st.closed[inCookie] = true
		st.n++
		c := fmt.Sprintf("sim-cookie-%d", st.n)
		st.open[c] = true
		fmt.Fprintf(w, `<aaaRefresh cookie="" response="yes" outCookie="%s" outRefreshPeriod="600" outPriv="read-only"/>`, c)
		return true
	case "aaaLogout":
		delete(st.open, inCookie)
		st.closed[inCookie] = true
		fmt.Fprint(w, `<aaaLogout cookie="" response="yes" outStatus="success"/>`)
		return true
	case "configResolveClass":
	default:
		return false
	}
	if e.Fault(FaultUCSSessionLimit) && st.closed[cookie] {
		fmt.Fprintf(w, `<configResolveClass cookie="%s" response="yes" classId="%s" errorCode="552" invocationResult="unidentified-fail" errorDescr="Authorization required"/>`, cookie, class)
		return true
	}
	if class == "computeSystem" && e.Fault(FaultUCSError200) {
		st.systems++
		switch st.systems % 3 {
		case 2:
			fmt.Fprint(w, `<error cookie="" response="yes" errorCode="1" invocationResult="unidentified-fail" errorDescr="Central database busy (sansim)"/>`)
			return true
		case 0:
			fmt.Fprint(w, "<!DOCTYPE html>\n<html><head><title>Sign in</title></head><body><form action=\"/login\">proxy sign-in (sansim)</form></body></html>")
			return true
		}
	}
	if class == "extpolClient" {
		var b bytes.Buffer
		b.WriteString(`<configResolveClass cookie="` + cookie + `" response="yes" classId="extpolClient"><outConfigs>`)
		for d := 0; d < e.Scale.UCSDomains; d++ {
			oper, conn := "registered", "connected"
			if d == 1 && e.ucsLost() {
				oper, conn = "lost-visibility", "lost-connectivity"
			}
			fmt.Fprintf(&b, `<extpolClient dn="extpol/reg/clients/client-%d" id="%d" name="ucs-%02d" ip="10.1.%d.10" type="managed-endpoint" operState="%s" suspendState="off" connectionState="%s" version="4.2(3d)"/>`,
				1001+d, 1001+d, d+1, d, oper, conn)
		}
		b.WriteString(`</outConfigs></configResolveClass>`)
		w.Write(b.Bytes())
		return true
	}
	return false
}

// ucsLostRows matches one object under compute/sys-1002 (ucs-02).
var ucsLostRows = regexp.MustCompile(`<[A-Za-z]+ dn="compute/sys-1002/[^>]*/>`)

// ucsCentralLost drops ucs-02's objects from a class answer
// (ucs-lost-visibility); computeSystem keeps listing the domain.
func (e *Estate) ucsCentralLost(out []byte, class string) []byte {
	if !e.ucsLost() || class == "computeSystem" || !strings.Contains(string(out), "compute/sys-1002/") {
		return out
	}
	return ucsLostRows.ReplaceAll(out, nil)
}

func (e *Estate) ucsLost() bool { return e.Fault(FaultUCSLostVisibility) && !e.Fault(FaultUCSEmpty) }
