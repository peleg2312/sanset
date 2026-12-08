package upgrade

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startTLS serves h over the agent's TLS on a loopback port.
func startTLS(t *testing.T, cfg *AgentConfig, sans []string, h http.Handler) string {
	t.Helper()
	cs := &certSource{cfg: cfg, sans: func() []string { return sans }, now: time.Now}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, TLSConfig: cs.serverTLS(), ErrorLog: nil}
	go srv.ServeTLS(ln, "", "")
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
}

func TestAgentTLSVerifiedAgainstCA(t *testing.T) {
	crt, key := testCA(t)
	otherCrt, _ := testCA(t)
	pool, err := CAPool(crt)
	if err != nil {
		t.Fatal(err)
	}
	otherPool, _ := CAPool(otherCrt)

	addr := startTLS(t, &AgentConfig{TLSCA: crt, TLSCAKey: key}, []string{"node-1", "127.0.0.1"}, okHandler())
	_, port, _ := net.SplitHostPort(addr)

	get := func(pool *x509.CertPool, url string) error {
		c := &http.Client{Transport: AgentTransport(pool), Timeout: 5 * time.Second}
		resp, err := c.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != 200 {
				return errors.New(resp.Status)
			}
		}
		return err
	}
	if err := get(pool, "https://"+addr+"/"); err != nil {
		t.Errorf("same CA, IP in the certificate: %v", err)
	}
	if err := get(otherPool, "https://"+addr+"/"); err == nil {
		t.Error("a client trusting another CA got in")
	}
	// "localhost" is not in this certificate's names.
	if err := get(pool, "https://localhost:"+port+"/"); err == nil {
		t.Error("a name the certificate does not cover was accepted")
	}
	// Plain HTTP to the TLS port: refused, no handler runs.
	resp, err := http.Get("http://" + addr + "/")
	if err == nil {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 200 || string(b) == "ok" {
			t.Errorf("plain HTTP got %d %q", resp.StatusCode, b)
		}
	}
}

func TestIssueCertCoversNamesAndChain(t *testing.T) {
	// An RSA PKCS#8 CA key, the CA after another certificate in the file
	// (k3s with a custom CA chain).
	dir := t.TempDir()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	otherCrt, _ := testCA(t)
	other, _ := os.ReadFile(otherCrt)
	caFile, keyFile := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	os.WriteFile(caFile, append(other, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...), 0o644)
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600)

	now := time.Now()
	c, renew, err := issueCert(caFile, keyFile, []string{"node-2", "10.0.0.12", "fd00::12", "node-2", ""}, now)
	if err != nil {
		t.Fatal(err)
	}
	l := c.Leaf
	if strings.Join(l.DNSNames, ",") != "node-2" || len(l.IPAddresses) != 2 {
		t.Errorf("names %v ips %v", l.DNSNames, l.IPAddresses)
	}
	if l.Issuer.CommonName != "ca" {
		t.Errorf("issuer %q, want the cert matching the key", l.Issuer.CommonName)
	}
	if !l.NotAfter.Equal(tmpl.NotAfter.Truncate(time.Second)) && l.NotAfter.After(tmpl.NotAfter) {
		t.Errorf("certificate outlives its CA: %v > %v", l.NotAfter, tmpl.NotAfter)
	}
	if !renew.After(now) || !renew.Before(l.NotAfter) {
		t.Errorf("renew at %v, cert until %v", renew, l.NotAfter)
	}
	if len(l.ExtKeyUsage) != 1 || l.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth || l.IsCA {
		t.Error("the agent certificate must be a plain server certificate")
	}
	// A key that matches no certificate in the CA file is refused.
	_, otherKey := testCA(t)
	if _, _, err := issueCert(caFile, otherKey, nil, now); err == nil {
		t.Error("a CA key matching no certificate was used")
	}
	if _, _, err := issueCert(filepath.Join(dir, "missing"), keyFile, nil, now); err == nil {
		t.Error("a missing CA file gave a certificate")
	}
}

func TestCertSourceRenews(t *testing.T) {
	crt, key := testCA(t)
	now := time.Now()
	cs := &certSource{cfg: &AgentConfig{TLSCA: crt, TLSCAKey: key}, sans: func() []string { return []string{"n1"} },
		now: func() time.Time { return now }}
	a, err := cs.get()
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := cs.get(); b != a {
		t.Error("issued again with nothing changed")
	}
	now = now.Add(certLife - certRenew + time.Hour)
	if b, _ := cs.get(); b == a {
		t.Error("not issued again near its end")
	}
	// The CA rotated (file rewritten): issued again by the new CA.
	c, _ := cs.get()
	newCrt, newKey := testCA(t)
	nb, _ := os.ReadFile(newCrt)
	kb, _ := os.ReadFile(newKey)
	os.WriteFile(crt, nb, 0o644)
	os.WriteFile(key, kb, 0o600)
	os.Chtimes(crt, now.Add(time.Minute), now.Add(time.Minute))
	d, err := cs.get()
	if err != nil || d == c {
		t.Fatalf("not issued again after the CA changed: %v", err)
	}
	pool, _ := CAPool(newCrt)
	if _, err := d.Leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "n1", CurrentTime: now}); err != nil {
		t.Errorf("new certificate not from the new CA: %v", err)
	}
}

