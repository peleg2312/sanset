package httpx

import (
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestReadOnlyGuard(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, PostAllowlist: []string{"/query"}})

	tests := []struct {
		name    string
		path    string
		wantErr error
	}{
		{"allowlisted post", "/query?x=1", nil},
		{"other post refused", "/delete", ErrNotReadOnly},
	}
	for _, tc := range tests {
		err := c.PostJSON(context.Background(), tc.path, map[string]int{}, nil)
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: err %v, want %v", tc.name, err, tc.wantErr)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("server saw %d requests, want 1 (refused write must not be sent)", hits.Load())
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		gz.Write([]byte(`{"ok":true}`))
		gz.Close()
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, Retries: 2})
	var out struct{ OK bool }
	if err := c.GetJSON(context.Background(), "/x", &out); err != nil || !out.OK {
		t.Fatalf("got %+v, %v", out, err)
	}
	st := c.Stats()
	if st.Calls != 2 || st.Bytes == 0 {
		t.Fatalf("stats %+v, want 2 calls and some bytes", st)
	}
}

func TestNoRetryOn4xx(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.Error(w, "nope", http.StatusForbidden)
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, Retries: 3})
	err := c.GetJSON(context.Background(), "/x", nil)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 403 || n.Load() != 1 {
		t.Fatalf("err %v after %d calls", err, n.Load())
	}
}
