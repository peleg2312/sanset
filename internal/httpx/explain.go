package httpx

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Why a call to a source failed, as a fixed kind (a metric label, bounded)
// and one plain sentence for Settings > Sources, `sanset probe` and the log.
// Gilad: never just "context deadline exceeded" or "EOF".
const (
	KindAuth          = "auth"           // 401: user name or password refused
	KindAuthPaused    = "auth_paused"    // 401 before: sign-ins paused so the account is not locked
	KindForbidden     = "forbidden"      // 403
	KindNotFound      = "not_found"      // 404
	KindBusy          = "busy"           // 429 / 503
	KindSessions      = "sessions"       // "too many sessions" / max concurrent requests
	KindServerError   = "server_error"   // other 5xx
	KindHTML          = "html"           // a web page instead of JSON
	KindTLSUnknownCA  = "tls_unknown_ca" // certificate not signed by a trusted CA
	KindTLSHostname   = "tls_hostname"   // certificate for another name / IP
	KindTLSExpired    = "tls_expired"    // certificate expired or not yet valid
	KindTLSHandshake  = "tls_handshake"  // no common TLS version or cipher
	KindNotTLS        = "not_tls"        // https:// to a plain-HTTP port
	KindDNS           = "dns"            // name does not resolve
	KindRefused       = "refused"        // nothing listens on the port
	KindUnreachable   = "unreachable"    // no route
	KindConnTimeout   = "connect_timeout"
	KindHeaderTimeout = "header_timeout" // connected, sent, no answer
	KindStalled       = "stalled"        // answer started, then stopped
	KindClosed        = "closed"         // EOF / reset by the other side
	KindDeadline      = "deadline"       // the cycle's time ran out
	KindDecode        = "decode"         // answer SANset cannot read
	KindCAFile        = "ca_file"        // ca_file unreadable or holds no certificate
	KindHTTPSPort     = "https_port"     // http:// to an HTTPS port
	KindIncomplete    = "incomplete"     // answers fine, fewer objects than expected
	KindOther         = "other"
)

// kindText is the plain sentence per kind. Details (names, seconds, path)
// are added by Explain where it knows them.
var kindText = map[string]string{
	KindAuth:          "the source refused the user name or password (HTTP 401): check the account and the password in its Secret",
	KindAuthPaused:    "SANset stopped signing in after the source refused the user name or password (HTTP 401), so repeated tries do not lock the account: fix the password in the Secret (used at once) or SANset tries once more later",
	KindForbidden:     "the account is signed in but has no permission for this (HTTP 403): give it the read-only/monitor role",
	KindNotFound:      "the source has no such page (HTTP 404): wrong URL or path, or this API version does not have it",
	KindBusy:          "the source says it is busy (HTTP 429/503): SANset slows down and asks again",
	KindSessions:      "the source refused another session or request for this account (session or concurrent-request limit): another tool may be using the same account",
	KindServerError:   "the source failed to answer (HTTP 5xx): an error inside the source",
	KindHTML:          "the source answered a web page, not data: wrong URL (a UI or login page), or a proxy/load balancer in between",
	KindTLSUnknownCA:  "the source's TLS certificate is not signed by a CA SANset trusts: set ca_file to the internal CA (PEM or DER)",
	KindTLSHostname:   "the source's TLS certificate is for another name than the one in the URL: use that name in the URL, or set tls_server_name",
	KindTLSExpired:    "the source's TLS certificate has expired or is not valid yet (or a clock is wrong)",
	KindTLSHandshake:  "the TLS handshake failed: the source and SANset share no TLS version or cipher (needs TLS 1.2 or later; old gear with only TLS 1.0/1.1 or CBC/3DES ciphers: set tls_legacy: true)",
	KindNotTLS:        "the port answers plain HTTP, not HTTPS: use http:// or the HTTPS port",
	KindDNS:           "the host name does not resolve (DNS): check the name or use the IP address",
	KindRefused:       "connection refused: nothing listens on that address and port (service down or wrong port)",
	KindUnreachable:   "no network route to the source (routing or firewall)",
	KindConnTimeout:   "no answer to the connection attempt (a firewall dropping packets, or the host is down)",
	KindHeaderTimeout: "connected and sent the request, but the source did not start to answer in time (overloaded or hung)",
	KindStalled:       "the answer started, then stopped sending data",
	KindClosed:        "the source closed the connection without an answer (its session or connection limit, a restart, or a proxy/load balancer cutting it)",
	KindDeadline:      "the cycle ran out of time waiting for the source",
	KindDecode:        "the source answered something SANset cannot read",
	KindCAFile:        "the ca_file cannot be used: it is missing, unreadable or holds no certificate",
	KindHTTPSPort:     "the port speaks HTTPS, the url says http://: use https:// in the url",
	KindIncomplete:    "the source answered, but with fewer objects than expected (some arrays, ports or volumes are missing from its answers)",
	KindOther:         "the call failed",
}

