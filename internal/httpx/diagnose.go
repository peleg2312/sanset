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
	"strings"
	"syscall"
)

// Diagnosis is what went wrong with a call to a source, in words an operator
// can act on: a short class (a metric label, bounded), a plain sentence and a
// hint. Diagnose builds it from the error a call returned.
//
// It relies on the error types Go's net, net/http and crypto/tls give back
// (wrapped, so errors.As finds them):
//   - *net.DNSError (IsNotFound) for a name DNS does not know
//     (https://pkg.go.dev/net#DNSError);
//   - syscall.ECONNREFUSED / ECONNRESET / EHOSTUNREACH inside *net.OpError;
//   - *tls.CertificateVerificationError wrapping x509.UnknownAuthorityError,
//     x509.HostnameError or x509.CertificateInvalidError{Reason: Expired}
//     (https://pkg.go.dev/crypto/tls#CertificateVerificationError, Go 1.20+);
//   - tls.AlertError for an alert the server sent (Go 1.21+);
//   - net/http's "server gave HTTP response to HTTPS client" when an https
//     URL meets a plain HTTP port (Transport turns tls.RecordHeaderError into
//     that text, https://pkg.go.dev/net/http source transport.go);
//   - "timeout awaiting response headers" (Transport.ResponseHeaderTimeout)
//     and context.DeadlineExceeded for a cycle deadline.
type Diagnosis struct {
	Class string // one of the Class* constants
	What  string // what happened, plain words
	Hint  string // what to check
	Host  string // the host:port that was called, when known
	Code  int    // HTTP status, when the source answered
}

// Diagnosis classes. Kept few and stable: they are a metric label
// (sanset_source_problem{class}) and the UI maps them to words.
const (
	ClassDNS         = "dns"
	ClassRefused     = "refused"
	ClassUnreachable = "unreachable"
	ClassReset       = "reset"
	ClassTimeout     = "timeout"
	ClassStalled     = "stalled"
	ClassTLSCA       = "tls_unknown_ca"
	ClassTLSName     = "tls_hostname"
	ClassTLSExpired  = "tls_expired"
	ClassTLSOther    = "tls"
	ClassPlainHTTP   = "plain_http"    // https:// URL, the port speaks plain HTTP
	ClassHTTPToTLS   = "http_to_https" // http:// URL, the port speaks HTTPS
	ClassAuth        = "auth"
	ClassForbidden   = "forbidden"
	ClassLocked      = "locked"
	ClassNotFound    = "not_found"
	ClassRateLimited = "rate_limited"
	ClassUnavailable = "unavailable"
	ClassServerError = "server_error"
	ClassBadRequest  = "bad_request"
	ClassHTMLAnswer  = "html_answer"
	ClassBadAnswer   = "bad_answer"
	ClassReadOnly    = "read_only_refused"
	ClassConfig      = "config"
	ClassIncomplete  = "incomplete"
	ClassOther       = "other"
)

// ErrIncomplete marks a cycle whose answers were all fine but held fewer
// objects than expected (no-gap rule 4). Sources wrap it so the Sources
// page says "half working: N of M objects".
var ErrIncomplete = errors.New("fewer objects than expected")

