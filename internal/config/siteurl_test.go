package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

// TestSourceURLAPIPath: a URL copied from the browser or a vendor doc often
// carries the API path SANset adds itself; it would call
// /suite-api/suite-api/... and get 404 on every call.
func TestSourceURLAPIPath(t *testing.T) {
	for _, tc := range []struct{ typ, in, want string }{
		{TypeAria, "https://aria.corp/suite-api", "https://aria.corp"},
		{TypeAria, "https://aria.corp/suite-api/", "https://aria.corp"},
		{TypeAria, "https://aria.corp/suite-api/api/", "https://aria.corp"},
		{TypeAria, "https://aria.corp/ui/", "https://aria.corp"},
		{TypeAria, "HTTPS://aria.corp:443", "https://aria.corp:443"},
		{TypeUnisphere, "https://u4p:8443/univmax", "https://u4p:8443"},
		{TypeUnisphere, "https://u4p:8443/univmax/restapi/", "https://u4p:8443"},
		{TypeUnisphere, "https://u4p:8443/univmax/rest/v1", "https://u4p:8443"},
		{TypePowerFlex, "https://pflex-gw/api", "https://pflex-gw"},
		{TypeMDS, "https://mds-a1/ins", "https://mds-a1"},
		{TypeMDS, " https://mds-a1:8443/ ", "https://mds-a1:8443"},
		{TypeUCS, "https://ucsc/xmlIM/central-mgr", "https://ucsc"},
		// kept: another path may be a reverse proxy prefix; other types keep theirs
		{TypeUnisphere, "https://proxy/pmax", "https://proxy/pmax"},
		{TypeKuparashit, "https://kup/api", "https://kup/api"},
		{TypeOCP, "https://api.ocp1:6443", "https://api.ocp1:6443"},
		// only a path directly after the host is cut
		{TypeAria, "https://proxy/x/suite-api", "https://proxy/x/suite-api"},
	} {
		if got := normalizeSourceURL(tc.typ, tc.in); got != tc.want {
			t.Errorf("%s %q: %q, want %q", tc.typ, tc.in, got, tc.want)
		}
	}
	c, err := Parse([]byte("sources:\n  - {name: a, type: aria, url: https://aria.corp/suite-api/, username: ro, password_env: X}\n"))
	if err != nil || c.Sources[0].URL != "https://aria.corp" {
		t.Fatalf("%v %+v", err, c)
	}
}

// TestDurationForms: a bare number or a tab gives a message that says how to
// fix it; "5 m" and an empty value are read.
func TestDurationForms(t *testing.T) {
	for _, tc := range []struct {
		yaml, err string
		want      time.Duration
	}{
		{"collector: {reemit: 5m}\n", "", 5 * time.Minute},
		{"collector: {reemit: 5 m}\n", "", 5 * time.Minute},
		{"collector: {reemit: \"\"}\n", "", 5 * time.Minute}, // default
		{"collector: {reemit: 300}\n", "like 300s, 5m", 0},
		{"collector:\n\treemit: 5m\n", "tab", 0},
	} {
		c, err := Parse([]byte(tc.yaml))
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: %v, want %q", tc.yaml, err, tc.err)
			}
			continue
		}
		if err != nil || c.Collector.Reemit.Duration != tc.want {
			t.Errorf("%q: %v %v", tc.yaml, err, c)
		}
	}
}

func TestAuthDomainForms(t *testing.T) {
	c, err := Parse([]byte("api:\n  auth: {ldap_urls: [ldaps://dc1:636], insecure_skip_verify: true, domain: \"@corp.local\", group: g, session_key_file: /k}\n"))
	if err != nil || c.API.Auth.Domain != "corp.local" || c.API.Auth.BaseDN != "DC=corp,DC=local" {
		t.Fatalf("%v %+v", err, c.API.Auth)
	}
}

// TestAppendCertsDER: the AD CA exported from Windows as a DER .cer.
func TestAppendCertsDER(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "corp-ca"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pemCRLF := strings.ReplaceAll(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), "\n", "\r\n")
	for name, b := range map[string][]byte{"der": der, "pem crlf": []byte(pemCRLF)} {
		if !AppendCerts(x509.NewCertPool(), b) {
			t.Errorf("%s: not read", name)
		}
	}
	for name, b := range map[string][]byte{"empty": nil, "text": []byte("hello"), "key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1}})} {
		if AppendCerts(x509.NewCertPool(), b) {
			t.Errorf("%s: read as a certificate", name)
		}
	}
}
