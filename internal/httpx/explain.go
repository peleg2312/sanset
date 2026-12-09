package httpx

// Explain and ErrDetail turn a source error into words for the Sources page,
// the collector log and sanset probe: what went wrong and what to check.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"

	"github.com/peleg2312/sanset/internal/sched"
)

var (
	queryRe = regexp.MustCompile(`\?[^\s"']*`)
	titleRe = regexp.MustCompile(`titled "([^"]{1,80})"`)
	spaceRe = regexp.MustCompile(`\s+`)
	// secretRe hides what looks like a credential in an error text.
	secretRe = regexp.MustCompile(`(?i)(\b(?:password|passwd|token|secret|apikey|api_key)["']?\s*[:=]\s*["']?|\b(?:bearer|basic)\s+)[^\s,;&"']+`)
)

// ErrDetail is the error text, short, without query strings or anything
// that looks like a credential.
func ErrDetail(err error) string {
	s := err.Error()
	s = queryRe.ReplaceAllString(s, "")
	s = secretRe.ReplaceAllString(s, "${1}***")
	s = strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "..."
	}
	return s
}

// Explain turns a cycle error into one plain line: what went wrong and what
// to check. Unknown errors give their short text.
func Explain(err error) string {
	if err == nil {
		return ""
	}
	var (
		se   *StatusError
		dns  *net.DNSError
		uae  x509.UnknownAuthorityError
		hne  x509.HostnameError
		cie  x509.CertificateInvalidError
		rhe  tls.RecordHeaderError
		verr *tls.CertificateVerificationError
	)
	msg := err.Error()
	low := strings.ToLower(msg)
	prefix := ""
	if sched.IsPartial(err) {
		prefix = "partly failed: "
	}
	switch {
	case errors.Is(err, ErrNotReadOnly):
		return prefix + "a write was refused (SANset is read-only)"
	case errors.As(err, &se):
		return prefix + statusLine(se)
	case errors.As(err, &dns):
		return prefix + "DNS cannot find " + dns.Name + " (check the source URL and the cluster's DNS)"
	case errors.As(err, &hne):
		return prefix + "TLS certificate is not for this host name (" + ErrDetail(hne) + ")"
	case errors.As(err, &uae), strings.Contains(low, "certificate signed by unknown authority"):
		return prefix + "TLS certificate is not trusted (add its CA in the source's CA file)"
	case errors.As(err, &cie), strings.Contains(low, "certificate has expired"), strings.Contains(low, "not yet valid"):
		if strings.Contains(low, "expired") || cie.Reason == x509.Expired {
			return prefix + "TLS certificate has expired or is not valid yet (check the source's certificate and the clocks)"
		}
		return prefix + "TLS certificate is not valid (" + ErrDetail(err) + ")"
	case errors.As(err, &verr):
		return prefix + "TLS certificate is not trusted (" + ErrDetail(verr) + ")"
	case errors.As(err, &rhe), strings.Contains(low, "server gave http response to https client"), strings.Contains(low, "first record does not look like a tls handshake"):
		return prefix + "the source does not speak TLS on this port (http:// vs https:// or wrong port)"
	case strings.Contains(low, "tls: handshake failure"), strings.Contains(low, "remote error: tls"), strings.Contains(low, "tls handshake"):
		return prefix + "TLS handshake failed (" + ErrDetail(err) + ")"
	case strings.Contains(low, "redirects"), strings.Contains(low, "refused a redirect"):
		return prefix + "the source keeps redirecting (to a sign-in page or another scheme?): " + ErrDetail(err)
	case strings.Contains(low, "connection refused"):
		return prefix + "connection refused (the service is down or the port is wrong)"
	case strings.Contains(low, "no route to host"), strings.Contains(low, "network is unreachable"):
		return prefix + "no route to the source (network or firewall)"
	case strings.Contains(low, "connection reset"), strings.Contains(low, "broken pipe"):
		return prefix + "connection reset by the source or a firewall"
	case errors.Is(err, ErrStalled):
		return prefix + "the answer stopped arriving midway (the source stalled)"
	case errors.Is(err, io.ErrUnexpectedEOF), strings.Contains(low, "unexpected eof"):
		return prefix + "the answer was cut off midway (connection closed early)"
	case strings.Contains(low, "invalid character '<'"), strings.Contains(low, "html"):
		if m := titleRe.FindStringSubmatch(msg); m != nil {
			return prefix + "the source answered an HTML page titled \"" + m[1] + "\" instead of data (a login, proxy or error page)"
		}
		return prefix + "the source answered an HTML page instead of data (a login, proxy or error page)"
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(low, "deadline exceeded"), strings.Contains(low, "timeout"):
		return prefix + "timed out (the source is slow or does not answer; the cycle may use 60% of its interval)"
	case strings.Contains(low, "eof"):
		return prefix + "the source closed the connection without an answer"
	}
	return prefix + strings.TrimPrefix(ErrDetail(err), "partial: ")
}

func statusLine(se *StatusError) string {
	switch c := se.Code; {
	case c == http.StatusUnauthorized:
		return "sign-in refused (HTTP 401): check the user name and password or token"
	case c == http.StatusForbidden:
		return "access denied (HTTP 403): the account lacks a read permission for " + se.Path
	case c == http.StatusNotFound:
		return "not found (HTTP 404) at " + se.Path + ": check the URL and the source's version"
	case c == http.StatusTooManyRequests:
		return "the source is rate limiting SANset (HTTP 429); calls were slowed down"
	case c == http.StatusServiceUnavailable:
		return "the source is unavailable or overloaded (HTTP 503)"
	case c == http.StatusProxyAuthRequired:
		return "a proxy asks for sign-in (HTTP 407): the source URL goes through a proxy"
	case c >= 500:
		return fmt.Sprintf("the source failed (HTTP %d) at %s", c, se.Path)
	}
	return fmt.Sprintf("HTTP %d at %s", se.Code, se.Path)
}

// untrusted: the source's certificate was refused (unknown CA, wrong host
// name, expired). Trying again only adds calls and log lines.
func untrusted(err error) bool {
	var (
		uae  x509.UnknownAuthorityError
		hne  x509.HostnameError
		cie  x509.CertificateInvalidError
		verr *tls.CertificateVerificationError
	)
	return errors.As(err, &uae) || errors.As(err, &hne) || errors.As(err, &cie) || errors.As(err, &verr)
}
