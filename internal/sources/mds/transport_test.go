package mds

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

const okVersion = `{"ins_api":{"outputs":{"output":{"code":"200","msg":"Success","body":{"nxos_ver_str":"9.4(2a)"}}}}}`

// tsrc is a test source for one switch: no retries, no rate limit, its own
// name and password (the refused-login guard is shared by every client).
func tsrc(t *testing.T, url, name, pw string) config.Source {
	t.Helper()
	s := testSource(t, url)
	s.Name = name
	f := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(f, []byte(pw), 0o600)
	s.PasswordFile = f
	zero := 0
	s.Budget.Retries = &zero
	s.Budget.MaxCallsPerSecond = 1000
	return s
}

func fastCut(t *testing.T) {
	old := cutRetryWait
	cutRetryWait = 5 * time.Millisecond
	t.Cleanup(func() { cutRetryWait = old })
}

// NX-OS ends nxapi_auth 600 s after login: the client logs in again before
// that instead of spending a call on a 401 (every other 5-minute cycle).
func TestCookieAgesOut(t *testing.T) {
	var logins, unauthorized, n atomic.Int32
	issued := map[string]time.Time{}
	now := time.Unix(1_000_000, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("nxapi_auth"); err == nil {
			if now.Sub(issued[c.Value]) >= 600*time.Second {
				unauthorized.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		} else if _, _, ok := r.BasicAuth(); ok {
			logins.Add(1)
			v := fmt.Sprintf("admin:%d", n.Add(1))
			issued[v] = now
			http.SetCookie(w, &http.Cookie{Name: "nxapi_auth", Value: v, Secure: true, HttpOnly: true})
		} else {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(okVersion))
	}))
	defer srv.Close()
	c, _ := New(tsrc(t, srv.URL, "age-sw", "age-pw"), nil)
	c.jar.now = func() time.Time { return now }
	for i := 0; i < 7; i++ { // 0, 300, ..., 1800 s: a cycle every 5 minutes
		if _, err := c.Show(context.Background(), "show version"); err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		now = now.Add(300 * time.Second)
	}
	if unauthorized.Load() != 0 {
		t.Errorf("%d calls hit an expired session (401)", unauthorized.Load())
	}
	if logins.Load() != 4 || c.Logins() != 4 {
		t.Errorf("logins %d (client says %d), want 4 (one per 600 s)", logins.Load(), c.Logins())
	}
}

// A refused login is not sent again with the same password for a while
// (each try is a failed AAA login that counts toward an AD lockout); a
// changed password is tried at once; two switches refusing the same
// password hold it for every switch.
func TestRefusedLoginHeld(t *testing.T) {
	var calls atomic.Int32
	goodPW := "rotated"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if _, p, ok := r.BasicAuth(); !ok || p != goodPW {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(okVersion))
	}))
	defer srv.Close()
	src := tsrc(t, srv.URL, "held-sw1", "wrong-1")
	c, _ := New(src, nil)
	_, err := c.Show(context.Background(), "show version")
	if err == nil || !strings.Contains(err.Error(), "refused the login") || !strings.Contains(err.Error(), "password") {
		t.Fatalf("first refusal: %v", err)
	}
	for i := 0; i < 5; i++ {
		_, err = c.Show(context.Background(), "show version")
	}
	if calls.Load() != 1 {
		t.Errorf("%d logins sent with a refused password, want 1", calls.Load())
	}
	if !errors.Is(err, errLoginHeld) || !strings.Contains(err.Error(), "not sent again until") || !strings.Contains(err.Error(), "refused the login") {
		t.Errorf("held error: %v", err)
	}
	// A second switch with the same refused password: tried once (it may
	// be only the first switch), then the pair is held everywhere.
	c2, _ := New(tsrc(t, srv.URL, "held-sw2", "wrong-1"), nil)
	c2.Show(context.Background(), "show version")
	c3, _ := New(tsrc(t, srv.URL, "held-sw3", "wrong-1"), nil)
	if _, err := c3.Show(context.Background(), "show version"); !errors.Is(err, errLoginHeld) {
		t.Errorf("third switch not held after two refusals: %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("calls %d, want 2", calls.Load())
	}
	// The Secret is rotated: the new password goes out at once.
	os.WriteFile(src.PasswordFile, []byte(goodPW), 0o600)
	if _, err := c.Show(context.Background(), "show version"); err != nil {
		t.Errorf("after rotation: %v", err)
	}
}

