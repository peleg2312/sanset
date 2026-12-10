package powerflex

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/peleg2312/sanset/internal/httpx"
)

// A wrong password: every statistics batch logged in again, 4.x then 3.x,
// two failed sign-ins each, so one cycle could lock the account. Now the
// refused credentials are not sent again (httpx.AuthPause) and the error
// says why in plain words.
func TestWrongPasswordFewSignIns(t *testing.T) {
	var fails atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathLogin4, pathLogin3:
			fails.Add(1)
			http.Error(w, `{"message":"Unauthorized","httpStatusCode":401,"errorCode":0}`, http.StatusUnauthorized)
		default:
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	for i := 0; i < 20; i++ { // 20 batches of a cycle
		c.QueryStats(context.Background(), []string{"v1"}, nil)
	}
	if n := fails.Load(); n > 2 {
		t.Fatalf("%d failed sign-ins, want at most 2", n)
	}
	_, err := c.QueryStats(context.Background(), []string{"v1"}, nil)
	if k, _, _ := httpx.Explain(err); k != httpx.KindAuthPaused {
		t.Fatalf("kind %q: %v", k, err)
	}
}

// A 4.x-style sign-in works but the bearer is refused on /api/ (it is the
// Manager's token): fall back to /api/login once and read.
func TestBearerRefusedOnAPIFallsBackToAPILogin(t *testing.T) {
	var logins3 atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathLogin4:
			w.Write([]byte(`{"access_token":"mgr-token"}`))
		case pathLogin3:
			logins3.Add(1)
			w.Write([]byte(`"api-token"`))
		default:
			if _, pw, ok := r.BasicAuth(); ok && pw == "api-token" {
				w.Write([]byte(`{"Volume":{"v1":{}}}`))
				return
			}
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	for i := 0; i < 3; i++ {
		if _, err := c.QueryStats(context.Background(), []string{"v1"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := logins3.Load(); n != 1 {
		t.Fatalf("%d /api/login calls, want 1", n)
	}
}
