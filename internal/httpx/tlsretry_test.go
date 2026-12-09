package httpx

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
	"sync/atomic"
	"testing"
	"time"
)

// selfSigned makes a CA-capable self-signed certificate valid in [from, to).
func selfSigned(t *testing.T, from, to time.Time) (tls.Certificate, string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "mds-a1"},
		NotBefore: from, NotAfter: to, IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	p := t.TempDir() + "/ca.pem"
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, p
}

// A certificate failure gives the same answer every time: it is never
// retried, even with Retries set (each retry was one more handshake on the
// source and up to 30 s of backoff in the cycle). Counted on the server side.
func TestCertificateFailuresNotRetried(t *testing.T) {
	now := time.Now()
	good, goodCA := selfSigned(t, now.Add(-time.Hour), now.Add(time.Hour))
	expired, expiredCA := selfSigned(t, now.Add(-48*time.Hour), now.Add(-24*time.Hour))
	tests := []struct {
		name   string
		cert   tls.Certificate
		ca     string
		server string
		kind   string
	}{
		{"unknown authority", good, "", "", KindTLSUnknownCA},
		{"hostname mismatch", good, goodCA, "mds-b7.site.local", KindTLSHostname},
		{"expired", expired, expiredCA, "", KindTLSExpired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var hellos atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
			srv.TLS = &tls.Config{Certificates: []tls.Certificate{tc.cert}, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
				hellos.Add(1)
				return nil, nil
			}}
			srv.Config.ErrorLog = nil
			srv.StartTLS()
			defer srv.Close()
			c, err := New(Options{BaseURL: srv.URL, CAFile: tc.ca, TLSServerName: tc.server, Retries: 3})
			if err != nil {
				t.Fatal(err)
			}
			t0 := time.Now()
			err = c.GetJSON(context.Background(), "/ins", nil)
			if k, _, _ := Explain(err); k != tc.kind {
				t.Fatalf("kind %q, want %q (%v)", k, tc.kind, err)
			}
			if n := hellos.Load(); n != 1 || c.Stats().Calls != 1 || time.Since(t0) > 2*time.Second {
				t.Fatalf("retried: %d handshakes, %d calls, %v", n, c.Stats().Calls, time.Since(t0))
			}
		})
	}
}