var classText = map[string][2]string{
	ClassDNS:         {"the source's host name is not in DNS", "check the url in the source settings and the DNS servers of the cluster nodes (a typo, or a name only resolvable from another network)"},
	ClassRefused:     {"connection refused: nothing listens on that port", "check the port in the url (Unisphere 8443, NX-API 8443 or 443, OpenShift 6443) and that the service is running"},
	ClassUnreachable: {"no route to the host", "a firewall or routing problem between the SANset nodes and the source; check that the source's management address is reachable from the cluster network"},
	ClassReset:       {"the connection was cut mid-answer", "the source or a firewall/load balancer in between closed the connection; check its idle and session timeouts, and the source's own logs"},
	ClassTimeout:     {"the source did not answer in time", "the source is slow or overloaded, or a firewall drops the packets silently; compare with the cycle duration on this page and the source's own load"},
	ClassStalled:     {"the answer stopped arriving half way", "the source sent part of an answer and then nothing; usually a busy source or a proxy in between"},
	ClassTLSCA:       {"the source's certificate is signed by a CA SANset does not trust", "set ca_file for this source to the CA that signed its certificate (the site CA, or the source's own self-signed certificate)"},
	ClassTLSName:     {"the source's certificate is for another host name", "use the host name the certificate was issued for in the url, or set tls_server_name when the url is an IP address"},
	ClassTLSExpired:  {"the source's certificate has expired (or is not valid yet)", "renew the certificate on the source; also check that the clocks of the source and the SANset nodes are right"},
	ClassTLSOther:    {"the TLS handshake failed", "the source refused our TLS settings (protocol or ciphers; SANset needs TLS 1.2 or later) or asks for a client certificate"},
	ClassPlainHTTP:   {"the port answers plain HTTP, not HTTPS", "the url says https:// but this port speaks plain HTTP: use the HTTPS port, or http:// if the source really has no TLS"},
	ClassHTTPToTLS:   {"the port expects HTTPS", "the url says http:// but this port speaks HTTPS: change the url to https://"},
	ClassAuth:        {"the source refused the user name or password (401)", "check the user and the password Secret; an expired or changed password also shows this"},
	ClassForbidden:   {"the user signed in but lacks the rights for this call (403)", "give the account the read-only/monitor role this source needs (see Needs on this page)"},
	ClassLocked:      {"the account is locked or disabled", "unlock the account on the source; repeated bad passwords lock it, so fix the password first"},
	ClassNotFound:    {"the source does not know this API path (404)", "the source's version may not have this API (Unisphere 10.1+, Aria 8.x, NX-API enabled with 'feature nxapi'), or the url has an extra path"},
	ClassRateLimited: {"the source asked us to slow down (429)", "SANset halves its call rate on its own; lower budget.max_calls_per_second if this stays"},
	ClassUnavailable: {"the source says it is unavailable (503)", "the source is in maintenance, starting up or overloaded; it is asked again next cycle"},
	ClassServerError: {"the source answered with a server error (5xx)", "an error inside the source; check its own logs and health"},
	ClassBadRequest:  {"the source rejected the request (4xx)", "the source's version may expect other parameters; see the collector log for the full answer"},
	ClassHTMLAnswer:  {"the source answered with a web page instead of data", "the url points at a login or portal page (a reverse proxy or SSO), not the API; use the API host and port"},
	ClassBadAnswer:   {"the source's answer could not be read", "an unexpected answer format, often another API version; the collector log has the start of the answer"},
	ClassReadOnly:    {"SANset refused a write call", "a bug: SANset only reads; report it"},
	ClassConfig:      {"the source is not configured right", "see the collector log for the field"},
	ClassIncomplete:  {"some objects were missing from the answers", "part of the source answered; the missing objects are asked again next cycle"},
	ClassOther:       {"the call failed", "see the collector log for the full error"},
}

// ClassText gives the plain sentence and hint for a class.
func ClassText(class string) (what, hint string) {
	t, ok := classText[class]
	if !ok {
		t = classText[ClassOther]
	}
	return t[0], t[1]
}

// Diagnose explains err. A nil error gives a zero Diagnosis.
func Diagnose(err error) Diagnosis {
	if err == nil {
		return Diagnosis{}
	}
	d := Diagnosis{Class: classify(err)}
	var se *StatusError
	if errors.As(err, &se) {
		d.Code, d.Host = se.Code, se.Host
	}
	var he *hostError
	if d.Host == "" && errors.As(err, &he) {
		d.Host = he.host
	}
	var ue *url.Error
	if d.Host == "" && errors.As(err, &ue) {
		if u, perr := url.Parse(ue.URL); perr == nil {
			d.Host = u.Host
		}
	}
	d.What, d.Hint = ClassText(d.Class)
	return d
}

func classify(err error) string {
	var se *StatusError
	if errors.As(err, &se) {
		return statusClass(se)
	}
	if errors.Is(err, ErrNotReadOnly) {
		return ClassReadOnly
	}
	if errors.Is(err, ErrStalled) {
		return ClassStalled
	}
	if errors.Is(err, ErrIncomplete) {
		return ClassIncomplete
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsTimeout {
			return ClassTimeout
		}
		return ClassDNS
	}
	var unk x509.UnknownAuthorityError
	if errors.As(err, &unk) {
		return ClassTLSCA
	}
	var host x509.HostnameError
	if errors.As(err, &host) {
		return ClassTLSName
	}
	var inv x509.CertificateInvalidError
	if errors.As(err, &inv) {
		if inv.Reason == x509.Expired {
			return ClassTLSExpired
		}
		return ClassTLSOther
	}
	var rh tls.RecordHeaderError
	msg := err.Error()
	if errors.As(err, &rh) || strings.Contains(msg, "server gave HTTP response to HTTPS client") {
		return ClassPlainHTTP
	}
	var alert tls.AlertError
	var cve *tls.CertificateVerificationError
	if errors.As(err, &alert) || errors.As(err, &cve) || strings.Contains(msg, "tls: ") {
		return ClassTLSOther
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return ClassRefused
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return ClassUnreachable
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, io.ErrUnexpectedEOF):
		return ClassReset
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return ClassTimeout
	}
	// A server that closes the connection before any answer: net/http says
	// "EOF" (or "server closed idle connection").
	if errors.Is(err, io.EOF) || strings.Contains(msg, "server closed") {
		return ClassReset
	}
	if errors.Is(err, errHTMLAnswer) || looksHTMLDecode(err) {
		return ClassHTMLAnswer
	}
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	if errors.As(err, &syn) || errors.As(err, &typ) || strings.Contains(msg, ": decode: ") {
		return ClassBadAnswer
	}
	return ClassOther
}