// A refused command: NX-API answers HTTP 400 (or 500) with every command's
// output in the body. The good outputs are read; the call is not retried;
// a command "not ran due to previous failures" is asked alone.
func TestErrorStatusWithOutputs(t *testing.T) {
	for _, code := range []int{400, 500} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				b := make([]byte, 4096)
				n, _ := r.Body.Read(b)
				if strings.Contains(string(b[:n]), `"input":"show wwn switch"`) {
					w.Write([]byte(`{"ins_api":{"outputs":{"output":{"code":"200","msg":"Success","body":{"switch_wwn":"20:00:00:de:fb:00:00:01"}}}}}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
				w.Write([]byte(`{"ins_api":{"type":"cli_show","version":"1.0","sid":"eoc","outputs":{"output":[
{"input":"show version","code":"200","msg":"Success","body":{"nxos_ver_str":"8.4(2c)"}},
{"input":"show bogus","code":"400","msg":"Input CLI command error","clierror":"% Invalid command at '^' marker.\n"},
{"input":"show wwn switch","code":"-32008","msg":"Command not ran due to previous failures"}]}}}`))
			}))
			defer srv.Close()
			c, _ := New(tsrc(t, srv.URL, fmt.Sprintf("st-%d", code), "x"), nil)
			retries := 3
			c.src.Budget.Retries = &retries
			outs, err := c.Show(context.Background(), "show version", "show bogus", "show wwn switch")
			if err != nil {
				t.Fatal(err)
			}
			if outs[0].Err != nil || outs[0].Body == nil {
				t.Errorf("good output lost: %+v", outs[0])
			}
			if outs[1].Err == nil || !strings.Contains(outs[1].Err.Error(), "Invalid command") {
				t.Errorf("refused command: %v", outs[1].Err)
			}
			if outs[2].Err != nil {
				t.Errorf("not-run command not asked again: %v", outs[2].Err)
			}
			if calls.Load() != 2 {
				t.Errorf("calls %d, want 2 (joined, then the skipped command alone)", calls.Load())
			}
		})
	}
}

// selfSignedCN is a certificate like NX-OS's default: CN only, no SAN.
func selfSignedCN(t *testing.T, cn string) (tls.Certificate, []byte) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: cn, Organization: []string{"Cisco Systems Inc."}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// Every way the call can fail says why, and what to do, in the error that
// reaches the Sources page and probe.
func TestTransportErrorsSayWhy(t *testing.T) {
	fastCut(t)
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(okVersion)) })
	closedPort := func() string {
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		a := ln.Addr().String()
		ln.Close()
		return a
	}()
	type tc struct {
		name   string
		url    func(t *testing.T) (string, func(*config.Source))
		reason string
		want   []string
	}
	plain := func(h http.Handler) func(t *testing.T) (string, func(*config.Source)) {
		return func(t *testing.T) (string, func(*config.Source)) {
			s := httptest.NewServer(h)
			t.Cleanup(s.Close)
			return s.URL, nil
		}
	}
	cases := []tc{
		{"nxapi off (port closed)", func(*testing.T) (string, func(*config.Source)) { return "http://" + closedPort, nil },
			"refused", []string{"connection refused", "feature nxapi", "show nxapi"}},
		{"nginx 404", plain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(404)
			w.Write([]byte("<html><head><title>404 Not Found</title></head><body><center><h1>404 Not Found</h1></center><hr><center>nginx</center></body></html>"))
		})), "no_nxapi", []string{"no NX-API at", "NX-API port"}},
		{"403 role", plain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "Forbidden", 403) })),
			"forbidden", []string{"HTTP 403", "network-operator"}},
		{"https url on http port", func(t *testing.T) (string, func(*config.Source)) {
			s := httptest.NewServer(ok)
			t.Cleanup(s.Close)
			return strings.Replace(s.URL, "http://", "https://", 1), nil
		}, "tls_not_tls", []string{"plain HTTP on an https URL"}},
		{"http url on https port", func(t *testing.T) (string, func(*config.Source)) {
			s := httptest.NewTLSServer(ok)
			t.Cleanup(s.Close)
			return strings.Replace(s.URL, "https://", "http://", 1), nil
		}, "http_on_tls", []string{"speaks HTTPS", "use https://"}},
		{"untrusted certificate", func(t *testing.T) (string, func(*config.Source)) {
			s := httptest.NewTLSServer(ok)
			t.Cleanup(s.Close)
			return s.URL, nil
		}, "tls_untrusted", []string{"not trusted", "ca_file"}},
		{"NX-OS default certificate, CN only", func(t *testing.T) (string, func(*config.Source)) {
			cert, pemb := selfSignedCN(t, "nxos")
			s := httptest.NewUnstartedServer(ok)
			s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
			s.StartTLS()
			t.Cleanup(s.Close)
			ca := filepath.Join(t.TempDir(), "ca.pem")
			os.WriteFile(ca, pemb, 0o644)
			return s.URL, func(src *config.Source) { src.CAFile = ca }
		}, "tls_name", []string{"no SAN", `CN="nxos"`}},
		{"HTML page with 200", plain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("<html><body>Login</body>"))
		})), "not_nxapi", []string{"HTML page", "show nxapi"}},
		{"whole request refused, no outputs", plain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"ins_api":{"type":"cli_show","version":"1.0","code":"400","msg":"Request format is invalid"}}`))
		})), "request_refused", []string{"refused the request", "Request format is invalid"}},
		{"cut every time", plain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "500")
			w.Write([]byte(okVersion[:30]))
			panic(http.ErrAbortHandler)
		})), "cut", []string{"connection broke"}},
		{"JSON cut short every time", plain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(okVersion[:40]))
		})), "cut", []string{"connection broke", "answer cut short"}},
	}
	for i, k := range cases {
		t.Run(k.name, func(t *testing.T) {
			u, adj := k.url(t)
			src := tsrc(t, u, fmt.Sprintf("why-%d", i), "x")
			if adj != nil {
				adj(&src)
			}
			c, err := New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Show(context.Background(), "show version")
			if err == nil {
				t.Fatal("no error")
			}
			var te *transportError
			if !errors.As(err, &te) {
				t.Fatalf("not explained: %v", err)
			}
			if te.Reason() != k.reason {
				t.Errorf("reason %q, want %q (%v)", te.Reason(), k.reason, te.err)
			}
			for _, w := range k.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%q missing from %q", w, err)
				}
			}
			if strings.Contains(err.Error(), "<html") || len(err.Error()) > 600 {
				t.Errorf("error not short and readable: %q", err)
			}
		})
	}
}

