package httpx

import (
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

func writeCA(t *testing.T, srv *httptest.Server, der bool) string {
	t.Helper()
	b := srv.Certificate().Raw
	if !der {
		b = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b})
	}
	p := t.TempDir() + "/ca.cer"
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A Windows CA export (.cer) is often binary DER: it was refused with
// "no certificates in ..." and the source never started.
func TestCAFileDERAndPlainRefusal(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer srv.Close()
	for _, der := range []bool{false, true} {
		c, err := New(Options{BaseURL: srv.URL, CAFile: writeCA(t, srv, der)})
		if err != nil {
			t.Fatalf("der=%v: %v", der, err)
		}
		if err := c.GetJSON(context.Background(), "/", nil); err != nil {
			t.Fatalf("der=%v: %v", der, err)
		}
	}
	key := t.TempDir() + "/key.pem"
	os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1, 2, 3}}), 0o600)
	_, err := New(Options{BaseURL: srv.URL, CAFile: key})
	if k, s, _ := Explain(err); k != KindCAFile || !strings.Contains(s, `"PRIVATE KEY"`) {
		t.Fatalf("key as ca_file: %q %q", k, s)
	}
}

// Every transport failure names its cause in plain words (not "EOF" or
// "context deadline exceeded"), and the hopeless ones are not retried.
func TestConnectionFailuresExplained(t *testing.T) {
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer tlsSrv.Close()
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer plainSrv.Close()
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer hang.Close()
	var closes atomic.Int32
	closer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		closes.Add(1)
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}))
	defer closer.Close()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := "http://" + ln.Addr().String()
	ln.Close()

	ca := writeCA(t, tlsSrv, false)
	tests := []struct {
		name string
		opt  Options
		ctx  time.Duration
		kind string
		text string
	}{
		{"no ca_file", Options{BaseURL: tlsSrv.URL}, 0, KindTLSUnknownCA, "set ca_file"},
		{"cert for another name", Options{BaseURL: tlsSrv.URL, CAFile: ca, TLSServerName: "unisphere01.site.local"}, 0, KindTLSHostname, "example.com, 127.0.0.1"},
		{"https to http port", Options{BaseURL: strings.Replace(plainSrv.URL, "http:", "https:", 1)}, 0, KindNotTLS, "plain HTTP"},
		{"nothing listens", Options{BaseURL: dead}, 0, KindRefused, "connection refused"},
		{"no answer", Options{BaseURL: hang.URL, ResponseHeaderTimeout: 200 * time.Millisecond}, 0, KindHeaderTimeout, "did not start to answer"},
		{"cycle deadline", Options{BaseURL: hang.URL}, 300 * time.Millisecond, KindDeadline, "request sent, no answer yet"},
		{"closed", Options{BaseURL: closer.URL, Retries: 0}, 0, KindClosed, "closed the connection"},
		{"dns", Options{BaseURL: "http://unisphere.invalid"}, 0, KindDNS, "does not resolve"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.opt.Retries = 2
			if tc.kind == KindHeaderTimeout || tc.kind == KindClosed {
				tc.opt.Retries = 0
			}
			c, err := New(tc.opt)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if tc.ctx > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.ctx)
				defer cancel()
			}
			t0 := time.Now()
			err = c.GetJSON(ctx, "/univmax/restapi/version?x=1", nil)
			kind, plain, ok := Explain(err)
			if !ok || kind != tc.kind || !strings.Contains(err.Error(), tc.text) || !strings.Contains(plain, tc.text) {
				t.Fatalf("kind %q (want %q), plain %q, err %v", kind, tc.kind, plain, err)
			}
			if strings.Contains(err.Error(), "x=1") {
				t.Errorf("query leaked into the error: %v", err)
			}
			if strings.HasPrefix(tc.kind, "tls_") || tc.kind == KindNotTLS || tc.kind == KindDNS {
				if c.Stats().Calls != 1 || time.Since(t0) > 2*time.Second {
					t.Errorf("%s retried: %d calls", tc.kind, c.Stats().Calls)
				}
			}
		})
	}
}

// A server that offers only RSA key exchange (old PowerFlex gateway or
// Unisphere Tomcat): Go 1.22+ no longer offers those suites by default and
// the handshake failed.
func TestRSAKeyExchangeOnlyServer(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	srv.TLS = &tls.Config{MaxVersion: tls.VersionTLS12, CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_128_GCM_SHA256}}
	srv.StartTLS()
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, CAFile: writeCA(t, srv, false)})
	if err := c.GetJSON(context.Background(), "/", nil); err != nil {
		t.Fatal(err)
	}
}

