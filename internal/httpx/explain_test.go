package httpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A certificate the client does not trust is not asked again.
func TestUntrustedNotRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, Retries: 3})
	if err != nil {
		t.Fatal(err)
	}
	err = c.GetJSON(context.Background(), "/x", nil)
	if err == nil || !untrusted(err) {
		t.Fatalf("want an untrusted certificate error, got %v", err)
	}
	if n := c.Stats().Calls; n != 1 {
		t.Errorf("%d calls, want 1", n)
	}
	if got := Explain(err); got != "TLS certificate is not trusted (add its CA in the source's CA file)" {
		t.Errorf("Explain: %q", got)
	}
}
