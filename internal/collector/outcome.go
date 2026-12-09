package collector

// Why a source is not working, for the Sources page: each source cycle's
// error (and a source that cannot even start) becomes
// sanset_source_last_error_timestamp{source,instance,kind,reason,detail},
// its value the unix time of the failed cycle. kind is failed (nothing came
// back), partial (some objects came back) or config (the source could not be
// built: password file missing, bad CA). A clean cycle removes it. The API
// reads it from VictoriaMetrics like the other pull metrics and shows reason
// next to the status. sanset_source_breaker_open_until_timestamp says the
// source is paused after failed cycles, and until when;
// sanset_source_cycle_started_timestamp is set while a cycle runs, so one
// that never ends shows as stuck instead of just "no success".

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
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

var (
	outMu    sync.Mutex
	outNames = map[string]string{} // source/instance -> current error series name
)

// setOutcome records how a source's cycle ended: err nil clears the error.
func setOutcome(source, instance string, err error, now time.Time) {
	k := source + "/" + instance
	outMu.Lock()
	defer outMu.Unlock()
	old := outNames[k]
	if err == nil {
		if old != "" {
			metrics.Self.UnregisterMetric(old)
			delete(outNames, k)
		}
		return
	}
	kind := "failed"
	var ce *configErr
	switch {
	case errors.As(err, &ce):
		kind = "config"
	case sched.IsPartial(err):
		kind = "partial"
	}
	name := fmt.Sprintf(`sanset_source_last_error_timestamp{source=%q,instance=%q,kind=%q,reason=%q,detail=%q}`,
		source, instance, kind, Explain(err), errDetail(err))
	if old != "" && old != name {
		metrics.Self.UnregisterMetric(old)
	}
	outNames[k] = name
	metrics.Gauge(name, float64(now.Unix()))
}

// clearConfigOutcome drops a "could not start" error once the source starts.
func clearConfigOutcome(source, instance string) {
	outMu.Lock()
	old := outNames[source+"/"+instance]
	outMu.Unlock()
	if strings.Contains(old, `kind="config"`) {
		setOutcome(source, instance, nil, time.Time{})
	}
}

// configErr marks an error from building a source's client.
type configErr struct{ err error }

func (e *configErr) Error() string { return "cannot start: " + e.err.Error() }
func (e *configErr) Unwrap() error { return e.err }

// tracked wraps a source job: it marks the cycle running and records how it ended.
func tracked(source, instance string, job sched.Job) sched.Job {
	running := fmt.Sprintf(`sanset_source_cycle_started_timestamp{source=%q,instance=%q}`, source, instance)
	return func(ctx context.Context, now time.Time) error {
		metrics.Gauge(running, float64(time.Now().Unix()))
		err := job(ctx, now)
		if errors.Is(ctx.Err(), context.Canceled) {
			// Stopped (source removed or changed, leadership lost): its
			// metrics were just dropped and must not come back.
			return err
		}
		metrics.Gauge(running, 0)
		setOutcome(source, instance, err, time.Now())
		return err
	}
}

// breakerState exports when a source's breaker lets calls out again (0: closed).
func breakerState(source, instance string) func(until time.Time, fails int) {
	name := fmt.Sprintf(`sanset_source_breaker_open_until_timestamp{source=%q,instance=%q}`, source, instance)
	return func(until time.Time, _ int) {
		v := 0.0
		if !until.IsZero() {
			v = float64(until.Unix())
		}
		metrics.Gauge(name, v)
	}
}

var (
	queryRe = regexp.MustCompile(`\?[^\s"']*`)
	spaceRe = regexp.MustCompile(`\s+`)
	// secretRe hides what looks like a credential in an error text.
	secretRe = regexp.MustCompile(`(?i)(\b(?:password|passwd|token|secret|apikey|api_key)["']?\s*[:=]\s*["']?|\b(?:bearer|basic)\s+)[^\s,;&"']+`)
)