// A TLS 1.3-only server works; a TLS 1.0-only one is explained.
func TestTLSVersions(t *testing.T) {
	for _, tc := range []struct {
		min, max uint16
		ok       bool
	}{{tls.VersionTLS13, tls.VersionTLS13, true}, {tls.VersionTLS10, tls.VersionTLS11, false}} {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
		srv.TLS = &tls.Config{MinVersion: tc.min, MaxVersion: tc.max}
		srv.StartTLS()
		c, _ := New(Options{BaseURL: srv.URL, CAFile: writeCA(t, srv, false)})
		err := c.GetJSON(context.Background(), "/", nil)
		srv.Close()
		if (err == nil) != tc.ok {
			t.Fatalf("TLS %x-%x: %v", tc.min, tc.max, err)
		}
		if err != nil {
			if k, _, _ := Explain(err); k != KindTLSHandshake {
				t.Fatalf("kind %q: %v", k, err)
			}
		}
	}
}

// Unisphere checks basic auth on every call. With a wrong password a cycle
// sent ~100 calls, each a failed sign-in: enough to lock the (AD) monitor
// account. Now: one 401, one check of the version call, then nothing until
// the password changes or AuthPause passes.
func TestWrongPasswordDoesNotLockAccount(t *testing.T) {
	var tries atomic.Int32
	good := "right"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		if pw != good {
			tries.Add(1)
			http.Error(w, `{"message":"Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	pw := "wrong"
	c, _ := New(Options{BaseURL: srv.URL, Retries: 3, AuthProbe: "/univmax/restapi/version",
		Auth: func(r *http.Request) { r.SetBasicAuth("monitor", pw) }})
	for i := 0; i < 100; i++ {
		c.GetJSON(context.Background(), "/univmax/rest/v1/systems/0001979000"+string(rune('0'+i%10))+"/volumes", nil)
	}
	if n := tries.Load(); n > 2 {
		t.Fatalf("%d failed sign-ins sent, want at most 2", n)
	}
	err := c.GetJSON(context.Background(), "/univmax/rest/v1/systems/x/volumes", nil)
	if k, s, _ := Explain(err); k != KindAuthPaused || !strings.Contains(s, "lock") {
		t.Fatalf("kind %q %q", k, s)
	}
	pw = "right" // Secret fixed: used at once
	if err := c.GetJSON(context.Background(), "/univmax/rest/v1/systems/x/volumes", nil); err != nil {
		t.Fatal(err)
	}
}

// A 401 for ONE array (no role on it) while the credentials are good must
// not pause the other arrays.
func TestOneObjectRefusedDoesNotPause(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/systems/000197900001") {
			http.Error(w, `{"message":"user has no role on 000197900001"}`, http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, AuthProbe: "/univmax/restapi/version", Auth: func(r *http.Request) { r.SetBasicAuth("monitor", "pw") }})
	for i := 0; i < 5; i++ {
		var se *StatusError
		if err := c.GetJSON(context.Background(), "/univmax/rest/v1/systems/000197900001/volumes", nil); !errors.As(err, &se) || se.Code != 401 {
			t.Fatal(err)
		}
		if err := c.GetJSON(context.Background(), "/univmax/rest/v1/systems/000197900002/volumes", nil); err != nil {
			t.Fatal(err)
		}
	}
}

// Error answers carry a plain reason, with the source's own "message".
func TestStatusPlain(t *testing.T) {
	tests := []struct {
		code       int
		body, kind string
		want       string
	}{
		{401, `{"message":"Unauthorized","httpStatusCode":401,"errorCode":0}`, KindAuth, "user name or password"},
		{403, `{"message":"Access denied: user lacks the Monitor role"}`, KindForbidden, "Monitor role"},
		{503, `{"message":"Too many concurrent requests for user monitor"}`, KindSessions, "concurrent"},
		{500, `{"message":"The number of sessions exceeded the maximum allowed","httpStatusCode":500,"errorCode":0}`, KindSessions, "session"},
		{429, `{"retry_after_ms": 500}`, KindBusy, "busy"},
		{400, `<html><body>Login</body></html>`, KindHTML, "web page"},
	}
	for _, tc := range tests {
		err := error(&StatusError{Method: "GET", Path: "/p", Code: tc.code, Body: tc.body})
		k, s, _ := Explain(err)
		if k != tc.kind || !strings.Contains(s, tc.want) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d %s: kind %q, %q / %v", tc.code, tc.body, k, s, err)
		}
	}
}
