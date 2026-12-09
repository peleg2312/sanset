package httpx

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// tlsServer starts an httptest TLS server with cfg's version and cipher
// limits and counts handshakes (ClientHellos).
func tlsServer(t *testing.T, limit func(*tls.Config)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hellos atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }))
	srv.Config.ErrorLog = nil
	srv.TLS = &tls.Config{}
	if limit != nil {
		limit(srv.TLS)
	}
	srv.TLS.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { hellos.Add(1); return nil, nil }
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, &hellos
}

func caFile(t *testing.T, srv *httptest.Server, der bool) string {
	t.Helper()
	f := t.TempDir() + "/ca.crt"
	b := srv.Certificate().Raw
	if !der {
		b = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b})
	}
	if err := os.WriteFile(f, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// Old gear: TLS 1.0/1.1 only, or only RSA key exchange (dropped from Go's
// defaults in 1.22). Refused with a hint at tls_legacy; works with it.
func TestTLSLegacyGear(t *testing.T) {
	tests := []struct {
		name  string
		limit func(*tls.Config)
	}{
		{"TLS 1.1 only (UCS Manager 2.x, NX-API with nxapi ssl protocols TLSv1.1)", func(c *tls.Config) { c.MaxVersion = tls.VersionTLS11 }},
		{"TLS 1.0 only", func(c *tls.Config) { c.MaxVersion = tls.VersionTLS10 }},
		{"TLS 1.2 with RSA key exchange only", func(c *tls.Config) {
			c.MaxVersion = tls.VersionTLS12
			c.CipherSuites = []uint16{tls.TLS_RSA_WITH_AES_128_CBC_SHA, tls.TLS_RSA_WITH_AES_256_GCM_SHA384}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := tlsServer(t, func(c *tls.Config) { c.MinVersion = tls.VersionTLS10; tc.limit(c) })
			ca := caFile(t, srv, false)
			c, err := New(Options{BaseURL: srv.URL, CAFile: ca})
			if err != nil {
				t.Fatal(err)
			}
			err = c.GetJSON(context.Background(), "/x", nil)
			var ce *ConnError
			if err == nil || !errors.As(err, &ce) || !strings.Contains(err.Error(), "tls_legacy: true") {
				t.Fatalf("want a refused handshake hinting at tls_legacy, got %v", err)
			}
			c, _ = New(Options{BaseURL: srv.URL, CAFile: ca, LegacyTLS: true})
			var out struct{ OK bool }
			if err := c.GetJSON(context.Background(), "/x", &out); err != nil || !out.OK {
				t.Fatalf("with LegacyTLS: %v %+v", err, out)
			}
		})
	}
}

// A certificate that does not verify is not tried again (the same check
// fails again), and the error says what to set.
func TestCertErrorsHintAndNoRetry(t *testing.T) {
	srv, hellos := tlsServer(t, nil)
	tests := []struct {
		name, ca, serverName, want string
	}{
		{"no ca_file", "", "", "set ca_file"},
		{"name not on the certificate", caFile(t, srv, false), "array.example.local", "tls_server_name array.example.local"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hellos.Store(0)
			c, err := New(Options{BaseURL: srv.URL, CAFile: tc.ca, TLSServerName: tc.serverName, Retries: 3})
			if err != nil {
				t.Fatal(err)
			}
			err = c.GetJSON(context.Background(), "/x", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want hint %q", err, tc.want)
			}
			if n := hellos.Load(); n != 1 {
				t.Fatalf("%d handshakes, want 1 (no retry of a certificate failure)", n)
			}
		})
	}
}

// A Windows-exported .cer (DER) CA file is read like PEM.
func TestCAFileDER(t *testing.T) {
	srv, _ := tlsServer(t, nil)
	c, err := New(Options{BaseURL: srv.URL, CAFile: caFile(t, srv, true)})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.GetJSON(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	junk := t.TempDir() + "/junk.crt"
	os.WriteFile(junk, []byte("not a certificate"), 0o600)
	if _, err := New(Options{BaseURL: srv.URL, CAFile: junk}); err == nil || !strings.Contains(err.Error(), "no certificates") {
		t.Fatalf("junk CA file: %v", err)
	}
}

func TestConnectionHints(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer plain.Close()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().String()
	ln.Close()
	tests := []struct{ name, url, want string }{
		{"https to a plain HTTP port", "https://" + plain.Listener.Addr().String(), "use http://"},
		{"nothing listens", "http://" + closed, "nothing listens"},
	}
	for _, tc := range tests {
		c, _ := New(Options{BaseURL: tc.url})
		err := c.GetJSON(context.Background(), "/x", nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
	// The hint keeps the error a net.Error (NoTimeoutRetry, live-read fail-fast).
	err := explain(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}, Options{})
	var ne net.Error
	if !errors.As(err, &ne) {
		t.Fatal("ConnError must unwrap to the net error")
	}
}

// A session that expired redirects to a login page: the error says so
// instead of "invalid character '<'", and the page is not asked again.
func TestHTMLAnswerExplained(t *testing.T) {
	var n atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/x", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.Redirect(w, r, "/ui/login.html?next=/api/x", http.StatusFound)
	})
	mux.HandleFunc("/ui/login.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte("<!DOCTYPE html><html><head><title>Unisphere Login</title></head></html>"))
	})
	mux.HandleFunc("/api/proxy", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Write([]byte("<html><head><title>502 Bad Gateway</title></head></html>"))
	})
	mux.HandleFunc("/api/bad", func(w http.ResponseWriter, r *http.Request) { n.Add(1); w.Write([]byte(`{"a":`)) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, Retries: 2})
	tests := []struct{ path, want string }{
		{"/api/x", `titled "Unisphere Login" after a redirect to /ui/login.html`},
		{"/api/proxy", `titled "502 Bad Gateway": a login page, or a proxy`},
	}
	for _, tc := range tests {
		n.Store(0)
		var v map[string]any
		err := c.GetJSON(context.Background(), tc.path, &v)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.path, err, tc.want)
		}
		if n.Load() != 1 {
			t.Errorf("%s: asked %d times, want 1", tc.path, n.Load())
		}
	}
	var v map[string]any
	if err := c.GetJSON(context.Background(), "/api/bad", &v); err == nil || strings.Contains(err.Error(), "HTML") {
		t.Errorf("malformed JSON is not HTML: %v", err)
	}
}

