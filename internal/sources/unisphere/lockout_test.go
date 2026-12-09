package unisphere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Unisphere takes the password on every call (basic auth). When it is
// refused mid-life (AD password expired, Secret not yet rotated), a cycle
// used to send it on every one of its ~35 calls, every 5 minutes: an AD
// account with a lockout policy was locked at once. Now at most two per
// pause (the call and one credential check); the rotated password is sent at once. A 403 for one array (no
// role on it, Dell KB 000051996) is not a credentials refusal.
func TestRefusedPasswordNotResentEveryCall(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	var refused atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, p, _ := r.BasicAuth(); p != "pw" {
			refused.Add(1)
		}
		r2 := r.Clone(r.Context())
		r2.RequestURI = ""
		r2.URL.Scheme, r2.URL.Host = "http", inner.Listener.Addr().String()
		resp, err := http.DefaultTransport.RoundTrip(r2)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		buf := make([]byte, 32<<10)
		for {
			n, err := resp.Body.Read(buf)
			w.Write(buf[:n])
			if err != nil {
				break
			}
		}
	}))
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	now := time.UnixMilli(1765087560000)
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatalf("first cycle: %v", err)
	}
	t.Setenv("SANSET_TEST_U4P_PW", "expired")
	for i := range 3 {
		col.Cycle(context.Background(), now.Add(time.Duration(i+1)*5*time.Minute))
	}
	// The refused call and one credential check (httpx AuthProbe on the
	// version call); then sign-ins pause for httpx.AuthPause.
	if n := refused.Load(); n > 2 {
		t.Fatalf("the refused password was sent %d times in 3 cycles, want at most 2", n)
	}
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	if _, err := col.Cycle(context.Background(), now.Add(20*time.Minute)); err != nil {
		t.Fatalf("after the rotation: %v", err)
	}
}
