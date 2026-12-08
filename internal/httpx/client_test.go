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

type recObs struct{ got []Response }

func (r *recObs) Observe(x Response) { r.got = append(r.got, x) }

func TestObserverSeesDecompressedAnswers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			w.Write([]byte(`{"a":"0123456789"}`))
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		gz.Write([]byte(`{"ok":true}`))
		gz.Close()
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, PostAllowlist: []string{"/login"}})
	obs := &recObs{}
	ctx := WithObserver(context.Background(), obs)
	var out map[string]any
	if err := c.GetJSON(ctx, "/x?y=1", &out); err != nil {
		t.Fatal(err)
	}
	if err := c.PostJSON(ctx, "/login", map[string]string{"password": "s3cret"}, &out); err != nil {
		t.Fatal(err)
	}
	_ = c.PostJSON(ctx, "/delete", nil, nil) // refused: never sent, never observed
	old := MaxObserved
	MaxObserved = 5
	defer func() { MaxObserved = old }()
	if err := c.GetJSON(ctx, "/big", &out); err != nil {
		t.Fatal(err)
	}
	if len(obs.got) != 3 {
		t.Fatalf("observed %d answers, want 3", len(obs.got))
	}
	if g := obs.got[0]; g.Method != "GET" || g.Path != "/x?y=1" || g.Status != 200 || string(g.Body) != `{"ok":true}` || g.Truncated {
		t.Errorf("first: %+v %s", g, g.Body)
	}
	if g := obs.got[1]; g.Method != "POST" || string(g.Body) != `{"ok":true}` {
		t.Errorf("login answer: %+v %s", g, g.Body)
	}
	if g := obs.got[2]; string(g.Body) != `{"a":` || !g.Truncated {
		t.Errorf("capped: %q truncated %v", g.Body, g.Truncated)
	}
	// Without an observer nothing changes.
	if err := c.GetJSON(context.Background(), "/x", &out); err != nil || len(obs.got) != 3 {
		t.Fatalf("plain context observed: %v %d", err, len(obs.got))
	}
}