// ErrIncomplete marks a cycle whose answers were all fine but held fewer
// objects than expected (no-gap rule 4). Sources wrap it so the Sources
// page says "half working: fewer objects than expected".
var ErrIncomplete = errors.New("fewer objects than expected")

// KindText is the plain sentence for a kind ("" for an unknown kind).
func KindText(kind string) string { return kindText[kind] }

// ConnError is a call that got no HTTP answer: it carries the kind and the
// phase the call had reached, and unwraps to the transport's error.
type ConnError struct {
	Method, Path string
	Kind         string
	Plain        string
	Err          error
}

func (e *ConnError) Error() string {
	return fmt.Sprintf("%s %s: %s (%v)", e.Method, e.Path, e.Plain, e.Err)
}

func (e *ConnError) Unwrap() error { return e.Err }

// phase is how far a call got, from net/http/httptrace.
type phase struct {
	connected, wrote, firstByte bool
	start                       time.Time
}

// connErr explains a transport error. ctx is the call's own context
// (cancelled at the cycle deadline); waited is how long the call took.
func connErr(method, path string, err error, ph *phase, parent context.Context) error {
	var ue *url.Error
	inner := err
	if errors.As(err, &ue) {
		inner = ue.Err // drop the URL: it repeats the path and carries the whole query
	}
	kind, plain := classifyTransport(err, ph, parent)
	return &ConnError{Method: method, Path: path, Kind: kind, Plain: plain, Err: inner}
}

func classifyTransport(err error, ph *phase, parent context.Context) (string, string) {
	waited := ""
	if ph != nil && !ph.start.IsZero() {
		waited = " after " + time.Since(ph.start).Round(100*time.Millisecond).String()
	}
	if k, s, ok := classifyTLS(err); ok {
		return k, s
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return KindDNS, kindText[KindDNS] + " (" + dns.Name + ")"
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return KindRefused, kindText[KindRefused]
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return KindUnreachable, kindText[KindUnreachable]
	}
	if parent != nil && errors.Is(parent.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) && (parent == nil || parent.Err() != nil) {
		return KindDeadline, kindText[KindDeadline] + phaseText(ph) + waited
	}
	msg := err.Error()
	var op *net.OpError
	switch {
	case strings.Contains(msg, "timeout awaiting response headers"):
		return KindHeaderTimeout, kindText[KindHeaderTimeout] + waited
	case strings.Contains(msg, "TLS handshake timeout"):
		return KindConnTimeout, "connected, but the TLS handshake got no answer in time (a proxy or a server that is not TLS?)"
	case errors.As(err, &op) && op.Op == "dial" && op.Timeout():
		return KindConnTimeout, kindText[KindConnTimeout] + waited
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE),
		strings.Contains(msg, "server closed idle connection"), strings.Contains(msg, "connection reset"):
		return KindClosed, kindText[KindClosed] + phaseText(ph)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return KindHeaderTimeout, kindText[KindHeaderTimeout] + waited
	}
	return KindOther, kindText[KindOther]
}

func phaseText(ph *phase) string {
	switch {
	case ph == nil:
		return ""
	case ph.firstByte:
		return " (the answer was arriving)"
	case ph.wrote:
		return " (request sent, no answer yet)"
	case ph.connected:
		return " (connected, request not sent)"
	}
	return " (not connected yet)"
}

func classifyTLS(err error) (string, string, bool) {
	var ua x509.UnknownAuthorityError
	var he x509.HostnameError
	var ci x509.CertificateInvalidError
	var rh tls.RecordHeaderError
	var al tls.AlertError
	switch {
	case errors.As(err, &ua):
		s := kindText[KindTLSUnknownCA]
		if ua.Cert != nil {
			s += fmt.Sprintf(" (certificate issued by %q)", ua.Cert.Issuer.String())
		}
		return KindTLSUnknownCA, s, true
	case errors.As(err, &he):
		s := kindText[KindTLSHostname]
		if he.Certificate != nil {
			names := append([]string{}, he.Certificate.DNSNames...)
			for _, ip := range he.Certificate.IPAddresses {
				names = append(names, ip.String())
			}
			if len(names) == 0 && he.Certificate.Subject.CommonName != "" {
				names = append(names, he.Certificate.Subject.CommonName+" (common name only: not accepted, the certificate needs a subject alternative name)")
			}
			s += fmt.Sprintf(" (asked %q; certificate is for %s)", he.Host, strings.Join(names, ", "))
		}
		return KindTLSHostname, s, true
	case errors.As(err, &ci):
		if ci.Reason == x509.Expired {
			return KindTLSExpired, kindText[KindTLSExpired], true
		}
		return KindTLSUnknownCA, "the source's TLS certificate is refused: " + ci.Error(), true
	case errors.As(err, &rh):
		return KindNotTLS, kindText[KindNotTLS], true
	case errors.As(err, &al):
		return KindTLSHandshake, kindText[KindTLSHandshake] + " (source said: " + al.Error() + ")", true
	}
	msg := err.Error()
	if strings.Contains(msg, "server gave HTTP response to HTTPS client") {
		return KindNotTLS, kindText[KindNotTLS], true
	}
	if strings.Contains(msg, "protocol version not supported") || strings.Contains(msg, "no cipher suite supported") || strings.Contains(msg, "handshake failure") {
		return KindTLSHandshake, kindText[KindTLSHandshake], true
	}
	return "", "", false
}