func TestReadK3sConfig(t *testing.T) {
	tests := []struct {
		name, yaml   string
		nodeIP, cidr string
	}{
		{"missing", "", "", ""},
		{"strings", "node-ip: 10.1.2.3\ncluster-cidr: 10.60.0.0/16\n", "10.1.2.3", "10.60.0.0/16"},
		{"dual stack", "node-ip: \"10.1.2.3,fd00::3\"\ncluster-cidr: 10.42.0.0/16, fd42::/56\n", "10.1.2.3 fd00::3", "10.42.0.0/16 fd42::/56"},
		{"lists", "node-ip:\n  - 10.1.2.3\ncluster-cidr:\n  - 10.70.0.0/16\n", "10.1.2.3", "10.70.0.0/16"},
		{"other keys only", "selinux: true\n", "", ""},
		{"not yaml", "::: [", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "config.yaml")
			if tc.yaml != "" {
				os.WriteFile(f, []byte(tc.yaml), 0o644)
			}
			c := readK3sConfig(f)
			if got := strings.Join(c.NodeIP, " "); got != tc.nodeIP {
				t.Errorf("node-ip %q, want %q", got, tc.nodeIP)
			}
			if got := strings.Join(c.ClusterCIDR, " "); got != tc.cidr {
				t.Errorf("cluster-cidr %q, want %q", got, tc.cidr)
			}
		})
	}
}

func TestAllowList(t *testing.T) {
	dir := t.TempDir()
	k3sCustom := filepath.Join(dir, "k3s.yaml")
	os.WriteFile(k3sCustom, []byte("cluster-cidr: 10.60.0.0/16\n"), 0o644)
	nodes := []netip.Addr{netip.MustParseAddr("192.0.2.11"), netip.MustParseAddr("192.0.2.12")}
	refresh := func(context.Context) ([]netip.Addr, error) { return nodes, nil }

	tests := []struct {
		name   string
		cfg    AgentConfig
		remote string
		want   bool
	}{
		{"loopback", AgentConfig{}, "127.0.0.1:5000", true},
		{"loopback v6", AgentConfig{}, "[::1]:5000", true},
		{"pod network default", AgentConfig{}, "10.42.7.9:5000", true},
		{"another node", AgentConfig{}, "192.0.2.12:5000", true},
		{"stranger", AgentConfig{}, "192.0.2.99:5000", false},
		{"service network is not a caller", AgentConfig{}, "10.43.0.10:5000", false},
		{"cluster-cidr from k3s replaces the default", AgentConfig{K3sConfig: k3sCustom}, "10.42.7.9:5000", false},
		{"cluster-cidr from k3s", AgentConfig{K3sConfig: k3sCustom}, "10.60.1.1:5000", true},
		{"extra allow CIDR", AgentConfig{Allow: []string{"198.51.100.0/24"}}, "198.51.100.7:5000", true},
		{"extra allow IP", AgentConfig{Allow: []string{"198.51.100.7"}}, "198.51.100.8:5000", false},
		{"v4-mapped v6", AgentConfig{}, "[::ffff:192.0.2.11]:5000", true},
		{"garbage", AgentConfig{}, "nonsense", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			if cfg.K3sConfig == "" {
				cfg.K3sConfig = filepath.Join(dir, "none.yaml")
			}
			l, errs := newAllowList(&cfg, refresh)
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			if got := l.allowed(context.Background(), tc.remote); got != tc.want {
				t.Errorf("allowed(%s) = %v, want %v", tc.remote, got, tc.want)
			}
		})
	}
	if _, errs := newAllowList(&AgentConfig{K3sConfig: k3sCustom, Allow: []string{"not-an-ip"}}, nil); len(errs) != 1 {
		t.Errorf("bad allow entry: %v", errs)
	}
}

