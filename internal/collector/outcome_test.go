package collector

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

func TestExplain(t *testing.T) {
	urlErr := func(err error) error {
		return &url.Error{Op: "Get", URL: "https://aria.corp:443/suite-api/api/resources?token=abc", Err: err}
	}
	var syn json.SyntaxError
	_ = json.Unmarshal([]byte("<html>"), &syn)
	html := fmt.Errorf("GET /api/vm: decode: %w", json.Unmarshal([]byte("<html><title>Login</title>"), new(any)))
	tests := []struct {
		err  error
		want string
	}{
		{urlErr(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}), "connection refused"},
		{urlErr(&net.DNSError{Name: "aria.corp", Err: "no such host"}), "does not resolve (DNS): check the name or use the IP address (aria.corp)"},
		{urlErr(x509.UnknownAuthorityError{}), "not signed by a CA SANset trusts"},
		{urlErr(x509.HostnameError{Certificate: &x509.Certificate{}, Host: "aria"}), "for another name"},
		{urlErr(x509.CertificateInvalidError{Reason: x509.Expired}), "expired"},
		{urlErr(errors.New("remote error: tls: handshake failure")), "TLS handshake failed"},
		{urlErr(errors.New("http: server gave HTTP response to HTTPS client")), "plain HTTP, not HTTPS"},
		{&httpx.StatusError{Method: "GET", Path: "/x", Code: 401}, "refused the user name or password (HTTP 401)"},
		{fmt.Errorf("stats: %w", &httpx.StatusError{Method: "GET", Path: "/api/pods", Code: 403}), "no permission for this (HTTP 403)"},
		{&httpx.StatusError{Method: "GET", Path: "/x", Code: 429}, "busy (HTTP 429/503)"},
		{&httpx.StatusError{Method: "GET", Path: "/x", Code: 503}, "busy (HTTP 429/503)"},
		{sched.Partial(&httpx.StatusError{Method: "GET", Path: "/x", Code: 503}), "partly failed: the source says it is busy"},
		{fmt.Errorf("GET /x: decode: %w", io.ErrUnexpectedEOF), "cut off midway"},
		{fmt.Errorf("GET /x: %w after 1m without data (%w)", httpx.ErrStalled, io.ErrUnexpectedEOF), "stopped sending data"},
		{html, "answered a web page"},
		{fmt.Errorf("vm: %w", context.DeadlineExceeded), "ran out of time"},
		{urlErr(errors.New("read: connection reset by peer")), "connection reset"},
		{&configErr{errors.New("open /secrets/aria/password: no such file or directory")}, "cannot start: open /secrets/aria/password"},
		{errors.New("something odd"), "something odd"},
	}
	for _, tc := range tests {
		if got := Explain(tc.err); !strings.Contains(got, tc.want) {
			t.Errorf("Explain(%v) = %q, want it to contain %q", tc.err, got, tc.want)
		}
	}
}

func TestErrDetailHidesSecrets(t *testing.T) {
	d := errDetail(errors.New(`Get "https://h/api?token=abc123": refused; password=hunter2 Authorization: Bearer xyz`))
	for _, bad := range []string{"abc123", "hunter2", "xyz"} {
		if strings.Contains(d, bad) {
			t.Errorf("detail %q shows %q", d, bad)
		}
	}
}

func outcomeSeries(t *testing.T, inst string) []string {
	t.Helper()
	var out []string
	for _, n := range metrics.Self.ListMetricNames() {
		if strings.HasPrefix(n, "sanset_source_last_error_timestamp") && strings.Contains(n, `instance="`+inst+`"`) {
			out = append(out, n)
		}
	}
	return out
}

// One series per source: a new error replaces the old one, success clears it,
// a removed source's goes too.
func TestOutcomeSeries(t *testing.T) {
	now := time.Now()
	job := func(err error) sched.Job { return func(context.Context, time.Time) error { return err } }
	tr := func(err error) error { return tracked("aria", "oc-a", job(err))(context.Background(), now) }
	tr(&httpx.StatusError{Method: "GET", Path: "/x", Code: 401})
	tr(errors.New("dial tcp: connection refused"))
	s := outcomeSeries(t, "oc-a")
	if len(s) != 1 || !strings.Contains(s[0], "connection refused") || !strings.Contains(s[0], `kind="failed"`) {
		t.Fatalf("want the newest error only, got %v", s)
	}
	tr(sched.Partial(errors.New("one batch failed")))
	if s := outcomeSeries(t, "oc-a"); len(s) != 1 || !strings.Contains(s[0], `kind="partial"`) {
		t.Fatalf("partial: %v", s)
	}
	tr(nil)
	if s := outcomeSeries(t, "oc-a"); len(s) != 0 {
		t.Fatalf("success should clear: %v", s)
	}
	setOutcome("aria", "oc-b", &configErr{errors.New("no password file")}, now)
	if s := outcomeSeries(t, "oc-b"); len(s) != 1 || !strings.Contains(s[0], `kind="config"`) {
		t.Fatalf("config: %v", s)
	}
	pruneOutcomes(map[string]bool{"oc-a": true})
	if s := outcomeSeries(t, "oc-b"); len(s) != 0 {
		t.Fatalf("removed source kept its error: %v", s)
	}
	// A cancelled cycle (source removed mid-cycle) records nothing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tracked("aria", "oc-c", job(context.Canceled))(ctx, now)
	if s := outcomeSeries(t, "oc-c"); len(s) != 0 {
		t.Fatalf("cancelled cycle recorded: %v", s)
	}
}

func TestFailedProgress(t *testing.T) {
	if p := failedProgress(1, errors.New("401")); p != 0 {
		t.Errorf("failed read: progress %v", p)
	}
	if p := failedProgress(1, sched.Partial(errors.New("x"))); p != 1 {
		t.Errorf("partial: progress %v", p)
	}
	if err := breakerErr(errors.New("dial: connection refused"), failedProgress(1, errors.New("dial: connection refused"))); sched.IsPartial(err) {
		t.Error("a refused OpenShift read must count against the breaker")
	}
}
