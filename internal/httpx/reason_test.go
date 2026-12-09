package httpx

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
)

// Every failure a person sees gets one plain line that names its kind.
func TestReason(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{&StatusError{Path: "/api/v1/persistentvolumes", Code: 401, Body: `{"message":"Unauthorized"}`}, "sign-in refused (HTTP 401"},
		{&StatusError{Path: "/api/v1/pods", Code: 403, Body: `{"kind":"Status","message":"pods is forbidden: User \"x\" cannot list"}`}, "pods is forbidden: User 'x' cannot list"},
		{&StatusError{Path: "/api/v1/pods", Code: 403, Body: `{"kind":"Status","message":"pods is forbidden: User \"x\" cannot li`}, "pods is forbidden: User 'x' cannot li"},
		{fmt.Errorf("list: %w", &retryAfter{StatusError: &StatusError{Path: "/p", Code: 429}}), "source busy (HTTP 429"},
		{&StatusError{Path: "/p", Code: 503, Body: "<html>down</html>"}, "source error (HTTP 503 on /p)"},
		{fmt.Errorf("get: %w", x509.UnknownAuthorityError{}), "certificate not trusted"},
		{x509.CertificateInvalidError{Reason: x509.Expired, Detail: "expired 2026-01-01"}, "certificate expired"},
		{&net.DNSError{Name: "api.ocp1.local", Err: "no such host"}, "host not found (DNS: api.ocp1.local)"},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "connection refused"},
		{fmt.Errorf("x: %w", context.DeadlineExceeded), "timed out"},
		{fmt.Errorf("get: %w", io.EOF), "closed the connection"},
		{errors.New("something " + strings.Repeat("long ", 100)), "something long"},
	} {
		if got := Reason(tc.err); !strings.Contains(got, tc.want) || (tc.want == "" && got != "") || len(got) > 400 {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}

// A real TLS handshake with an unknown CA reads as "not trusted".
func TestReasonTLS(t *testing.T) {
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL})
	err := c.GetJSON(context.Background(), "/", nil)
	if got := Reason(err); !strings.Contains(got, "not trusted") {
		t.Errorf("%v: %q", err, got)
	}
}
