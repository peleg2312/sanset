package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// An API with no snapshot whose collector holds one of another schema (a
// half-done upgrade) or does not answer says so on every page, not only
// "waiting for the collector's first topology snapshot", which never comes.
func TestNoSnapshotSaysWhy(t *testing.T) {
	col := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "snapshot schema 21, you read 22", http.StatusConflict)
	}))
	defer col.Close()
	s := &Snapshots{Dir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Follow(ctx, col.URL, time.Hour, nil); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		if _, err = s.Acquire(); err != nil && strings.Contains(err.Error(), "another SANset version") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if err == nil || !errors.Is(err, ErrNoSnapshot) || !strings.Contains(err.Error(), "schema 21") || !strings.Contains(err.Error(), "Finish the upgrade") {
		t.Fatalf("no snapshot error: %v", err)
	}
	// The page answer carries it.
	rec := httptest.NewRecorder()
	(&Server{Snaps: s}).Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/summary", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "another SANset version") {
		t.Fatalf("summary %d %s", rec.Code, rec.Body.String())
	}
	if w := fetchWhy(errors.New(`Get "http://c:8080/topology.db": dial tcp 10.0.0.1:8080: connect: connection refused`), "http://c:8080"); !strings.Contains(w, "does not answer") {
		t.Errorf("refused: %s", w)
	}
}
