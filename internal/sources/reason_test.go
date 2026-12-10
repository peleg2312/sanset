package sources

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"testing"

	"github.com/peleg2312/sanset/internal/httpx"
)

func TestExplain(t *testing.T) {
	var syn error
	var v any
	if err := json.Unmarshal([]byte("<html>login</html>"), &v); err != nil {
		syn = fmt.Errorf("GET /x: decode: %w", err)
	}
	tests := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{&net.DNSError{Err: "no such host", Name: "aria01"}, "does not resolve"},
		{fmt.Errorf("dial: %w", syscall.ECONNREFUSED), "connection refused"},
		{fmt.Errorf("x: %w", x509.UnknownAuthorityError{}), "ca_file"},
		{fmt.Errorf("x: %w", x509.HostnameError{Certificate: &x509.Certificate{}, Host: "1.2.3.4"}), "tls_server_name"},
		{fmt.Errorf("x: %w", x509.CertificateInvalidError{Reason: x509.Expired}), "expired"},
		{&httpx.StatusError{Code: 401}, "user name or password"},
		{&httpx.StatusError{Code: 403}, "role"},
		{&httpx.StatusError{Code: 503}, "busy"},
		{&httpx.StatusError{Code: 502}, "proxy"},
		{syn, "web page"},
		{fmt.Errorf("x: %w", context.DeadlineExceeded), "ran out of time"},
		{&LoginHeldError{User: "svc"}, "lockout"},
		{errors.New("something else"), "something else"},
	}
	for _, tc := range tests {
		got := Explain(tc.err)
		if !strings.Contains(got, tc.want) || (tc.err == nil) != (got == "") {
			t.Errorf("Explain(%v) = %q, want %q in it", tc.err, got, tc.want)
		}
	}
	if long := Explain(errors.New(strings.Repeat("x", 1000))); len(long) > 320 {
		t.Errorf("reason %d bytes: must stay readable", len(long))
	}
}
