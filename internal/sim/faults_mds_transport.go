package sim

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// MDS NX-API transport faults (docs/simulation.md): sessions that end,
// connections that break, a refused password, an NX-API that does not answer.
const (
	// FaultMDSAuthExpire: every switch ends an nxapi_auth session
	// MDSCookieLife after it issued it and answers 401 to it, as NX-OS does
	// at 600 s (https://developer.cisco.com/docs/nx-os/nx-api-cli-security).
	FaultMDSAuthExpire = "mds-auth-expire"
	// FaultMDSReset: switch 2 breaks every 3rd answer mid-body (part sent, then the connection is dropped).
	FaultMDSReset = "mds-reset"
	// FaultMDSTruncated: switch 2 ends every 3rd answer half-way and closes cleanly (JSON cut short).
	FaultMDSTruncated = "mds-truncated"
	// FaultMDSAuthFail: the last switch refuses every login (401): a wrong or expired password.
	FaultMDSAuthFail = "mds-auth-fail"
	// FaultMDSNXAPIOff: the last switch's web server answers 502 Bad Gateway
	// to /ins (NX-API's back end not running behind its nginx; a guess at
	// the answer: a switch with "no feature nxapi" refuses the connection).
	FaultMDSNXAPIOff = "mds-nxapi-off"
)

func init() {
	FaultModes = append(FaultModes, FaultMDSAuthExpire, FaultMDSReset, FaultMDSTruncated, FaultMDSAuthFail, FaultMDSNXAPIOff)
}

// MDSCookieLife is how long an nxapi_auth session lasts with mds-auth-expire.
var MDSCookieLife = 600 * time.Second

// mdsTransport is one switch's state for the transport faults.
type mdsTransport struct {
	e      *Estate
	i      int
	calls  atomic.Int64
	issued sync.Map // cookie value -> time issued
}

func (e *Estate) newMDSTransport(i int) *mdsTransport { return &mdsTransport{e: e, i: i} }

func (t *mdsTransport) cutSwitch() bool  { return t.i == 2 || t.e.Scale.Switches <= 2 && t.i == 0 }
func (t *mdsTransport) lastSwitch() bool { return t.i == t.e.Scale.Switches-1 }

// wrap runs before switch i's NX-API handler. It answers the request itself
// (and returns nil), or returns the writer the handler writes to.
func (t *mdsTransport) wrap(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	e := t.e
	if !e.Fault(FaultMDSAuthExpire) && !e.Fault(FaultMDSReset) && !e.Fault(FaultMDSTruncated) && !e.Fault(FaultMDSAuthFail) && !e.Fault(FaultMDSNXAPIOff) {
		return w // no transport fault: the handler as it is
	}
	if t.lastSwitch() && e.Fault(FaultMDSNXAPIOff) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte("<html>\r\n<head><title>502 Bad Gateway</title></head>\r\n<body>\r\n<center><h1>502 Bad Gateway</h1></center>\r\n<hr><center>nginx</center>\r\n</body>\r\n</html>\r\n"))
		return nil
	}
	if t.lastSwitch() && e.Fault(FaultMDSAuthFail) {
		if _, err := r.Cookie("nxapi_auth"); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return nil
		}
	}
	if e.Fault(FaultMDSAuthExpire) {
		if c, err := r.Cookie("nxapi_auth"); err == nil {
			if at, ok := t.issued.Load(c.Value); ok && time.Since(at.(time.Time)) >= MDSCookieLife {
				w.WriteHeader(http.StatusUnauthorized)
				return nil
			}
		}
	}
	n := t.calls.Add(1)
	fw := &faultWriter{ResponseWriter: w, t: t}
	if t.cutSwitch() && n%3 == 0 {
		switch {
		case e.Fault(FaultMDSReset):
			fw.mode = "reset"
		case e.Fault(FaultMDSTruncated):
			fw.mode = "truncated"
		}
	}
	return fw
}

// faultWriter notes the cookies the switch issues and cuts the answer.
type faultWriter struct {
	http.ResponseWriter
	t     *mdsTransport
	mode  string
	noted bool
	done  bool
}

func (f *faultWriter) note() {
	if f.noted {
		return
	}
	f.noted = true
	for _, sc := range f.Header()["Set-Cookie"] {
		if c, err := http.ParseSetCookie(sc); err == nil && c.Name == "nxapi_auth" {
			f.t.issued.Store(c.Value, time.Now())
		}
	}
}

func (f *faultWriter) WriteHeader(code int) {
	f.note()
	f.ResponseWriter.WriteHeader(code)
}

func (f *faultWriter) Write(p []byte) (int, error) {
	f.note()
	switch f.mode {
	case "reset":
		// Promise the whole answer, send half, drop the connection.
		f.Header().Set("Content-Length", fmt.Sprint(len(p)))
		f.ResponseWriter.Write(p[:len(p)/2])
		if fl, ok := f.ResponseWriter.(http.Flusher); ok {
			fl.Flush()
		}
		panic(http.ErrAbortHandler)
	case "truncated":
		if f.done {
			return len(p), nil
		}
		f.done = true
		f.ResponseWriter.Write(p[:len(p)/2])
		return len(p), nil
	}
	return f.ResponseWriter.Write(p)
}
