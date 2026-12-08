package httpx

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestResponseHeaderTimeout(t *testing.T) {
	// Accepts TCP, reads the request, never answers.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				buf := make([]byte, 4096)
				for {
					if _, err := c.Read(buf); err != nil {
						return
					}
				}
			}()
		}
	}()
	c, _ := New(Options{BaseURL: "http://" + ln.Addr().String(), ResponseHeaderTimeout: 150 * time.Millisecond})
	done := make(chan error, 1)
	go func() { done <- c.GetJSON(context.Background(), "/x", nil) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want a timeout error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request hung past the response header timeout")
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"", 0, false},
		{"5", 5 * time.Second, true},
		{" 0 ", 0, true},
		{"3600", MaxRetryAfter, true},
		{"-4", 0, true},
		{now.Add(20 * time.Second).Format(http.TimeFormat), 20 * time.Second, true},
		{now.Add(time.Hour).Format(http.TimeFormat), MaxRetryAfter, true},
		{now.Add(-time.Hour).Format(http.TimeFormat), 0, true},
		{"soon", 0, false},
	}
	for _, tc := range tests {
		got, ok := parseRetryAfter(tc.in, now)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%q: got %v %v, want %v %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestBodyRetryAfter(t *testing.T) {
	tests := []struct {
		body string
		want time.Duration
		ok   bool
	}{
		{`{"retry_after_ms": 1500}`, 1500 * time.Millisecond, true},
		{`{"retry_after_ms": 999999}`, MaxRetryAfter, true},
		{`{"message":"slow down"}`, 0, false},
		{`not json`, 0, false},
	}
	for _, tc := range tests {
		got, ok := bodyRetryAfter([]byte(tc.body))
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: got %v %v", tc.body, got, ok)
		}
	}
}

