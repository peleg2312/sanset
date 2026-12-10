package aria

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A wrong (or expired) password is sent once per hold, not on every cycle,
// retry and live read: an AD account with a lockout policy would be locked
// within minutes. A rotated password is sent at once.
func TestWrongPasswordNotResent(t *testing.T) {
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathAcquire {
			http.Error(w, "no", http.StatusTeapot)
			return
		}
		logins.Add(1)
		var b strings.Builder
		buf := make([]byte, 512)
		n, _ := r.Body.Read(buf)
		b.Write(buf[:n])
		if !strings.Contains(b.String(), `"password":"right"`) {
			http.Error(w, `{"message":"Invalid credentials"}`, http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"token":"t1","validity":1}`))
	}))
	defer srv.Close()
	t.Setenv("SANSET_TEST_ARIA_PW", "wrong")
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 { // five cycles
		err := c.Login(context.Background())
		if err == nil || !strings.Contains(err.Error(), "401") {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if i > 0 && !strings.Contains(err.Error(), "stopped signing in") && !strings.Contains(err.Error(), "sign-in not tried") {
			t.Fatalf("cycle %d: want a held login, got %v", i, err)
		}
	}
	if n := logins.Load(); n != 1 {
		t.Fatalf("%d login attempts with the same wrong password, want 1", n)
	}
	t.Setenv("SANSET_TEST_ARIA_PW", "right") // the Secret was fixed
	if err := c.Login(context.Background()); err != nil {
		t.Fatalf("new password not sent: %v", err)
	}
}
