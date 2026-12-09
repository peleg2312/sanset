package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A failed topology download says why, not only the status: the log line
// "topology fetch failed" used to read "collector: HTTP 503".
func TestFetchErrorCarriesCollectorReason(t *testing.T) {
	coll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"Error":"the leading collector sanset-collector-0 does not answer"}`, http.StatusServiceUnavailable)
	}))
	defer coll.Close()
	s := &Snapshots{Dir: t.TempDir()}
	err := s.fetch(context.Background(), coll.URL, coll.Client())
	if err == nil || !strings.Contains(err.Error(), "HTTP 503") || !strings.Contains(err.Error(), "does not answer") {
		t.Fatalf("err = %v, want the status and the collector's reason", err)
	}
}
