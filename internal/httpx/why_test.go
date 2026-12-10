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

// Every failure a person sees gets one plain line that names its kind
// (cases the OpenShift hunt added: Kubernetes Status messages, also cut short).
func TestWhyCases(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{&StatusError{Path: "/api/v1/persistentvolumes", Code: 401, Body: `{"message":"Unauthorized"}`}, "refused the user name or password (HTTP 401)"},
		{&StatusError{Path: "/api/v1/pods", Code: 403, Body: `{"kind":"Status","message":"pods is forbidden: User \"x\" cannot list"}`}, `pods is forbidden: User "x" cannot list`},
		{&StatusError{Path: "/api/v1/pods", Code: 403, Body: `{"kind":"Status","message":"pods is forbidden: User \"x\" cannot li`}, "pods is forbidden: User 'x' cannot li"},
		{fmt.Errorf("list: %w", &retryAfter{StatusError: &StatusError{Path: "/p", Code: 429}}), "busy (HTTP 429/503)"},
		{&StatusError{Path: "/p", Code: 503, Body: "<html>down</html>"}, "busy (HTTP 429/503)"},
		{fmt.Errorf("get: %w", x509.UnknownAuthorityError{}), "not signed by a CA SANset trusts"},
		{x509.CertificateInvalidError{Reason: x509.Expired, Detail: "expired 2026-01-01"}, "certificate has expired"},
		{&net.DNSError{Name: "api.ocp1.local", Err: "no such host"}, "does not resolve (DNS): check the name or use the IP address (api.ocp1.local)"},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "connection refused"},
		{fmt.Errorf("x: %w", context.DeadlineExceeded), "ran out of time"},
		{fmt.Errorf("get: %w", io.EOF), "closed the connection"},
		{errors.New("something " + strings.Repeat("long ", 100)), "something long"},
		{&StatusError{Path: "/api/v1/persistentvolumes", Code: 410}, "HTTP 410"},
	} {
		if got := Why(tc.err); !strings.Contains(got, tc.want) || (tc.want == "" && got != "") || len(got) > 400 {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}

// A real TLS handshake with an unknown CA says so.
func TestWhyTLS(t *testing.T) {
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL})
	err := c.GetJSON(context.Background(), "/", nil)
	if got := Why(err); !strings.Contains(got, "not signed by a CA SANset trusts") {
		t.Errorf("%v: %q", err, got)
	}
}
