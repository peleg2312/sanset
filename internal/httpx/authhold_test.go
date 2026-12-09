package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Basic auth on every call (Unisphere): after a 401, the same password is
// not sent again until the hold ends; a new one is; a 401 to a call that
// did not carry the password (an expired session cookie) holds nothing.
func TestAuthHold(t *testing.T) {
	var calls atomic.Int32
	good := "right"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if _, pw, ok := r.BasicAuth(); !ok || pw != good {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	pw := "wrong"
	sendPw := true
	c, _ := New(Options{BaseURL: srv.URL, Retries: 3,
		Auth: func(r *http.Request) {
			if sendPw {
				r.SetBasicAuth("ro", pw)
			}
		},
		PasswordSent: func(r *http.Request) bool { return r.Header.Get("Authorization") != "" },
	})
	ctx := context.Background()
	for i := range 40 { // a cycle's worth of calls, with retries allowed
		err := c.GetJSON(ctx, "/a", nil)
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
			t.Fatalf("call %d: want a 401, got %v", i, err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d calls with the refused password, want 1", n)
	}
	var held *AuthHeldError
	if err := c.GetJSON(ctx, "/a", nil); !errors.As(err, &held) {
		t.Fatalf("want AuthHeldError, got %v", err)
	}

	// The hold ends: one more try.
	c.held.Load().until = time.Now().Add(-time.Second)
	_ = c.GetJSON(ctx, "/a", nil)
	if n := calls.Load(); n != 2 {
		t.Fatalf("after the hold: %d calls, want 2", n)
	}
	// A rotated password goes out at once and clears the hold.
	pw = "right"
	if err := c.GetJSON(ctx, "/a", nil); err != nil {
		t.Fatal(err)
	}
	if c.held.Load() != nil {
		t.Fatal("a 2xx must clear the hold")
	}
	// No password on the request (session cookie): a 401 holds nothing.
	sendPw = false
	_ = c.GetJSON(ctx, "/a", nil)
	_ = c.GetJSON(ctx, "/a", nil)
	if c.held.Load() != nil {
		t.Fatal("a 401 without the password must not hold")
	}
}