// A node that joins later is let in once the list is read again, and a
// failed read keeps the last list.
func TestAllowListRefresh(t *testing.T) {
	var ips []netip.Addr
	fail := false
	l, _ := newAllowList(&AgentConfig{K3sConfig: "/nonexistent"}, func(context.Context) ([]netip.Addr, error) {
		if fail {
			return nil, errors.New("k3s down")
		}
		return ips, nil
	})
	now := time.Now()
	l.now = func() time.Time { return now }
	l.update(context.Background())
	joiner := "192.0.2.13:1"
	if l.allowed(context.Background(), joiner) {
		t.Fatal("unknown node let in")
	}
	ips = []netip.Addr{netip.MustParseAddr("192.0.2.13")}
	if l.allowed(context.Background(), joiner) {
		t.Error("read again within 15 s")
	}
	now = now.Add(16 * time.Second)
	if !l.allowed(context.Background(), joiner) {
		t.Error("new node not let in after the list was read again")
	}
	fail = true
	now = now.Add(time.Minute)
	l.update(context.Background())
	if !l.allowed(context.Background(), joiner) {
		t.Error("a failed read dropped the known nodes")
	}
}

// The agent refuses a caller outside the allow-list before it looks at
// the token, and still needs the token from an allowed one.
func TestHandlerAllowListAndToken(t *testing.T) {
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte(testToken), 0o600)
	a := NewAgent(&AgentConfig{TokenFile: tok, NodeName: "n1", K3sConfig: filepath.Join(dir, "none")}, errRunner{}, "v1.0.0")
	a.Log = quietLog()
	a.allow, _ = newAllowList(a.Cfg, func(context.Context) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.0.2.12")}, nil
	})
	a.allow.update(context.Background())
	h := a.Handler()
	for _, c := range []struct {
		remote, token string
		want          int
	}{
		{"203.0.113.5:4000", testToken, http.StatusForbidden},
		{"203.0.113.5:4000", "", http.StatusForbidden},
		{"192.0.2.12:4000", "", http.StatusUnauthorized},
		{"192.0.2.12:4000", testToken + "x", http.StatusUnauthorized},
		{"10.42.3.4:4000", "S3CRET", http.StatusUnauthorized},
		{"10.42.3.4:4000", testToken, http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/node", nil)
		req.RemoteAddr = c.remote
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s token %q: %d, want %d", c.remote, c.token, rec.Code, c.want)
		}
	}
}

// The CLI on a node whose agent is still the old plain-HTTP one (until
// its restart after the upgrade) falls back on loopback; a TLS agent is
// never downgraded, and a network client gets a clear error instead.
func TestPlainHTTPAgentDetection(t *testing.T) {
	crt, key := testCA(t)
	pool, _ := CAPool(crt)
	plain := httptest.NewServer(okHandler())
	defer plain.Close()
	plainAddr := strings.TrimPrefix(plain.URL, "http://")
	tlsAddr := startTLS(t, &AgentConfig{TLSCA: crt, TLSCAKey: key}, []string{"127.0.0.1"}, okHandler())
	ctx := context.Background()
	if !speaksPlainHTTP(ctx, plainAddr, pool) {
		t.Error("plain agent not seen")
	}
	if speaksPlainHTTP(ctx, tlsAddr, pool) {
		t.Error("TLS agent taken for plain")
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().String()
	ln.Close()
	if speaksPlainHTTP(ctx, closed, pool) {
		t.Error("nothing listening taken for plain")
	}

	c := &Client{BaseURL: "https://" + plainAddr, Token: "x", HTTP: &http.Client{Transport: AgentTransport(pool)}}
	_, err := c.Status(ctx)
	if !errors.Is(err, ErrPlainHTTPAgent) {
		t.Errorf("https to a plain agent: %v, want the restart hint", err)
	}
}

func TestLocalClientFallsBackOnLoopbackOnly(t *testing.T) {
	crt, key := testCA(t)
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("t"), 0o600)
	plain := httptest.NewServer(okHandler())
	defer plain.Close()
	_, pp, _ := net.SplitHostPort(strings.TrimPrefix(plain.URL, "http://"))
	tlsAddr := startTLS(t, &AgentConfig{TLSCA: crt, TLSCAKey: key}, []string{"127.0.0.1"}, okHandler())
	_, tp, _ := net.SplitHostPort(tlsAddr)
	for _, c := range []struct{ port, want string }{{pp, "http://"}, {tp, "https://"}} {
		var port int
		for _, ch := range c.port {
			port = port*10 + int(ch-'0')
		}
		cfg := &AgentConfig{TokenFile: tok, Port: port, TLSCA: crt}
		cl, err := LocalClient(context.Background(), cfg, errRunner{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(cl.BaseURL, c.want+"127.0.0.1:") {
			t.Errorf("port %s: %s, want %s", c.port, cl.BaseURL, c.want)
		}
	}
	// No CA file: no client (never an unverified connection).
	if _, err := LocalClient(context.Background(), &AgentConfig{TokenFile: tok, Port: 1, TLSCA: filepath.Join(dir, "none")}, errRunner{}); err == nil {
		t.Error("client without a CA")
	}
}
