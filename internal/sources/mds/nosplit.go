package mds

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"syscall"

	"github.com/peleg2312/sanset/internal/httpx"
)

// unreachable: the switch cannot be asked at all (connection refused, host
// not found, certificate not trusted, sign-in refused). Asking the hourly
// commands one by one cannot help: it only sent every command again to a
// switch that answers none, and logged "joined inventory call failed,
// asking one by one" before the real error. A timeout is not unreachable:
// a slow switch answers single commands (docs/mds.md).
func unreachable(err error) bool {
	if err == nil {
		return false
	}
	var se *httpx.StatusError
	if errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
		return true
	}
	var dns *net.DNSError
	var cv *tls.CertificateVerificationError
	var ua x509.UnknownAuthorityError
	var hn x509.HostnameError
	var ci x509.CertificateInvalidError
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) ||
		errors.As(err, &dns) || errors.As(err, &cv) || errors.As(err, &ua) || errors.As(err, &hn) || errors.As(err, &ci)
}
