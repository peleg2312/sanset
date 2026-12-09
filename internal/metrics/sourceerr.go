package metrics

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// SourceError publishes why the last cycle of a source failed, so the
// Sources page can say it in words instead of only "no success for 20 min":
// sanset_source_error_info{source,instance,reason} = unix time of the failed
// cycle. A good cycle sets the current series to 0. A new reason replaces the
// series of the old one (as SourceInfo does), so a source has one series at a
// time on /metrics; the API reads the newest value and shows it only when it
// is newer than the last success. nil err means the cycle went well.
func SourceError(source, instance string, err error, at time.Time) {
	k := source + "/" + instance
	errMu.Lock()
	defer errMu.Unlock()
	old := errNames[k]
	if err == nil {
		if old != "" {
			gauge(old, 0)
		}
		return
	}
	name := fmt.Sprintf(`sanset_source_error_info{source=%q,instance=%q,reason=%q}`, source, instance, ErrorReason(err))
	if old != "" && old != name {
		Self.UnregisterMetric(old)
	}
	errNames[k] = name
	gauge(name, float64(at.Unix()))
}

var (
	errMu    sync.Mutex
	errNames = map[string]string{}
)

// forgetErrors drops the error series of an instance (ForgetInstance removes
// the metric itself).
func forgetErrors(instance string) {
	errMu.Lock()
	defer errMu.Unlock()
	for k := range errNames {
		if _, inst, _ := strings.Cut(k, "/"); inst == instance {
			delete(errNames, k)
		}
	}
}

// reasonMax keeps a reason short enough for a table cell and a label.
const reasonMax = 240

var spaces = regexp.MustCompile(`\s+`)

// ErrorReason is a cycle error as an operator reads it: what kind of
// failure first (sign-in, certificate, no answer, refused connection ...),
// then the error itself, shortened. The kind comes from the standard
// library's and the sources' own error texts, so it works for every source.
func ErrorReason(err error) string {
	msg := spaces.ReplaceAllString(strings.TrimSpace(err.Error()), " ")
	msg = strings.TrimPrefix(msg, "partial: ")
	kind := errorKind(msg)
	out := msg
	if kind != "" {
		out = kind + ": " + msg
	}
	if len(out) > reasonMax {
		cut := reasonMax - 3
		for cut > 0 && out[cut]&0xC0 == 0x80 { // not inside a UTF-8 rune
			cut--
		}
		out = out[:cut] + "..."
	}
	return out
}

// errorKinds: the first match names the failure. Texts are Go's own
// (net/http, crypto/x509, net) and SANset's (httpx "HTTP 401", the sources'
// session and NX-API errors).
var errorKinds = []struct{ match, kind string }{
	{"certificate signed by unknown authority", "TLS certificate not trusted (check ca_file)"},
	{"certificate has expired", "TLS certificate expired or not yet valid"},
	{"not yet valid", "TLS certificate expired or not yet valid"},
	{"certificate is valid for", "TLS certificate does not name this host"},
	{"x509:", "TLS certificate problem"},
	{"tls:", "TLS handshake failed"},
	{"HTTP 401", "sign-in refused (user or password)"},
	{"HTTP 403", "access refused (role or permissions)"},
	{"Authorization required", "session expired or sign-in refused"},
	{"aaaLogin", "sign-in failed"},
	{"Maximum sessions", "no free session on the source (session limit)"},
	{"HTTP 429", "source busy (too many requests)"},
	{"HTTP 503", "source busy or unavailable (503)"},
	{"HTTP 413", "answer too large for the source"},
	{"HTTP 5", "source answered with a server error"},
	{"connection refused", "connection refused (service off or wrong port)"},
	{"no such host", "host name not found (DNS)"},
	{"no route to host", "network unreachable"},
	{"network is unreachable", "network unreachable"},
	{"connection reset", "connection dropped by the source"},
	{"broken pipe", "connection dropped by the source"},
	{"EOF", "connection dropped by the source"},
	{"timeout awaiting response headers", "no answer in time (slow source)"},
	{"Client.Timeout", "no answer in time (slow source)"},
	{"i/o timeout", "no answer in time"},
	{"deadline exceeded", "cycle ran out of time"},
	{"invalid character", "answer could not be read"},
	{"cannot unmarshal", "answer could not be read"},
	{"output count mismatch", "switch answered fewer outputs than asked"},
	{"Permission denied", "the source refused a command (account role)"},
	{"Input CLI command error", "the switch refused a command"},
	{"Structured output unsupported", "no JSON for a command on this release"},
}

func errorKind(msg string) string {
	for _, k := range errorKinds {
		if strings.Contains(msg, k.match) {
			return k.kind
		}
	}
	return ""
}