// A connection cut mid-answer (or JSON that ends early) is asked once more
// and the second answer is read.
func TestCutAnswerAskedAgain(t *testing.T) {
	fastCut(t)
	for _, mode := range []string{"reset", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if n.Add(1) == 1 {
					if mode == "reset" {
						w.Header().Set("Content-Length", fmt.Sprint(len(okVersion)))
						w.Write([]byte(okVersion[:25]))
						panic(http.ErrAbortHandler)
					}
					w.Write([]byte(okVersion[:25]))
					return
				}
				w.Write([]byte(okVersion))
			}))
			defer srv.Close()
			c, _ := New(tsrc(t, srv.URL, "cut-"+mode, "x"), nil)
			outs, err := c.Show(context.Background(), "show version")
			if err != nil || outs[0].Body == nil {
				t.Fatalf("not read after one cut: %v", err)
			}
			if n.Load() != 2 {
				t.Errorf("calls %d, want 2", n.Load())
			}
		})
	}
}

// A switch whose login answer carries no nxapi_auth cookie is reported once.
func TestNoSessionCookie(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(okVersion)) }))
	defer srv.Close()
	c, _ := New(tsrc(t, srv.URL, "nocookie", "x"), nil)
	for i := 0; i < 3; i++ {
		c.Show(context.Background(), "show version")
	}
	if !c.noCookieSaid.Load() || c.Logins() != 3 {
		t.Errorf("no-cookie said %v, logins %d", c.noCookieSaid.Load(), c.Logins())
	}
}

// The jar drops a cookie the switch ends (Max-Age<0, empty value).
func TestJarEndedCookie(t *testing.T) {
	j := &sessionJar{}
	j.SetCookies(nil, []*http.Cookie{{Name: "nxapi_auth", Value: "a"}})
	if !j.has() {
		t.Fatal("cookie not kept")
	}
	j.SetCookies(nil, []*http.Cookie{{Name: "nxapi_auth", Value: "a", MaxAge: -1}})
	if j.has() {
		t.Error("ended cookie still sent")
	}
	j.SetCookies(nil, []*http.Cookie{{Name: "other", Value: "b"}})
	if j.has() {
		t.Error("foreign cookie kept")
	}
}

// A source saved again (a new URL: the switch moved to http on a wrong
// port and answered 401) is tried at once, even while two switches hold
// the password for every switch.
func TestRebuiltSwitchTriesLoginAgain(t *testing.T) {
	ResetLoginHolds()
	defer ResetLoginHolds()
	var calls atomic.Int32
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(okVersion))
	}))
	defer good.Close()
	for _, sw := range []string{"rb-sw1", "rb-sw2"} {
		c, _ := New(tsrc(t, bad.URL, sw, "same-pw"), nil)
		c.Show(context.Background(), "show version")
	}
	c, _ := New(tsrc(t, bad.URL, "rb-sw1", "same-pw"), nil) // saved again, same wrong URL: one try, held again
	c.Show(context.Background(), "show version")
	if _, err := c.Show(context.Background(), "show version"); !errors.Is(err, errLoginHeld) {
		t.Errorf("held again after the one retry: %v", err)
	}
	if calls.Load() != 3 {
		t.Errorf("calls %d, want 3", calls.Load())
	}
	c, _ = New(tsrc(t, good.URL, "rb-sw1", "same-pw"), nil) // URL fixed
	if _, err := c.Show(context.Background(), "show version"); err != nil {
		t.Errorf("fixed URL still held: %v", err)
	}
}
