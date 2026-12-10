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
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
)

// Why a call to a source failed, as a fixed kind (a metric label, bounded)
// and one plain sentence for Settings > Sources, `sanset probe` and the log.
// Gilad: never just "context deadline exceeded" or "EOF".
const (
	KindAuth          = "auth"           // 401: user name or password refused
	KindAuthPaused    = "auth_paused"    // 401 before: sign-ins paused so the account is not locked
	KindForbidden     = "forbidden"      // 403
	KindAnonymous     = "anonymous"      // 403 naming system:anonymous: no credential reached the server
	KindNotFound      = "not_found"      // 404
	KindListExpired   = "list_expired"   // 410: a paged list's continue token expired
	KindBusy          = "busy"           // 429 / 503
	KindSessions      = "sessions"       // "too many sessions" / max concurrent requests
	KindServerError   = "server_error"   // other 5xx
	KindGateway       = "gateway"        // 502 / 504 from a proxy or load balancer in front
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
	KindAnonymous:     "no sign-in reached the server (HTTP 403 for system:anonymous): set a token, or a user name and password (OpenShift), and check that Settings > Sources does not hold an older copy of this source without them",
	KindNotFound:      "the source has no such page (HTTP 404): wrong URL or path, or this API version does not have it",
	KindListExpired:   "the source dropped the paged list before SANset finished reading it (HTTP 410): the list is read again from the start",
	KindBusy:          "the source says it is busy (HTTP 429/503): SANset slows down and asks again",
	KindSessions:      "the source refused another session or request for this account (session or concurrent-request limit): another tool may be using the same account",
	KindServerError:   "the source failed to answer (HTTP 5xx): an error inside the source",
	KindGateway:       "a proxy or load balancer in front of the source could not reach it (HTTP 502/504)",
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
	case code == 403 && strings.Contains(low, "system:anonymous"):
		return KindAnonymous
	case code == 403:
		return KindForbidden
	case code == 404:
		return KindNotFound
	case code == 410:
		return KindListExpired
	case code == 429 || code == 503:
		return KindBusy
	case code == 502 || code == 504:
		return KindGateway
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
		Message json.RawMessage `json:"message"`
		Error   json.RawMessage `json:"error"`
		Errors  json.RawMessage `json:"errors"`
	}
	if json.Unmarshal([]byte(body), &b) != nil {
		return cutMessage(body)
	}
	m := ""
	for _, raw := range []json.RawMessage{b.Message, b.Error, b.Errors} {
		if m = strings.TrimSpace(anyMessage(raw, 0)); m != "" {
			break
		}
	}
	if len(m) > 160 {
		m = m[:160] + "..."
	}
	return m
}

// anyMessage reads an error text of any JSON shape a release may use: a
// string, a list of them, or an object holding a "message" (or "error",
// "description", "detail"). "" when there is none.
func anyMessage(raw json.RawMessage, depth int) string {
	if len(raw) == 0 || depth > 3 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		var parts []string
		for _, e := range list {
			if t := strings.TrimSpace(anyMessage(e, depth+1)); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "; ")
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		for _, k := range []string{"message", "error", "description", "detail"} {
			if t := anyMessage(obj[k], depth+1); strings.TrimSpace(t) != "" {
				return t
			}
		}
	}
	return ""
}

// cutMessage is the "message" of a JSON body cut short (bodies are kept to
// 512 bytes, a Kubernetes Status message is often longer), "" when none.
func cutMessage(body string) string {
	i := strings.Index(body, `"message":"`)
	if i < 0 {
		return ""
	}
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
	m = strings.ReplaceAll(m, `\"`, "'")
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
	// Errors of other packages that know their own kind (sources.LoginHeldError).
	var ex interface{ Explain() (kind, plain string) }
	if errors.As(err, &ex) {
		k, p := ex.Explain()
		return k, p, true
	}
	var ap *AuthPausedError
	if errors.As(err, &ap) {
		return KindAuthPaused, ap.plain(), true
	}
	var ce *ConnError
	var inner *StatusError // a sign-in layer's refusal inside a failed call: the refusal is the reason
	if errors.As(err, &ce) && !errors.As(ce.Err, &inner) {
		if ce.Kind == KindOther {
			// A sign-in layer's own error inside the transport (an HTML
			// page where OAuth discovery wanted JSON) says more.
			if k, p, ok := Explain(ce.Err); ok && k != KindOther {
				return k, p, true
			}
		}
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
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return KindDNS, kindText[KindDNS] + " (" + dns.Name + ")", true
	}
	if k, s, ok := classifyTLS(err); ok {
		return k, s, true
	}
	return "", "", false
}

var (
	queryRe  = regexp.MustCompile(`\?[^\s"']*`)
	titledRe = regexp.MustCompile(`titled "([^"]{1,80})"`)
	spaceRe  = regexp.MustCompile(`\s+`)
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

// Why turns a cycle error into one plain line for Settings > Sources, the
// collector log and sanset probe: Explain's sentence when it knows the error,
// otherwise the cases below (errors that lost their type on the way), else
// the short error text. "partly failed: " leads a partial cycle.
func Why(err error) string {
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
	if errors.Is(err, ErrNotReadOnly) {
		return prefix + "a write was refused (SANset is read-only)"
	}
	if se := (*StatusError)(nil); errors.As(err, &se) && se.Code == http.StatusProxyAuthRequired {
		return prefix + "a proxy asks for sign-in (HTTP 407): the source URL goes through a proxy"
	}
	if kind, plain, ok := Explain(err); ok {
		if kind == KindHTML {
			if m := titledRe.FindStringSubmatch(msg); m != nil {
				plain += " (page titled \"" + m[1] + "\")"
			}
		}
		if kind != KindOther || errors.As(err, &se) {
			return prefix + plain
		}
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
		if m := titledRe.FindStringSubmatch(msg); m != nil {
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
