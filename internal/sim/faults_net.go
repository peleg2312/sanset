package sim

// Transport faults (docs/simulation.md, "Transport faults"): the ways a real
// source fails below the data, for any fake source. Turned on at start with
// -fault net-<mode> (hits aria-1, kuparashit and ocp-1: one instance of
// several down) or at run time by writing "<source> <mode>" lines into
// <dir>/netfaults (read every 2 s; an empty file or "<source> ok" ends it),
// so the collector can be watched going from healthy to failing and back.
//
// Modes:
//   refused   nothing listens on the port (connection refused)
//   tls-ca    a certificate from a CA the collector does not trust
//   tls-plain the port answers plain HTTP, not TLS
//   tls-hang  the TCP connection opens, the TLS handshake never answers
//   hang      headers never come (the request waits until the client gives up)
//   drip      the answer comes at 1 KB every 2 s (a slow link or a busy proxy)
//   truncate  the answer stops halfway and the connection closes
//   reset     the connection is reset before any answer
//   html      200 with a proxy's HTML sign-in page instead of data
//   redirect  302 to a sign-in page (an SSO proxy in front of the API)
//   401 403   sign-in refused, access denied
//   429       too many requests, Retry-After 30
//   503       service unavailable
//   500       internal error with a Java stack trace

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Net fault modes for -fault (each net-<mode>).
var NetFaultModes = []string{"refused", "tls-ca", "tls-plain", "tls-hang", "hang", "drip", "truncate", "reset", "html", "redirect", "401", "403", "429", "503", "500"}

// NetFaultTargets are the sources a -fault net-<mode> hits.
var NetFaultTargets = []string{"aria-1", "kuparashit", "ocp-1"}

func init() {
	for _, m := range NetFaultModes {
		FaultModes = append(FaultModes, "net-"+m)
	}
}

// NetFaults holds the transport fault per source.
type NetFaults struct {
	mu   sync.RWMutex
	file map[string]string // from the netfaults file, wins over -fault
}

var netFaults = &NetFaults{file: map[string]string{}}

// netMode is the transport fault for source, or "".
func (e *Estate) netMode(source string) string {
	netFaults.mu.RLock()
	m, ok := netFaults.file[source]
	netFaults.mu.RUnlock()
	if ok {
		if m == "ok" {
			return ""
		}
		return m
	}
	for _, t := range NetFaultTargets {
		if t != source {
			continue
		}
		for _, m := range NetFaultModes {
			if e.Fault("net-" + m) {
				return m
			}
		}
	}
	return ""
}

// WatchNetFaults reads path every 2 s for "<source> <mode>" lines.
func WatchNetFaults(path string) {
	var last string
	for {
		b, _ := os.ReadFile(path)
		if s := string(b); s != last {
			last = s
			m := map[string]string{}
			sc := bufio.NewScanner(strings.NewReader(s))
			for sc.Scan() {
				f := strings.Fields(sc.Text())
				if len(f) == 2 && !strings.HasPrefix(f[0], "#") {
					m[f[0]] = f[1]
				}
			}
			netFaults.mu.Lock()
			netFaults.file = m
			netFaults.mu.Unlock()
			log.Printf("net faults from %s: %v", path, m)
		}
		time.Sleep(2 * time.Second)
	}
}

// NetListener wraps a source's TLS listener for the connection-level modes
// (refused, tls-ca, tls-plain, tls-hang, reset). addr and cfg re-open it
// after "refused" ends.
func (e *Estate) NetListener(source string, ln net.Listener, addr string, cfg *tls.Config) net.Listener {
	fl := &faultListener{e: e, source: source, addr: addr, cfg: cfg, conns: make(chan net.Conn), done: make(chan struct{})}
	go fl.run(ln)
	return fl
}

type faultListener struct {
	e      *Estate
	source string
	addr   string
	cfg    *tls.Config
	conns  chan net.Conn
	done   chan struct{}
}

func (f *faultListener) run(ln net.Listener) {
	for {
		if f.e.netMode(f.source) == "refused" {
			ln.Close()
			for f.e.netMode(f.source) == "refused" {
				time.Sleep(time.Second)
			}
			var err error
			for {
				if ln, err = net.Listen("tcp", f.addr); err == nil {
					ln = tls.NewListener(ln, f.cfg)
					break
				}
				time.Sleep(time.Second)
			}
		}
		// Accept in the background so a switch to "refused" closes the port at once.
		type res struct {
			c   net.Conn
			err error
		}
		ch := make(chan res, 1)
		go func(l net.Listener) { c, err := l.Accept(); ch <- res{c, err} }(ln)
		var r res
	wait:
		for {
			select {
			case r = <-ch:
				break wait
			case <-time.After(time.Second):
				if f.e.netMode(f.source) == "refused" {
					ln.Close()
					r = <-ch
					if r.c != nil {
						r.c.Close()
					}
					r = res{}
					break wait
				}
			}
		}
		if r.c == nil {
			if r.err != nil && f.e.netMode(f.source) != "refused" {
				time.Sleep(100 * time.Millisecond)
			}
			continue
		}
		c := r.c
		tc, ok := c.(*tls.Conn)
		if !ok {
			f.conns <- c
			continue
		}
		raw := tc.NetConn()
		switch f.e.netMode(f.source) {
		case "tls-ca":
			c = tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{otherCert()}})
		case "tls-plain":
			go func() {
				raw.SetDeadline(time.Now().Add(5 * time.Second))
				buf := make([]byte, 512)
				raw.Read(buf)
				fmt.Fprint(raw, "HTTP/1.1 400 Bad Request\r\nContent-Type: text/plain\r\nConnection: close\r\n\r\nClient sent an HTTP request to an HTTPS server.\n")
				raw.Close()
			}()
			continue
		case "tls-hang":
			go func() { // read the hello, answer nothing, close after 10 min
				buf := make([]byte, 4096)
				raw.SetDeadline(time.Now().Add(10 * time.Minute))
				for {
					if _, err := raw.Read(buf); err != nil {
						raw.Close()
						return
					}
				}
			}()
			continue
		case "reset":
			if t, ok := raw.(*net.TCPConn); ok {
				t.SetLinger(0)
			}
			raw.Close()
			continue
		}
		f.conns <- c
	}
}

