package mds

import (
	"context"
	"errors"
	"net"
	"testing"
)

type toErr struct{}

func (toErr) Error() string   { return "i/o timeout" }
func (toErr) Timeout() bool   { return true }
func (toErr) Temporary() bool { return true }

// A switch never reached (dial or TLS handshake timeout: firewall, ACL,
// NX-API in another VRF) is not a slow switch; a read timeout is.
func TestIsTimeoutDeadVsSlow(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"dial timeout", &net.OpError{Op: "dial", Net: "tcp", Err: toErr{}}, false},
		{"read timeout", &net.OpError{Op: "read", Net: "tcp", Err: toErr{}}, true},
		{"deadline", context.DeadlineExceeded, true},
		{"refused", errors.New("connection refused"), false},
	} {
		if got := isTimeout(tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
