package config

import (
	"crypto/x509"
	"encoding/pem"
)

// AppendCerts adds the certificates in b to pool: PEM (one or more,
// any line endings), or one DER certificate as Windows exports a .cer
// ("DER encoded binary X.509"), or base64 PEM blocks without the DER. It
// reports whether at least one certificate was added.
func AppendCerts(pool *x509.CertPool, b []byte) bool {
	if pool.AppendCertsFromPEM(b) {
		return true
	}
	if blk, _ := pem.Decode(b); blk != nil {
		return false // PEM, but no certificate in it (a key, a request)
	}
	certs, err := x509.ParseCertificates(b) // one or more DER certificates back to back
	if err != nil || len(certs) == 0 {
		return false
	}
	for _, c := range certs {
		pool.AddCert(c)
	}
	return true
}