func (f *faultListener) Accept() (net.Conn, error) {
	select {
	case c := <-f.conns:
		return c, nil
	case <-f.done:
		return nil, net.ErrClosed
	}
}
func (f *faultListener) Close() error   { close(f.done); return nil }
func (f *faultListener) Addr() net.Addr { return fakeAddr(f.addr) }

type fakeAddr string

func (a fakeAddr) Network() string { return "tcp" }
func (a fakeAddr) String() string  { return string(a) }

var (
	otherOnce sync.Once
	other     tls.Certificate
)

// otherCert is a self-signed certificate that is not in ca.pem.
func otherCert() tls.Certificate {
	otherOnce.Do(func() { other = SelfSignedCert(365) })
	return other
}

// SelfSignedCert is set by sansim (its own generator), so the sim package
// needs no crypto code of its own.
var SelfSignedCert func(days int) tls.Certificate

// netHTTP answers the request-level modes; false lets the request through.
func (e *Estate) netHTTP(source string, w http.ResponseWriter, r *http.Request) bool {
	switch e.netMode(source) {
	case "hang":
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Minute):
		}
		return true
	case "html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Corporate Proxy - Sign in</title></head><body><form method="post" action="/login"><input name="user"><input type="password" name="pw"></form></body></html>`)
		return true
	case "redirect":
		http.Redirect(w, r, "/sso/login?return="+r.URL.Path, http.StatusFound)
		return true
	case "401":
		w.Header().Set("WWW-Authenticate", `Bearer realm="sansim"`)
		http.Error(w, `{"message":"Authentication failed: the token is not valid"}`, http.StatusUnauthorized)
		return true
	case "403":
		http.Error(w, `{"message":"forbidden: user cannot list this resource"}`, http.StatusForbidden)
		return true
	case "429":
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Too many requests", http.StatusTooManyRequests)
		return true
	case "503":
		http.Error(w, "<html><body><h1>503 Service Unavailable</h1>No server is available to handle this request.</body></html>", http.StatusServiceUnavailable)
		return true
	case "500":
		http.Error(w, "java.lang.NullPointerException\n\tat com.vendor.api.Handler.get(Handler.java:42)", http.StatusInternalServerError)
		return true
	case "drip", "truncate":
		rec := &bufWriter{h: http.Header{}, code: 200}
		// The real answer without compression, then sent slowly or cut.
		r.Header.Del("Accept-Encoding")
		return e.netSend(source, w, r, rec)
	}
	return false
}

// bufWriter holds the real answer for drip and truncate.
type bufWriter struct {
	h    http.Header
	code int
	b    []byte
}

func (b *bufWriter) Header() http.Header         { return b.h }
func (b *bufWriter) WriteHeader(c int)           { b.code = c }
func (b *bufWriter) Write(p []byte) (int, error) { b.b = append(b.b, p...); return len(p), nil }

// netNext is each source's real handler, for drip and truncate (set by Outage).
var (
	netNextMu sync.Mutex
	netNext   = map[string]http.Handler{}
)

func (e *Estate) netSend(source string, w http.ResponseWriter, r *http.Request, rec *bufWriter) bool {
	netNextMu.Lock()
	h := netNext[source]
	netNextMu.Unlock()
	if h == nil {
		return false
	}
	h.ServeHTTP(rec, r)
	for k, v := range rec.h {
		w.Header()[k] = v
	}
	w.Header().Del("Content-Encoding")
	w.Header().Set("Content-Length", fmt.Sprint(len(rec.b)))
	w.WriteHeader(rec.code)
	fl, _ := w.(http.Flusher)
	if e.netMode(source) == "truncate" {
		w.Write(rec.b[:len(rec.b)/2])
		if fl != nil {
			fl.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
			}
		}
		return true
	}
	for i := 0; i < len(rec.b); i += 1024 {
		w.Write(rec.b[i:min(i+1024, len(rec.b))])
		if fl != nil {
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
			return true
		case <-time.After(2 * time.Second):
		}
	}
	return true
}
