package ocp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

func TestParseGrant(t *testing.T) {
	for _, tc := range []struct {
		name, loc string
		tok       string
		ttl       time.Duration
		bad       bool
	}{
		{"normal", "https://o.x/oauth/token/implicit#access_token=sha256~abc&expires_in=86400&token_type=Bearer", "sha256~abc", 24 * time.Hour, false},
		{"short", "https://o.x/cb#access_token=t&expires_in=60", "t", time.Minute, false},
		{"no expiry: 24 h", "https://o.x/cb#access_token=t", "t", 24 * time.Hour, false},
		{"zero expiry: 24 h", "https://o.x/cb#access_token=t&expires_in=0", "t", 24 * time.Hour, false},
		{"no fragment", "https://o.x/login", "", 0, true},
		{"error in fragment", "https://o.x/cb#error=access_denied&error_description=nope", "", 0, true},
		{"empty", "", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tok, ttl, err := parseGrant(tc.loc)
			if (err != nil) != tc.bad || tok != tc.tok || ttl != tc.ttl {
				t.Errorf("got %q %v %v", tok, ttl, err)
			}
		})
	}
}

// fakeCluster is an API server with an OAuth server: tokens issued as "t1", "t2"...
type fakeCluster struct {
	issued, refused, wellKnown, apiCalls atomic.Int64
	expires                              int          // expires_in answered
	user, pass                           string       // accepted
	valid                                atomic.Int64 // the newest token number the API accepts
	denyAll                              atomic.Bool  // the API refuses every token
	srv                                  *httptest.Server
}

