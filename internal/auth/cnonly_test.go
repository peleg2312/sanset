package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

func mkCert(t *testing.T, tmpl *x509.Certificate, parent *x509.Certificate, pk *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl.SerialNumber = big.NewInt(time.Now().UnixNano())
	tmpl.NotBefore, tmpl.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	if parent == nil {
		parent, pk = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, pk)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c, key
}

func TestVerifyConnCNOnly(t *testing.T) {
	ca, caKey := mkCert(t, &x509.Certificate{Subject: pkix.Name{CommonName: "Corp CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, nil, nil)
	otherCA, otherKey := mkCert(t, &x509.Certificate{Subject: pkix.Name{CommonName: "Other CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, nil, nil)
	leaf := func(cn string, dns []string, ips []net.IP, issuer *x509.Certificate, k *ecdsa.PrivateKey) *x509.Certificate {
		c, _ := mkCert(t, &x509.Certificate{Subject: pkix.Name{CommonName: cn}, DNSNames: dns, IPAddresses: ips, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, issuer, k)
		return c
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	for _, tc := range []struct {
		name string
		cert *x509.Certificate
		host string
		want string // "" = accepted, else part of the error
	}{
		{"CN only, name equals CN", leaf("dc1.corp.local", nil, nil, ca, caKey), "dc1.corp.local", ""},
		{"CN only, case differs", leaf("DC1.Corp.Local", nil, nil, ca, caKey), "dc1.corp.local", ""},
		{"CN only, wildcard", leaf("*.corp.local", nil, nil, ca, caKey), "dc1.corp.local", ""},
		{"CN only, wildcard does not span labels", leaf("*.corp.local", nil, nil, ca, caKey), "a.b.corp.local", "tls_server_name"},
		{"CN only, other name: says what to set", leaf("dc9.corp.local", nil, nil, ca, caKey), "dc1.corp.local", `tls_server_name to "dc9.corp.local"`},
		{"CN only, host is an IP: CN is never an IP match", leaf("10.0.0.1", nil, nil, ca, caKey), "10.0.0.1", "tls_server_name"},
		{"CN only but signed by another CA", leaf("dc1.corp.local", nil, nil, otherCA, otherKey), "dc1.corp.local", "unknown authority"},
		{"SAN present: CN is no second chance", leaf("dc1.corp.local", []string{"dc2.corp.local"}, nil, ca, caKey), "dc1.corp.local", "dc2.corp.local"},
		{"SAN present and matching", leaf("x", []string{"dc1.corp.local"}, nil, ca, caKey), "dc1.corp.local", ""},
		{"IP SAN", leaf("x", nil, []net.IP{net.ParseIP("10.0.0.1")}, ca, caKey), "10.0.0.1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyConn(roots, tc.host)(tls.ConnectionState{PeerCertificates: []*x509.Certificate{tc.cert}})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want it to contain %q", err, tc.want)
			}
			// The hint says what to set, for the two errors that mention names.
			if h := certHint(err, tc.host); strings.Contains(err.Error(), "legacy Common Name only") && !strings.Contains(h.Error(), "tls_server_name") {
				t.Errorf("hint: %v", h)
			}
		})
	}
}

// Behind an ingress that is not in trusted_proxies every request has the same
// address: a few people failing many times must not lock out the others; many
// different names from one address (a spray) still do.
func TestPerAddressLimitCountsDistinctNames(t *testing.T) {
	h := &Handler{MaxFailures: 1000, MaxFailuresPerIP: 3}
	const ingress = "10.42.0.7"
	for i := 0; i < 50; i++ {
		for _, u := range []string{"a", "b"} {
			if ok, _ := h.Attempt(u, ingress); !ok {
				t.Fatalf("two people locked the address on try %d", i)
			}
		}
	}
	if ok, _ := h.Attempt("c", ingress); !ok {
		t.Fatal("third name refused too early")
	}
	if ok, _ := h.Attempt("d", ingress); ok {
		t.Error("a fourth name from one address was accepted (spray)")
	}
	if ok, _ := h.Attempt("a", ingress); !ok {
		t.Error("a name already counted for the address was refused")
	}
	if ok, _ := h.Attempt("d", "10.42.0.8"); !ok {
		t.Error("another address was refused")
	}
	// undo: a refused-for-AD-reasons attempt frees the slot.
	h2 := &Handler{MaxFailures: 1000, MaxFailuresPerIP: 1}
	_, undo := h2.Attempt("x", "1.1.1.1")
	undo()
	if ok, _ := h2.Attempt("y", "1.1.1.1"); !ok {
		t.Error("undo did not free the address slot")
	}
}
