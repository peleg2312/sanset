package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A new pod is ready (takes traffic) once the first warm pass has ended, or
// readyWarmMax after its snapshot came in; never without a snapshot.
// /healthz (the upgrade agent's check) does not wait for the warm pass.
func TestReadyzWaitsForFirstWarm(t *testing.T) {
	code := func(h http.Handler, p string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		return rec.Code
	}
	empty := &Server{Snaps: &Snapshots{}}
	if c := code(empty.Handler(), "/readyz"); c != http.StatusServiceUnavailable {
		t.Errorf("no snapshot: %d", c)
	}

	s := &Server{Snaps: &Snapshots{}}
	if err := s.Snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Snaps.Close)
	h := s.Handler()
	if c := code(h, "/readyz"); c != http.StatusServiceUnavailable {
		t.Errorf("before the first warm pass: %d", c)
	}
	if c := code(h, "/healthz"); c != http.StatusOK {
		t.Errorf("healthz before the warm pass: %d", c)
	}
	s.warmOnce(context.Background())
	if c := code(h, "/readyz"); c != http.StatusOK {
		t.Errorf("after the first warm pass: %d", c)
	}

	// A warm pass that never ends (metrics store hanging) does not keep it out for ever.
	s2 := &Server{Snaps: &Snapshots{}}
	if err := s2.Snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s2.Snaps.Close)
	s2.Snaps.cur.Load().at = time.Now().Add(-readyWarmMax - time.Second)
	if c := code(s2.Handler(), "/readyz"); c != http.StatusOK {
		t.Errorf("past readyWarmMax: %d", c)
	}
}
