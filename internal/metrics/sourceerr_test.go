package metrics

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestErrorReason(t *testing.T) {
	for _, tc := range []struct{ err, want string }{
		{`Post "https://mds-a01:8443/ins": tls: failed to verify certificate: x509: certificate signed by unknown authority`, "TLS certificate not trusted (check ca_file): Post"},
		{`Post "https://mds-a01:8443/ins": net/http: timeout awaiting response headers`, "no answer in time (slow source): "},
		{`Post "https://mds-a01:8443/ins": dial tcp 10.0.0.1:8443: connect: connection refused`, "connection refused (service off or wrong port): "},
		{"POST /ins: HTTP 401: <html>\n\n401 Authorization Required</html>", "sign-in refused (user or password): POST /ins: HTTP 401: <html> 401"},
		{"partial: mds: asked 10 commands, got 8 outputs: output count mismatch", "switch answered fewer outputs than asked: mds: asked"},
		{"ucs: something odd", "ucs: something odd"},
		{`partial: mds: "show zoneset active": 400 Input CLI command error % Permission denied`, `the source refused a command (account role): mds: "show zoneset active"`},
	} {
		got := ErrorReason(errors.New(tc.err))
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("ErrorReason(%q) = %q, want prefix %q", tc.err, got, tc.want)
		}
		if len(got) > reasonMax {
			t.Errorf("too long: %d", len(got))
		}
	}
	long := ErrorReason(errors.New(strings.Repeat("é", 400)))
	if len(long) > reasonMax || !strings.HasSuffix(long, "...") || !strings.HasPrefix(long, "é") {
		t.Errorf("long reason cut badly: %q", long)
	}
}

func TestSourceErrorSeries(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	has := func(sub string) (string, bool) {
		for _, n := range Self.ListMetricNames() {
			if strings.HasPrefix(n, "sanset_source_error_info") && strings.Contains(n, `instance="t-sw1"`) && strings.Contains(n, sub) {
				return n, true
			}
		}
		return "", false
	}
	SourceError("mds", "t-sw1", errors.New("connection refused"), at)
	n, ok := has("connection refused")
	if !ok || Self.GetOrCreateGauge(n, nil).Get() != float64(at.Unix()) {
		t.Fatalf("first error not published: %q", n)
	}
	SourceError("mds", "t-sw1", errors.New("HTTP 401"), at.Add(time.Minute))
	if _, ok := has("connection refused"); ok {
		t.Error("old reason still on /metrics")
	}
	SourceError("mds", "t-sw1", nil, at.Add(2*time.Minute))
	n, _ = has("HTTP 401")
	if Self.GetOrCreateGauge(n, nil).Get() != 0 {
		t.Error("a good cycle must set the reason to 0")
	}
	ForgetInstance("t-sw1")
	if _, ok := has(""); ok {
		t.Error("ForgetInstance left the error series")
	}
}
