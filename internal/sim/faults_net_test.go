package sim

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "t"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	c, err := tls.X509KeyPair(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	cert, _ := x509.ParseCertificate(der)
	pool.AddCert(cert)
	return c, pool
}

// Each transport fault reaches a client as the error a real site would give.
func TestNetFaults(t *testing.T) {
	if testing.Short() {
		t.Skip("opens sockets and waits on mode switches")
	}
	SelfSignedCert = func(int) tls.Certificate { c, _ := testCert(t); return c }
	cert, pool := testCert(t)
	e := &Estate{faults: map[string]bool{}}
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := raw.Addr().String()
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}}
	ln := e.NetListener("src", tls.NewListener(raw, cfg), addr, cfg)
	go http.Serve(ln, e.Outage("src", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"items":[`+strings.Repeat(`{"id":"x"},`, 300)+`{"id":"y"}]}`)
	})))
	cl := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	set := func(mode string) {
		netFaults.mu.Lock()
		netFaults.file = map[string]string{"src": mode}
		netFaults.mu.Unlock()
		time.Sleep(1500 * time.Millisecond) // the listener looks every second
	}
	get := func() (int, string, error) {
		resp, err := cl.Get("https://" + addr + "/api")
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), err
	}
	tests := []struct{ mode, want string }{
		{"ok", "200"},
		{"refused", "connection refused"},
		{"ok", "200"},
		{"tls-ca", "unknown authority"},
		{"tls-plain", "server gave HTTP response to HTTPS client"},
		{"tls-hang", "handshake timeout|Timeout"},
		{"reset", "reset|EOF"},
		{"hang", "Timeout"},
		{"html", "<title>Corporate Proxy"},
		{"redirect", "302"},
		{"401", "401"},
		{"429", "429"},
		{"503", "503"},
		{"truncate", "unexpected EOF"},
		{"ok", "200"},
	}
	for _, tc := range tests {
		set(tc.mode)
		code, body, err := get()
		got := body
		if err != nil {
			got = err.Error()
		} else {
			got = http.StatusText(code) + " " + itoa(code) + " " + body
		}
		ok := false
		for _, w := range strings.Split(tc.want, "|") {
			ok = ok || strings.Contains(got, w)
		}
		if !ok {
			t.Errorf("%s: got %.200q, want %q", tc.mode, got, tc.want)
		}
	}
}

func itoa(n int) string { return big.NewInt(int64(n)).String() }
