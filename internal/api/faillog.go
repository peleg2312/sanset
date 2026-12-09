package api

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

// failWriter remembers the status and the first bytes of an answer so a 5xx
// can be logged with what the caller was told. It passes Flush and Unwrap on
// (streams, http.ResponseController).
type failWriter struct {
	http.ResponseWriter
	code  int
	wrote bool
	head  bytes.Buffer
}

func (f *failWriter) WriteHeader(c int) {
	if !f.wrote {
		f.code, f.wrote = c, true
	}
	f.ResponseWriter.WriteHeader(c)
}

func (f *failWriter) Write(b []byte) (int, error) {
	if !f.wrote {
		f.code, f.wrote = http.StatusOK, true
	}
	if f.code >= 500 && f.head.Len() < 300 {
		f.head.Write(b[:min(len(b), 300-f.head.Len())])
	}
	return f.ResponseWriter.Write(b)
}

func (f *failWriter) Flush() {
	if fl, ok := f.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (f *failWriter) Unwrap() http.ResponseWriter { return f.ResponseWriter }

// quietPaths are probes that answer 503 on purpose (warming, no snapshot yet)
// every few seconds; their status is the signal, a log line each would be noise.
func quietPath(p string) bool { return p == "/readyz" || p == "/healthz" }

// logFailures runs serve with a recording writer. A handler that panics gets
// a logged stack and a 500 (net/http would only print it to stderr and cut the
// connection); any 5xx is logged once with route, status, duration and the
// start of the answer, so "502 in the UI" has a matching line in kubectl logs
// whatever the handler did or did not log itself. Identical lines are
// summarised by the logger (internal/logx).
func logFailures(w http.ResponseWriter, r *http.Request, t0 time.Time, serve func(http.ResponseWriter)) {
	fw := &failWriter{ResponseWriter: w}
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			slog.Error("api: handler panicked", "method", r.Method, "route", routeOf(r), "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			if !fw.wrote {
				http.Error(fw, "internal error", http.StatusInternalServerError)
			}
			fw.code = http.StatusInternalServerError
			return
		}
		if fw.code >= 500 && !quietPath(r.URL.Path) {
			slog.Warn("api: answered with a server error", "method", r.Method, "route", routeOf(r), "status", fw.code,
				"duration", time.Since(t0).Round(time.Millisecond).String(), "answer", strings.TrimSpace(fw.head.String()))
		}
	}()
	serve(fw)
}

// routeOf is the mux pattern ("GET /api/vms/{vc}/{name}"), not the path:
// one line per route, not one per VM name.
func routeOf(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	// The mux sets Pattern on its own copy of the request when a guard in
	// front replaced it: keep the first two segments, not a VM name.
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3)
	if len(parts) > 2 {
		return "/" + parts[0] + "/" + parts[1] + "/..."
	}
	return r.URL.Path
}