func TestRetryBehaviour(t *testing.T) {
	gz := func(s string) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		w.Write([]byte(s))
		w.Close()
		return b.Bytes()
	}
	full := []byte(`{"ok":true,"pad":"0123456789012345678901234567890123456789"}`)
	tests := []struct {
		name      string
		method    string
		first     func(w http.ResponseWriter)
		wantCalls int32
		wantErr   bool
	}{
		{"429 body retry_after_ms", http.MethodGet, func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"retry_after_ms": 10}`))
		}, 2, false},
		{"503 http-date", http.MethodGet, func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", time.Now().Add(-time.Second).UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusServiceUnavailable)
		}, 2, false},
		{"400 with Retry-After is not retried", http.MethodGet, func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusBadRequest)
		}, 1, true},
		{"GET body cut mid-stream", http.MethodGet, func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", strconv.Itoa(len(full)))
			w.Write(full[:20])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}, 2, false},
		{"POST body cut is not retried", http.MethodPost, func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", strconv.Itoa(len(full)))
			w.Write(full[:20])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}, 1, true},
		{"x-gzip upper case", http.MethodGet, func(w http.ResponseWriter) {
			w.Header().Set("Content-Encoding", "X-GZIP")
			w.Write(gz(string(full)))
		}, 1, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if n.Add(1) == 1 {
					tc.first(w)
					return
				}
				w.Write(full)
			}))
			defer srv.Close()
			c, _ := New(Options{BaseURL: srv.URL, Retries: 2, PostAllowlist: []string{"/x"}})
			var out struct{ OK bool }
			var err error
			if tc.method == http.MethodGet {
				err = c.GetJSON(context.Background(), "/x", &out)
			} else {
				err = c.PostJSON(context.Background(), "/x", map[string]int{}, &out)
			}
			if (err != nil) != tc.wantErr || n.Load() != tc.wantCalls {
				t.Fatalf("err %v after %d calls, want err=%v after %d", err, n.Load(), tc.wantErr, tc.wantCalls)
			}
			if !tc.wantErr && !out.OK {
				t.Fatalf("decoded %+v", out)
			}
		})
	}
}

func TestTLSServerName(t *testing.T) {
	// httptest's certificate is for "example.com" and 127.0.0.1.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer srv.Close()
	pemFile := t.TempDir() + "/ca.pem"
	if err := os.WriteFile(pemFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, serverName string
		ok               bool
	}{
		{"by IP, no name", "", true},
		{"name on the cert", "example.com", true},
		{"name not on the cert", "array.example.local", false},
	}
	for _, tc := range tests {
		c, err := New(Options{BaseURL: srv.URL, CAFile: pemFile, TLSServerName: tc.serverName})
		if err != nil {
			t.Fatal(err)
		}
		err = c.GetJSON(context.Background(), "/", nil)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err %v", tc.name, err)
		}
	}
}

func TestCleanupContext(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	ctx, done := CleanupContext(parent)
	defer done()
	if ctx.Err() != nil {
		t.Fatal("cleanup context must outlive a cancelled parent")
	}
	dl, ok := ctx.Deadline()
	if !ok || time.Until(dl) > CleanupTimeout || time.Until(dl) < CleanupTimeout-time.Second {
		t.Fatalf("deadline %v %v, want about %v", dl, ok, CleanupTimeout)
	}
}

// A 429 or 503 slows every call to the source (the shared budget), not only
// the retry of the call that got it; other errors do not.
func TestBusyAnswerSlowsWholeSource(t *testing.T) {
	for _, tc := range []struct {
		code int
		slow bool
	}{{429, true}, {503, true}, {500, false}, {404, false}} {
		t.Run(strconv.Itoa(tc.code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(tc.code)
			}))
			defer srv.Close()
			c, _ := New(Options{BaseURL: srv.URL, Retries: 0, Source: "test", Instance: "t1"})
			_ = c.GetJSON(context.Background(), "/x", nil)
			st := c.Budget().State()
			if got := st.Slowed > 0; got != tc.slow {
				t.Fatalf("slowed %v, want %v (%+v)", got, tc.slow, st)
			}
			if tc.slow && st.SlowedUntil.IsZero() {
				t.Fatal("no slow window")
			}
		})
	}
}

// TestBodyIdleTimeout: a slow answer that keeps sending finishes however long
// it takes; one that stops sending fails after BodyIdleTimeout and is tried
// again (a GET), not held until the cycle's deadline.
func TestBodyIdleTimeout(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		fl := w.(http.Flusher)
		w.Write([]byte(`{"items":[`))
		fl.Flush()
		for i := 0; i < 8; i++ { // 8 x 60 ms: far longer than the idle limit in total
			time.Sleep(60 * time.Millisecond)
			if i > 0 {
				w.Write([]byte(","))
			}
			w.Write([]byte(strconv.Itoa(i)))
			fl.Flush()
		}
		if r.URL.Path == "/stall" && n == 1 {
			select { // stops sending, keeps the connection open
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		w.Write([]byte(`]}`))
	}))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, Retries: 1, BodyIdleTimeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Items []int }
	t0 := time.Now()
	if err := c.GetJSON(context.Background(), "/slow", &v); err != nil || len(v.Items) != 8 {
		t.Fatalf("slow but steady: %v %v", err, v.Items)
	}
	if d := time.Since(t0); d < 400*time.Millisecond {
		t.Fatalf("answer took %s, want the slow server's pace", d)
	}
	calls.Store(0)
	v.Items = nil
	t0 = time.Now()
	if err := c.GetJSON(context.Background(), "/stall", &v); err != nil || len(v.Items) != 8 {
		t.Fatalf("stalled then retried: %v %v", err, v.Items)
	}
	if calls.Load() != 2 || time.Since(t0) > 4*time.Second {
		t.Fatalf("calls %d in %s", calls.Load(), time.Since(t0))
	}
	c.opt.Retries = 0
	calls.Store(0)
	err = c.GetJSON(context.Background(), "/stall", &v)
	if !errors.Is(err, ErrStalled) {
		t.Fatalf("stalled: %v", err)
	}
}