// errDetail is the error text, short, without query strings or anything
// that looks like a credential.
func errDetail(err error) string {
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
		se   *httpx.StatusError
		dns  *net.DNSError
		uae  x509.UnknownAuthorityError
		hne  x509.HostnameError
		cie  x509.CertificateInvalidError
		rhe  tls.RecordHeaderError
		ce   *configErr
		verr *tls.CertificateVerificationError
	)
	msg := err.Error()
	low := strings.ToLower(msg)
	prefix := ""
	if sched.IsPartial(err) {
		prefix = "partly failed: "
	}
	switch {
	case errors.As(err, &ce):
		return "cannot start: " + errDetail(ce.err) + " (check the source's settings, password or token file and CA file)"
	case errors.Is(err, httpx.ErrNotReadOnly):
		return prefix + "a write was refused (SANset is read-only)"
	case errors.As(err, &se):
		return prefix + statusLine(se)
	case errors.As(err, &dns):
		return prefix + "DNS cannot find " + dns.Name + " (check the source URL and the cluster's DNS)"
	case errors.As(err, &hne):
		return prefix + "TLS certificate is not for this host name (" + errDetail(hne) + ")"
	case errors.As(err, &uae), strings.Contains(low, "certificate signed by unknown authority"):
		return prefix + "TLS certificate is not trusted (add its CA in the source's CA file)"
	case errors.As(err, &cie), strings.Contains(low, "certificate has expired"), strings.Contains(low, "not yet valid"):
		if strings.Contains(low, "expired") || cie.Reason == x509.Expired {
			return prefix + "TLS certificate has expired or is not valid yet (check the source's certificate and the clocks)"
		}
		return prefix + "TLS certificate is not valid (" + errDetail(err) + ")"
	case errors.As(err, &verr):
		return prefix + "TLS certificate is not trusted (" + errDetail(verr) + ")"
	case errors.As(err, &rhe), strings.Contains(low, "server gave http response to https client"), strings.Contains(low, "first record does not look like a tls handshake"):
		return prefix + "the source does not speak TLS on this port (http:// vs https:// or wrong port)"
	case strings.Contains(low, "tls: handshake failure"), strings.Contains(low, "remote error: tls"), strings.Contains(low, "tls handshake"):
		return prefix + "TLS handshake failed (" + errDetail(err) + ")"
	case strings.Contains(low, "connection refused"):
		return prefix + "connection refused (the service is down or the port is wrong)"
	case strings.Contains(low, "no route to host"), strings.Contains(low, "network is unreachable"):
		return prefix + "no route to the source (network or firewall)"
	case strings.Contains(low, "connection reset"), strings.Contains(low, "broken pipe"):
		return prefix + "connection reset by the source or a firewall"
	case errors.Is(err, httpx.ErrStalled):
		return prefix + "the answer stopped arriving midway (the source stalled)"
	case errors.Is(err, io.ErrUnexpectedEOF), strings.Contains(low, "unexpected eof"):
		return prefix + "the answer was cut off midway (connection closed early)"
	case strings.Contains(low, "invalid character '<'"), strings.Contains(low, "html"):
		return prefix + "the source answered an HTML page instead of data (a login, proxy or error page)"
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(low, "deadline exceeded"), strings.Contains(low, "timeout"):
		return prefix + "timed out (the source is slow or does not answer; the cycle may use 60% of its interval)"
	case strings.Contains(low, "eof"):
		return prefix + "the source closed the connection without an answer"
	}
	return prefix + strings.TrimPrefix(errDetail(err), "partial: ")
}

func statusLine(se *httpx.StatusError) string {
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

// pruneOutcomes drops the error series of sources not in keep (instance
// names): a source removed from the config, also one that never started,
// and every source when this replica stops leading.
func pruneOutcomes(keep map[string]bool) {
	outMu.Lock()
	defer outMu.Unlock()
	for k, name := range outNames {
		if _, inst, _ := strings.Cut(k, "/"); !keep[inst] {
			metrics.Self.UnregisterMetric(name)
			delete(outNames, k)
		}
	}
}
