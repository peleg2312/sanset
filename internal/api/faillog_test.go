package api

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// A 5xx the handler did not log itself still has a line, with route, status
// and the start of what the UI was told.
func TestFiveXXIsLogged(t *testing.T) {
	buf := captureLog(t)
	h := timing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusBadGateway, errString("victoriametrics: connection refused"))
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/vms/vc1/vm01573/latency", nil))
	out := buf.String()
	for _, want := range []string{"server error", "status=502", "connection refused", "route=/api/vms/..."} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "vm01573") {
		t.Errorf("route must not carry a VM name:\n%s", out)
	}
}

func TestOKAndProbesAreNotLogged(t *testing.T) {
	buf := captureLog(t)
	h := timing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			http.Error(w, "warming", 503)
			return
		}
		w.Write([]byte("ok"))
	}))
	for _, p := range []string{"/api/x", "/readyz"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil))
	}
	if buf.Len() != 0 {
		t.Fatalf("logged: %s", buf.String())
	}
}

func TestHandlerPanicIsLoggedAndAnswered(t *testing.T) {
	buf := captureLog(t)
	h := timing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]int
		m["a"] = 1
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/vms", nil))
	if rec.Code != 500 {
		t.Fatalf("status %d", rec.Code)
	}
	if out := buf.String(); !strings.Contains(out, "handler panicked") || !strings.Contains(out, "faillog_test.go") {
		t.Fatalf("no panic line with a stack:\n%s", out)
	}
}

func miniSnaps(t *testing.T) *Snapshots {
	t.Helper()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	return snaps
}

// A caller that leaves is not an ERROR "query failed"; a query that runs out
// of the 10 s is a 504 that says so, not a 500 with no reason.
func TestSnapCanceledAndTimedOut(t *testing.T) {
	s := &Server{Snaps: miniSnaps(t)}
	buf := captureLog(t)

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	s.snap(func(w http.ResponseWriter, r *http.Request, _ *topology.Snapshot) (any, error) {
		return nil, fmt.Errorf("read vms: %w", context.Canceled)
	})(rec, httptest.NewRequest("GET", "/api/vms", nil).WithContext(gone))
	if strings.Contains(buf.String(), "ERROR") || rec.Body.Len() != 0 {
		t.Fatalf("a caller that left is logged or answered: %q %q", buf.String(), rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.snap(func(w http.ResponseWriter, r *http.Request, _ *topology.Snapshot) (any, error) {
		return nil, fmt.Errorf("read vms: %w", context.DeadlineExceeded)
	})(rec, httptest.NewRequest("GET", "/api/vms", nil))
	if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), "10 s") {
		t.Fatalf("timeout answer: %d %s", rec.Code, rec.Body.String())
	}
	if out := buf.String(); !strings.Contains(out, "ran out of time") || !strings.Contains(out, "route=/api/vms") {
		t.Fatalf("timeout not logged with its route:\n%s", out)
	}
}