func newFake(t *testing.T) *fakeCluster {
	f := &fakeCluster{expires: 3600, user: "u", pass: "p"}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		f.wellKnown.Add(1)
		w.Write([]byte(`{"issuer":"` + f.srv.URL + `","authorization_endpoint":"` + f.srv.URL + `/oauth/authorize"}`))
	})
	mux.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != f.user || p != f.pass || r.Header.Get("X-CSRF-Token") == "" || r.URL.Query().Get("client_id") != "openshift-challenging-client" || r.URL.Query().Get("response_type") != "token" {
			f.refused.Add(1)
			http.Error(w, "Unauthorized", 401)
			return
		}
		n := f.issued.Add(1)
		f.valid.Store(n)
		w.Header().Set("Location", f.srv.URL+"/cb#access_token=t"+itoa(n)+"&expires_in="+itoa(int64(f.expires)))
		w.WriteHeader(302)
	})
	mux.HandleFunc("/version", func(w http.ResponseWriter, r *http.Request) {
		f.apiCalls.Add(1)
		if f.denyAll.Load() || r.Header.Get("Authorization") != "Bearer t"+itoa(f.valid.Load()) {
			http.Error(w, `{"message":"Unauthorized"}`, 401)
			return
		}
		w.Write([]byte(`{"gitVersion":"v1"}`))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func (f *fakeCluster) client(t *testing.T, pw string) *Client {
	t.Setenv("OCP_PW", pw)
	c, err := New(config.Source{Name: "ocp", Type: config.TypeOCP, URL: f.srv.URL, Username: "u", PasswordEnv: "OCP_PW",
		Budget: config.Budget{MaxSessions: 1, MaxCallsPerSecond: 1000, Retries: new(int)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func version(c *Client) error {
	var v struct{}
	return c.http.GetJSON(context.Background(), "/version", &v)
}

func TestOAuthSignIn(t *testing.T) {
	f := newFake(t)
	c := f.client(t, "p")
	clock := time.Now()
	c.oauth.now = func() time.Time { return clock }
	for _, step := range []struct {
		name      string
		advance   time.Duration
		invalid   bool // the API forgets the token (restart, revoked)
		wantSigns int64
	}{
		{"first call signs in", 0, false, 1},
		{"token reused", 10 * time.Minute, false, 1},
		{"renewed at 80% of 1 h", 40 * time.Minute, false, 2}, // 50 min since sign-in
		{"one 401 signs in once more", time.Minute, true, 3},
	} {
		clock = clock.Add(step.advance)
		if step.invalid {
			f.valid.Store(-1)
			clock = clock.Add(time.Minute) // past the 30 s between sign-ins
		}
		if err := version(c); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := f.issued.Load(); got != step.wantSigns {
			t.Errorf("%s: %d sign-ins, want %d", step.name, got, step.wantSigns)
		}
	}
	if f.wellKnown.Load() != 1 {
		t.Errorf("discovery read %d times, want once", f.wellKnown.Load())
	}
}

func TestOAuthNoReloginLoop(t *testing.T) {
	f := newFake(t)
	c := f.client(t, "p")
	clock := time.Now()
	c.oauth.now = func() time.Time { return clock }
	f.denyAll.Store(true) // the API refuses every token
	for i := 0; i < 5; i++ {
		if err := version(c); err == nil {
			t.Fatal("want the API's 401")
		}
	}
	if n := f.issued.Load(); n != 1 {
		t.Errorf("%d sign-ins within 30 s, want 1", n)
	}
	clock = clock.Add(time.Minute)
	_ = version(c)
	if n := f.issued.Load(); n != 2 {
		t.Errorf("%d sign-ins a minute later, want 2", n)
	}
}

func TestOAuthRefusedOncePer30Min(t *testing.T) {
	f := newFake(t)
	c := f.client(t, "wrong")
	start := time.Now()
	clock := start
	c.oauth.now = func() time.Time { return clock }
	err := version(c)
	if k, _, _ := httpx.Explain(err); k != httpx.KindAuth {
		t.Fatalf("first: kind %q (%v)", k, err)
	}
	for _, d := range []time.Duration{time.Minute, 10 * time.Minute, 29 * time.Minute} {
		clock = start.Add(d)
		err = version(c)
		if k, _, _ := httpx.Explain(err); k != httpx.KindAuthPaused {
			t.Errorf("+%s: kind %q (%v), want paused", d, k, err)
		}
	}
	if f.refused.Load() != 1 {
		t.Fatalf("OAuth saw %d wrong sign-ins, want 1", f.refused.Load())
	}
	// The pause ends after 30 minutes: one more try with the same password.
	clock = start.Add(31 * time.Minute)
	_ = version(c)
	if f.refused.Load() != 2 {
		t.Errorf("after the pause: %d refused, want 2", f.refused.Load())
	}
	f.pass = "wrong" // fixed on the cluster side; tried again after the next pause
	clock = start.Add(62 * time.Minute)
	if err := version(c); err != nil {
		t.Errorf("accepted password still failing: %v", err)
	}
}

func TestOAuthPasswordRotatedIsTriedAtOnce(t *testing.T) {
	f := newFake(t)
	c := f.client(t, "wrong")
	_ = version(c)
	t.Setenv("OCP_PW", "p")
	if err := version(c); err != nil {
		t.Errorf("rotated password not tried: %v", err)
	}
	if f.refused.Load() != 1 {
		t.Errorf("%d refused, want 1", f.refused.Load())
	}
}

func TestOAuthURLOverrideSkipsDiscovery(t *testing.T) {
	f := newFake(t)
	t.Setenv("OCP_PW", "p")
	c, err := New(config.Source{Name: "ocp", Type: config.TypeOCP, URL: f.srv.URL, Username: "u", PasswordEnv: "OCP_PW",
		OCP:    config.OCPOptions{OAuthURL: f.srv.URL + "/oauth/authorize"},
		Budget: config.Budget{MaxSessions: 1, MaxCallsPerSecond: 1000}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := version(c); err != nil || f.wellKnown.Load() != 0 {
		t.Errorf("err %v, discovery calls %d", err, f.wellKnown.Load())
	}
}
