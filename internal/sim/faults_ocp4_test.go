package sim

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sources/ocp"
)

func ocpUserCollector(t *testing.T, e *Estate) *ocp.Collector {
	t.Helper()
	t.Setenv("SIM_PW", "secret")
	srv := httptest.NewServer(e.OpenShift(0))
	t.Cleanup(srv.Close)
	c, err := ocp.New(config.Source{Name: "ocp-1", Type: config.TypeOCP, URL: srv.URL, Username: "svc-sanset", PasswordEnv: "SIM_PW",
		Budget: config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ocp.NewCollector(c, t.TempDir())
}

// Sign-in with a user name and password through the fake's OAuth server.
func TestOCPOAuthFaults(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	t.Run("plain", func(t *testing.T) {
		before := OAuthIssued.Load()
		col := ocpUserCollector(t, New(ocpScale(), 1))
		if _, err := col.Cycle(ctx, now); err != nil {
			t.Fatal(err)
		}
		if n := OAuthIssued.Load() - before; n != 1 {
			t.Errorf("%d sign-ins for one inventory, want 1", n)
		}
	})
	t.Run(FaultOCPOAuthExpiry, func(t *testing.T) {
		e := New(ocpScale(), 1)
		if err := e.SetFaults(FaultOCPOAuthExpiry); err != nil {
			t.Fatal(err)
		}
		before := OAuthIssued.Load()
		col := ocpUserCollector(t, e)
		if _, err := col.Cycle(ctx, now); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3500 * time.Millisecond) // past the token's 3 s
		if _, err := col.Cycle(ctx, now.Add(2*time.Hour)); err != nil {
			t.Fatalf("after the token ended: %v", err)
		}
		if n := OAuthIssued.Load() - before; n < 2 {
			t.Errorf("%d sign-ins, want a new one after expiry", n)
		}
	})
	t.Run(FaultOCPOAuthBadPassword, func(t *testing.T) {
		e := New(ocpScale(), 1)
		if err := e.SetFaults(FaultOCPOAuthBadPassword); err != nil {
			t.Fatal(err)
		}
		before := OAuthRefused.Load()
		col := ocpUserCollector(t, e)
		_, err := col.Cycle(ctx, now)
		if k, _, _ := httpx.Explain(err); k != httpx.KindAuth {
			t.Fatalf("first refusal: kind %q (%v), want %q", k, err, httpx.KindAuth)
		}
		for i := 1; i <= 3; i++ {
			_, err = col.Cycle(ctx, now.Add(time.Duration(i)*time.Hour))
			if k, _, _ := httpx.Explain(err); k != httpx.KindAuthPaused && k != httpx.KindAuth { // "auth" inside the first seconds, then "paused"
				t.Fatalf("cycle %d: kind %q (%v)", i, k, err)
			}
		}
		if n := OAuthRefused.Load() - before; n != 1 {
			t.Errorf("the OAuth server saw %d refused sign-ins, want 1 (lockout)", n)
		}
	})
}
