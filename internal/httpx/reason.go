package httpx

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
)

// Reason says in one plain line why a call or a cycle failed, for the
// Sources page, the OpenShift page and the probe: "token refused (HTTP 401)",
// "TLS: certificate not trusted", "host not found (DNS)". It names the kind
// of failure first and keeps the detail short; "" for nil.
func Reason(err error) string {
	if err == nil {
		return ""
	}
	var se *StatusError
	if errors.As(err, &se) {
		path := se.Path
		switch {
		case se.Code == http.StatusUnauthorized:
			return "sign-in refused (HTTP 401 on " + path + "): token or password wrong or expired"
		case se.Code == http.StatusForbidden:
			return "access refused (HTTP 403 on " + path + "): the account lacks the right to read it" + bodyHint(se.Body)
		case se.Code == http.StatusTooManyRequests:
			return "source busy (HTTP 429 on " + path + "): asked to slow down, retried after its Retry-After"
		case se.Code == http.StatusNotFound:
			return "not found (HTTP 404 on " + path + "): wrong URL or API version"
		case se.Code == http.StatusGone:
			return "list expired (HTTP 410 on " + path + ")"
		case se.Code >= 500:
			return fmt.Sprintf("source error (HTTP %d on %s)%s", se.Code, path, bodyHint(se.Body))
		}
		return fmt.Sprintf("HTTP %d on %s%s", se.Code, path, bodyHint(se.Body))
	}
	var ua x509.UnknownAuthorityError
	var hn x509.HostnameError
	var ci x509.CertificateInvalidError
	var dns *net.DNSError
	switch {
	case errors.As(err, &ua):
		return "TLS: certificate not trusted (set ca_file to the CA that signed it)"
	case errors.As(err, &hn):
		return "TLS: certificate is not for this host name (" + hn.Error() + "; set tls_server_name)"
	case errors.As(err, &ci):
		if ci.Reason == x509.Expired {
			return "TLS: certificate expired or not yet valid (" + ci.Detail + ")"
		}
		return "TLS: certificate invalid (" + ci.Error() + ")"
	case errors.As(err, &dns):
		return "host not found (DNS: " + dns.Name + ")"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused (nothing listens on that port, or a firewall rejects it)"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection reset by the source or a firewall"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "host unreachable (routing or firewall)"
	case errors.Is(err, ErrStalled):
		return "the answer stalled mid-transfer"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the source closed the connection without a whole answer (a load balancer, proxy or the server dropped it)"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out (cycle deadline reached)"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timed out waiting for the source"
	}
	s := err.Error()
	if strings.Contains(s, "tls: ") || strings.Contains(s, "x509: ") {
		return "TLS: " + cutLine(s, 160)
	}
	return cutLine(s, 200)
}

// bodyHint is ": <message>" from a Kubernetes Status or a short body.
func bodyHint(body string) string {
	if body == "" {
		return ""
	}
	var st struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(body), &st) == nil && st.Message != "" {
		return ": " + cutLine(strings.ReplaceAll(st.Message, `"`, "'"), 160)
	}
	if i := strings.Index(body, `"message":"`); i >= 0 { // a body cut at 512 bytes
		m := body[i+len(`"message":"`):]
		for j := 0; j < len(m); j++ {
			if m[j] == '\\' {
				j++
				continue
			}
			if m[j] == '"' {
				m = m[:j]
				break
			}
		}
		return ": " + cutLine(strings.ReplaceAll(m, `\"`, "'"), 160)
	}
	if strings.HasPrefix(strings.TrimSpace(body), "<") {
		return "" // an HTML page says nothing a person needs here
	}
	return ": " + cutLine(body, 120)
}

func cutLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}
