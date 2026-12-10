package auth

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"strings"
)

// CN-only domain controller certificates. Go (since 1.15) ignores the common
// name (CN) of a certificate and checks subject alternative names (SAN) only,
// so an old DC certificate with a CN and no SAN is refused whatever the CA.
//
// Instead of asking every site to reissue, the TLS config does the check
// itself: the chain is ALWAYS verified against the configured CA (or the
// system roots when none is set), exactly as Go does, with the host name left
// out; then the name is checked. A certificate with any SAN (DNS or IP) is
// checked against its SANs only, as before (the CN is never a second chance).
// Only when the certificate has no SAN at all is its CN compared to the name,
// and only a CN that is a plain host name (RFC 6125's old fallback), a
// wildcard in the leftmost label included. The trust is the same: a CA that
// issued a cert with that CN. insecure_skip_verify still skips everything.

// verifyConn is tls.Config.VerifyConnection for name (the host or
// tls_server_name). It needs InsecureSkipVerify=true on the config, which
// only turns off Go's own check that this function replaces.
func verifyConn(roots *x509.CertPool, name string) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return &tls.CertificateVerificationError{Err: fmt.Errorf("no certificate from the server")}
		}
		leaf := cs.PeerCertificates[0]
		inter := x509.NewCertPool()
		for _, c := range cs.PeerCertificates[1:] {
			inter.AddCert(c)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
			return &tls.CertificateVerificationError{UnverifiedCertificates: cs.PeerCertificates, Err: err}
		}
		err := leaf.VerifyHostname(name)
		if err == nil || len(leaf.DNSNames) > 0 || len(leaf.IPAddresses) > 0 || len(leaf.EmailAddresses) > 0 || len(leaf.URIs) > 0 {
			if err != nil {
				return &tls.CertificateVerificationError{UnverifiedCertificates: cs.PeerCertificates, Err: err}
			}
			return nil
		}
		// No SAN at all: the old rule, the CN is the host name.
		cn := leaf.Subject.CommonName
		if net.ParseIP(name) == nil && cn != "" && cnMatches(cn, name) {
			return nil
		}
		return &tls.CertificateVerificationError{UnverifiedCertificates: cs.PeerCertificates,
			Err: fmt.Errorf("legacy Common Name only: the certificate has no SAN and its CN is %q, which is not %q; set api.auth.tls_server_name to %q (certificate checking stays on)", cn, name, cn)}
	}
}

// cnMatches compares a CN with a host name: case-blind, one leftmost wildcard label.
func cnMatches(cn, host string) bool {
	cn, host = strings.TrimSuffix(strings.ToLower(cn), "."), strings.TrimSuffix(strings.ToLower(host), ".")
	if cn == host {
		return true
	}
	if rest, ok := strings.CutPrefix(cn, "*."); ok && !strings.Contains(rest, "*") && strings.Count(rest, ".") >= 1 {
		if first, tail, ok := strings.Cut(host, "."); ok && first != "" && tail == rest {
			return true
		}
	}
	return false
}
