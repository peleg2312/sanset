package httpx

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
)

// CAFileError: ca_file cannot be used. Plain, because it stops the source
// before any call is made.
type CAFileError struct {
	Path string
	Err  error
}

func (e *CAFileError) Error() string {
	return fmt.Sprintf("ca_file %s cannot be used: %v (give the CA certificate as PEM (-----BEGIN CERTIFICATE-----) or DER (.cer/.crt binary))", e.Path, e.Err)
}

func (e *CAFileError) Unwrap() error { return e.Err }

// loadCAs reads a CA file in PEM (one or more certificates, a bundle) or in
// DER: Windows CA exports (.cer) are often binary DER, which
// AppendCertsFromPEM silently ignores. A PEM file whose blocks are not
// certificates (a private key, a CSR) is refused with that said.
func loadCAs(path string) (*x509.CertPool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, &CAFileError{Path: path, Err: err}
	}
	pool := x509.NewCertPool()
	if pool.AppendCertsFromPEM(raw) {
		return pool, nil
	}
	if b, _ := pem.Decode(raw); b != nil {
		return nil, &CAFileError{Path: path, Err: fmt.Errorf("it is PEM but holds a %q, not a CERTIFICATE", b.Type)}
	}
	certs, err := x509.ParseCertificates(raw) // DER, one or several concatenated
	if err != nil || len(certs) == 0 {
		return nil, &CAFileError{Path: path, Err: fmt.Errorf("no certificate in it (neither PEM nor DER)")}
	}
	for _, c := range certs {
		pool.AddCert(c)
	}
	return pool, nil
}

// cipherSuites is Go's TLS 1.2 list plus the RSA key exchange suites Go
// stopped offering by default in 1.22. Older PowerFlex 3.x gateways and
// Unisphere appliances with a hardened-but-old Tomcat offer only those, and
// the handshake then fails with "handshake failure". Go still prefers the
// ECDHE suites whenever the server has one, and TLS 1.3 is unaffected.
func cipherSuites() []uint16 {
	var ids []uint16
	for _, s := range tls.CipherSuites() {
		ids = append(ids, s.ID)
	}
	return append(ids,
		tls.TLS_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_RSA_WITH_AES_128_CBC_SHA, tls.TLS_RSA_WITH_AES_256_CBC_SHA)
}