func statusClass(se *StatusError) string {
	body := strings.ToLower(se.Body)
	locked := strings.Contains(body, "locked") || strings.Contains(body, "disabled") || strings.Contains(body, "lockout")
	switch {
	case se.Code == http.StatusUnauthorized && locked, se.Code == http.StatusForbidden && locked:
		return ClassLocked
	case se.Code == http.StatusUnauthorized:
		return ClassAuth
	case se.Code == http.StatusForbidden:
		return ClassForbidden
	case se.Code == http.StatusNotFound:
		return ClassNotFound
	case se.Code == http.StatusTooManyRequests:
		return ClassRateLimited
	case se.Code == http.StatusServiceUnavailable:
		return ClassUnavailable
	case se.Code == http.StatusBadRequest && strings.Contains(body, "http request to an https server"):
		// Go and nginx answer a plain request on a TLS port this way.
		return ClassHTTPToTLS
	case se.Code >= 500:
		return ClassServerError
	case se.HTML:
		return ClassHTMLAnswer
	case se.Code >= 400:
		return ClassBadRequest
	}
	return ClassOther
}

// errHTMLAnswer: a 2xx answer whose body is an HTML page where data was asked.
var errHTMLAnswer = errors.New("answered with an HTML page, not data")

// looksHTMLDecode: encoding/json's "invalid character '<' looking for
// beginning of value" is what an HTML login page gives a JSON decoder.
func looksHTMLDecode(err error) bool {
	var syn *json.SyntaxError
	return errors.As(err, &syn) && strings.Contains(syn.Error(), "invalid character '<'")
}

// Summary is one line for logs and the Sources page: what happened, on which
// host, and the HTTP status when there was one. Never the request body.
func (d Diagnosis) Summary() string {
	if d.Class == "" {
		return ""
	}
	s := d.What
	if d.Host != "" {
		s += " (" + d.Host + ")"
	}
	return s
}

// LogAttrs are the slog attributes of a diagnosis: class, host, hint.
func (d Diagnosis) LogAttrs() []any {
	if d.Class == "" {
		return nil
	}
	a := []any{"problem", d.Class, "what", d.What}
	if d.Host != "" {
		a = append(a, "host", d.Host)
	}
	if d.Code != 0 {
		a = append(a, "status", d.Code)
	}
	return append(a, "hint", d.Hint)
}

// isHTML: the answer is a web page. Content-Type text/html alone is not
// enough (some sources label JSON so): the body must start with markup.
func isHTML(h http.Header, body []byte) bool {
	b := strings.TrimSpace(strings.ToLower(string(body)))
	if !strings.HasPrefix(b, "<") || strings.HasPrefix(b, "<?xml") {
		return false
	}
	return strings.HasPrefix(b, "<!doctype html") || strings.HasPrefix(b, "<html") || strings.Contains(b, "<head") || strings.Contains(b, "<body") ||
		strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/html")
}

// htmlSummary is a web page cut to its title: logs and the UI get
// "HTML page "Sign in"", not 512 bytes of markup.
func htmlSummary(body string) string {
	l := strings.ToLower(body)
	if i := strings.Index(l, "<title>"); i >= 0 {
		rest := body[i+len("<title>"):]
		if j := strings.Index(strings.ToLower(rest), "</title>"); j >= 0 {
			if t := strings.Join(strings.Fields(rest[:j]), " "); t != "" {
				return fmt.Sprintf("HTML page %q", t)
			}
		}
	}
	return "an HTML page"
}

// hostError carries the host of a call that failed after its answer began
// (a cut or unreadable answer). Its text is the wrapped error's.
type hostError struct {
	host string
	err  error
}

func (e *hostError) Error() string { return e.err.Error() }
func (e *hostError) Unwrap() error { return e.err }
