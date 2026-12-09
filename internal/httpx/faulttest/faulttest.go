// Package faulttest starts local servers that fail the way real sources fail
// on site: a name not in DNS, a closed port, a cut answer, the TLS mistakes
// (unknown CA, wrong host name, expired certificate, HTTP on the HTTPS port
// and the reverse), the HTTP refusals (401, 403, locked account, 404 of an
// older API version, 429, 503 maintenance), a source that never answers, and
// an HTML login page where JSON was asked. Each case names the
// httpx.Diagnose class it must give, so a test can run every source client
// against every case and check the operator gets the right reason.
package faulttest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Case is one failing source.
type Case struct {
	Name  string
	Class string // the httpx.Diagnose class expected
	URL   string // base URL to configure
	// CAFile / ServerName to configure (TLS cases that trust the server's CA).
	CAFile, ServerName string
	// Transport, when set, replaces the network (the DNS case: a test must
	// not ask a real DNS server).
	Transport http.RoundTripper
	// Slow: the server holds the answer; give the call a short deadline.
	Slow bool
}

// ClosedPort is in the hunt's d1 port block; nothing listens there.
const ClosedPort = "127.0.0.1:20201"

// Cases starts every failing server (closed with t.Cleanup).
func Cases(t testing.TB) []Case {
	t.Helper()
	dir := t.TempDir()
	var cs []Case
	plain := func(name, class string, h http.HandlerFunc) {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		cs = append(cs, Case{Name: name, Class: class, URL: s.URL})
	}
	status := func(code int, ctype, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if ctype != "" {
				w.Header().Set("Content-Type", ctype)
			}
			if code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "0")
			}
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}
	}

	// DNS: a resolver answer of NXDOMAIN, without asking any DNS server.
	cs = append(cs, Case{Name: "dns name not found", Class: "dns", URL: "https://array-unknown.site.invalid:8443",
		Transport: &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			return nil, &net.OpError{Op: "dial", Net: network, Err: &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}}
		}}})
	cs = append(cs, Case{Name: "connection refused", Class: "refused", URL: "https://" + ClosedPort})

	plain("connection reset mid-answer", "reset", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "100000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"items":[{"id":"a"`))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				_ = c.Close()
			}
		}
	})

	// TLS: a server whose CA we do not trust.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(status(200, "application/json", `{}`)))
	t.Cleanup(tlsSrv.Close)
	cs = append(cs, Case{Name: "tls unknown CA", Class: "tls_unknown_ca", URL: tlsSrv.URL})
	// Its CA trusted, but the certificate is for other names.
	caFile := filepath.Join(dir, "httptest-ca.pem")
	writePEM(t, caFile, tlsSrv.Certificate().Raw)
	cs = append(cs, Case{Name: "tls hostname mismatch", Class: "tls_hostname", URL: tlsSrv.URL, CAFile: caFile, ServerName: "unisphere-other.site.local"})

	// An expired self-signed certificate, trusted.
	exp, expPEM := expiredCert(t)
	expFile := filepath.Join(dir, "expired.pem")
	if err := os.WriteFile(expFile, expPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	es := httptest.NewUnstartedServer(http.HandlerFunc(status(200, "application/json", `{}`)))
	es.TLS = &tls.Config{Certificates: []tls.Certificate{exp}}
	es.StartTLS()
	t.Cleanup(es.Close)
	cs = append(cs, Case{Name: "tls expired certificate", Class: "tls_expired", URL: es.URL, CAFile: expFile})

	// https:// to a plain HTTP port, and http:// to a TLS port.
	ps := httptest.NewServer(http.HandlerFunc(status(200, "application/json", `{}`)))
	t.Cleanup(ps.Close)
	cs = append(cs, Case{Name: "https url on plain http port", Class: "plain_http", URL: "https://" + ps.Listener.Addr().String()})
	cs = append(cs, Case{Name: "http url on https port", Class: "http_to_https", URL: "http://" + tlsSrv.Listener.Addr().String()})

	plain("401 bad password", "auth", status(401, "application/json", `{"message":"Authentication failed"}`))
	plain("403 account lacks role", "forbidden", status(403, "application/json", `{"message":"User does not have the required permissions"}`))
	plain("401 account locked", "locked", status(401, "application/json", `{"message":"User account is locked"}`))
	plain("404 wrong api version", "not_found", status(404, "text/plain", `404 page not found`))
	plain("429 too many requests", "rate_limited", status(429, "application/json", `{"retry_after_ms":0}`))
	plain("503 maintenance", "unavailable", status(503, "text/html", `<html><head><title>Service Unavailable</title></head><body>Maintenance</body></html>`))
	plain("html login page", "html_answer", status(200, "text/html; charset=utf-8", `<!DOCTYPE html><html><head><title>Sign in</title></head><body><form>...</form></body></html>`))
	plain("500 server error", "server_error", status(500, "application/json", `{"message":"internal error"}`))

	hold := make(chan struct{})
	ss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(hold); ss.Close() })
	cs = append(cs, Case{Name: "no answer before deadline", Class: "timeout", URL: ss.URL, Slow: true})
	return cs
}

func writePEM(t testing.TB, path string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// expiredCert is a self-signed certificate for 127.0.0.1 that ended yesterday.
func expiredCert(t testing.TB) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "expired.test"},
		NotBefore: time.Now().Add(-30 * 24 * time.Hour), NotAfter: time.Now().Add(-24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
