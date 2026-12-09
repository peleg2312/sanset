package sources

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Explain is the plain reason for a cycle error, for the Sources page
// (Why) and the logs: what went wrong in words an operator acts on, then
// the error itself, cut to a readable length. "" for nil.
func Explain(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	if why := reason(err); why != "" && !strings.Contains(msg, why) {
		return why + " (" + msg + ")"
	}
	return msg
}

func reason(err error) string {
	var (
		dns     *net.DNSError
		unknown x509.UnknownAuthorityError
		host    x509.HostnameError
		inv     x509.CertificateInvalidError
		verify  *tls.CertificateVerificationError
		rec     tls.RecordHeaderError
		se      *httpx.StatusError
		syn     *json.SyntaxError
		held    *LoginHeldError
		ne      net.Error
	)
	switch {
	case errors.As(err, &held):
		return "sign-in held after a refused one (AD lockout protection)"
	case errors.As(err, &dns):
		return "the source's name does not resolve (DNS)"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused: nothing listens on that address and port"
	case errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH):
		return "no route to the source (network or firewall)"
	case errors.Is(err, syscall.ECONNRESET):
		return "the connection was reset (a firewall, load balancer or the source closed it)"
	case errors.As(err, &host):
		return "TLS: the certificate does not name this host (set tls_server_name, or use the name on the certificate)"
	case errors.As(err, &unknown):
		return "TLS: the certificate is signed by a CA SANset does not trust (set ca_file)"
	case errors.As(err, &inv) && inv.Reason == x509.Expired:
		return "TLS: the source's certificate has expired or is not valid yet (check its dates and the clocks)"
	case errors.As(err, &inv), errors.As(err, &verify):
		return "TLS: the source's certificate was not accepted"
	case errors.As(err, &rec):
		return "TLS: the source does not speak TLS on this port (http:// instead of https://?)"
	case errors.As(err, &se):
		return statusReason(se)
	case errors.As(err, &syn) && strings.Contains(err.Error(), "invalid character '<'"):
		return "the source answered an HTML page instead of JSON (a login page, proxy or load balancer error page)"
	case errors.Is(err, httpx.ErrStalled):
		return "the source stopped sending mid-answer"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "the answer was cut off mid-stream"
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		return "timed out: the source is slow or unreachable"
	case strings.Contains(err.Error(), "redirect"):
		return "the source redirected the call (to a login page or another host)"
	}
	return ""
}

func statusReason(se *httpx.StatusError) string {
	switch c := se.Code; {
	case c == http.StatusUnauthorized:
		return "HTTP 401: credentials or token refused"
	case c == http.StatusForbidden:
		return "HTTP 403: the account may not read this (role or permissions)"
	case c == http.StatusNotFound:
		return "HTTP 404: the path does not exist on this server (URL, version or API not enabled)"
	case c == http.StatusTooManyRequests:
		return "HTTP 429: the source asks SANset to slow down"
	case c == http.StatusServiceUnavailable:
		return "HTTP 503: the source is unavailable or overloaded"
	case c == http.StatusBadGateway || c == http.StatusGatewayTimeout:
		return fmt.Sprintf("HTTP %d: a proxy or load balancer in front of the source could not reach it", c)
	case c >= 500:
		return fmt.Sprintf("HTTP %d: the source failed to answer", c)
	}
	return ""
}