// statusKind is the kind of an HTTP error answer.
func statusKind(code int, body string) string {
	low := strings.ToLower(body)
	switch {
	case code == 400 && strings.Contains(low, "http request to an https server"):
		return KindHTTPSPort // Go, nginx and others answer a plain request on a TLS port with 400
	case sessionLimit(low):
		return KindSessions
	case code == 401:
		return KindAuth
	case code == 403:
		return KindForbidden
	case code == 404:
		return KindNotFound
	case code == 429 || code == 503:
		return KindBusy
	case code >= 500:
		return KindServerError
	case strings.HasPrefix(strings.TrimSpace(low), "<"):
		return KindHTML
	}
	return ""
}

// sessionLimit: PowerFlex gateways and Unisphere refuse a session or a
// request past the per-user limit with a message, not a code of its own.
func sessionLimit(low string) bool {
	if !strings.Contains(low, "session") && !strings.Contains(low, "concurrent") && !strings.Contains(low, "too many") {
		return false
	}
	for _, w := range []string{"too many", "maximum", "max ", "limit", "exceed"} {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// Plain is the plain sentence for this answer ("" when none fits).
func (e *StatusError) Plain() string {
	k := statusKind(e.Code, e.Body)
	s := kindText[k]
	if s == "" {
		return ""
	}
	if m := bodyMessage(e.Body); m != "" {
		s += "; source said: " + m
	}
	return s
}

// bodyMessage is the "message" of a JSON error answer (Unisphere and
// PowerFlex both answer {"message": ..., "httpStatusCode": ..., "errorCode": ...};
// gopowermax types.Error, goscaleio types.Error), clipped.
func bodyMessage(body string) string {
	var b struct {
		Message string `json:"message"`
		Error   any    `json:"error"`
	}
	if json.Unmarshal([]byte(body), &b) != nil {
		return ""
	}
	m := strings.TrimSpace(b.Message)
	if m == "" {
		if s, ok := b.Error.(string); ok {
			m = s
		}
	}
	if len(m) > 160 {
		m = m[:160] + "..."
	}
	return m
}

// Explain gives the kind and plain sentence for any error a source call
// returned (possibly wrapped). ok is false when err carries nothing this
// package can explain.
func Explain(err error) (kind, plain string, ok bool) {
	if err == nil {
		return "", "", false
	}
	var ap *AuthPausedError
	if errors.As(err, &ap) {
		return KindAuthPaused, ap.plain(), true
	}
	var ce *ConnError
	if errors.As(err, &ce) {
		return ce.Kind, ce.Plain, true
	}
	var cf *CAFileError
	if errors.As(err, &cf) {
		return KindCAFile, cf.Error(), true
	}
	var se *StatusError
	if errors.As(err, &se) {
		if k := statusKind(se.Code, se.Body); k != "" {
			return k, se.Plain(), true
		}
		return KindOther, fmt.Sprintf("the source answered HTTP %d", se.Code), true
	}
	if errors.Is(err, ErrHTMLAnswer) {
		return KindHTML, kindText[KindHTML], true
	}
	if errors.Is(err, ErrIncomplete) {
		return KindIncomplete, kindText[KindIncomplete], true
	}
	if errors.Is(err, ErrStalled) {
		return KindStalled, kindText[KindStalled], true
	}
	var syn *json.SyntaxError
	if errors.As(err, &syn) {
		if strings.Contains(err.Error(), "invalid character '<'") {
			return KindHTML, kindText[KindHTML], true
		}
		return KindDecode, kindText[KindDecode], true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return KindDeadline, kindText[KindDeadline], true
	}
	if k, s, ok := classifyTLS(err); ok {
		return k, s, true
	}
	return "", "", false
}
