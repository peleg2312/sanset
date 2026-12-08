package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writePair(t *testing.T, dir, cn string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(k)
	os.WriteFile(filepath.Join(dir, "tls.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(filepath.Join(dir, "tls.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
}

// A renewed api certificate (tls Secret updated in place) is served
// without a restart; a half-written pair keeps the current one.
func TestCertReloader(t *testing.T) {
	dir := t.TempDir()
	writePair(t, dir, "old")
	r, err := newCertReloader(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r.now = func() time.Time { return now }
	cn := func() string {
		c, _ := r.get(nil)
		x, _ := x509.ParseCertificate(c.Certificate[0])
		return x.Subject.CommonName
	}
	if cn() != "old" {
		t.Fatal("first certificate")
	}
	writePair(t, dir, "new")
	if cn() != "old" {
		t.Error("files looked at again before `every`")
	}
	now = now.Add(time.Minute)
	if cn() != "new" {
		t.Error("renewed certificate not served")
	}
	os.WriteFile(filepath.Join(dir, "tls.key"), []byte("half written"), 0o600)
	now = now.Add(time.Minute)
	if cn() != "new" {
		t.Error("a bad pair replaced the working one")
	}
	if _, err := newCertReloader(filepath.Join(dir, "none.crt"), filepath.Join(dir, "tls.key")); err == nil {
		t.Error("missing certificate at start must fail")
	}
}