func TestContentEncodings(t *testing.T) {
	full := `{"ok":true}`
	var zb, fb bytes.Buffer
	zw := zlib.NewWriter(&zb)
	zw.Write([]byte(full))
	zw.Close()
	fw, _ := flate.NewWriter(&fb, flate.DefaultCompression)
	fw.Write([]byte(full))
	fw.Close()
	tests := []struct {
		name    string
		handler func(w http.ResponseWriter)
		decode  bool
	}{
		{"gzip header, 204 no body", func(w http.ResponseWriter) { w.Header().Set("Content-Encoding", "gzip"); w.WriteHeader(204) }, false},
		{"gzip header, 200 empty body", func(w http.ResponseWriter) { w.Header().Set("Content-Encoding", "gzip") }, false},
		{"deflate (zlib)", func(w http.ResponseWriter) { w.Header().Set("Content-Encoding", "deflate"); w.Write(zb.Bytes()) }, true},
		{"deflate (raw)", func(w http.ResponseWriter) { w.Header().Set("Content-Encoding", "deflate"); w.Write(fb.Bytes()) }, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { tc.handler(w) }))
			defer srv.Close()
			c, _ := New(Options{BaseURL: srv.URL})
			if !tc.decode {
				if err := c.GetJSON(context.Background(), "/x", nil); err != nil {
					t.Fatal(err)
				}
				return
			}
			var out struct{ OK bool }
			if err := c.GetJSON(context.Background(), "/x", &out); err != nil || !out.OK {
				t.Fatalf("%v %+v", err, out)
			}
		})
	}
}

// A 503 whose body claims gzip but is not: still a 503 (retried, slows the
// source), not a bare "unexpected EOF".
func TestBadlyEncodedErrorKeepsStatus(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("Service Unavailable"))
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, Retries: 1})
	err := c.GetJSON(context.Background(), "/x", nil)
	if !IsUnavailable(err) || n.Load() != 2 {
		t.Fatalf("got %v after %d calls, want a 503 tried twice", err, n.Load())
	}
}

// Every client gets a body idle limit unless it turns it off: a source that
// stops sending mid-answer (half-open, stalled) fails the call, which is
// retried, instead of holding the cycle to its deadline.
func TestDefaultBodyIdleTimeout(t *testing.T) {
	c, _ := New(Options{BaseURL: "http://127.0.0.1:1"})
	if c.opt.BodyIdleTimeout != DefaultBodyIdleTimeout {
		t.Fatalf("default %v", c.opt.BodyIdleTimeout)
	}
	c, _ = New(Options{BaseURL: "http://127.0.0.1:1", BodyIdleTimeout: -1})
	if c.opt.BodyIdleTimeout > 0 {
		t.Fatal("negative must turn it off")
	}
}

type countWrap struct{ n *atomic.Int32 }

func (w countWrap) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("must not be used directly")
}
func (w countWrap) WrapTransport(base http.RoundTripper) http.RoundTripper {
	return rtFunc(func(r *http.Request) (*http.Response, error) { w.n.Add(1); return base.RoundTrip(r) })
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The probe wraps the transport httpx builds: the source's CA,
// tls_server_name and header timeout still apply (they did not when the
// probe handed in a transport of its own).
func TestTransportWrapperKeepsSourceSettings(t *testing.T) {
	srv, _ := tlsServer(t, nil)
	ca := caFile(t, srv, false)
	var n atomic.Int32
	c, err := New(Options{BaseURL: srv.URL, CAFile: ca, TLSServerName: "example.com", Transport: countWrap{&n}})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.GetJSON(context.Background(), "/x", nil); err != nil || n.Load() != 1 {
		t.Fatalf("%v, wrapped calls %d", err, n.Load())
	}
	c, _ = New(Options{BaseURL: srv.URL, CAFile: ca, TLSServerName: "not-on-cert.local", Transport: countWrap{&n}})
	if err := c.GetJSON(context.Background(), "/x", nil); err == nil {
		t.Fatal("tls_server_name was not applied under the wrapper")
	}
	// Header timeout applies under the wrapper too.
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(2 * time.Second) }))
	defer hang.Close()
	c, _ = New(Options{BaseURL: hang.URL, ResponseHeaderTimeout: 100 * time.Millisecond, Transport: countWrap{&n}})
	t0 := time.Now()
	if err := c.GetJSON(context.Background(), "/x", nil); err == nil || time.Since(t0) > time.Second {
		t.Fatalf("header timeout not applied: %v after %v", err, time.Since(t0))
	}
}
