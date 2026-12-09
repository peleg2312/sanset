package httpx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx/faulttest"
	"github.com/peleg2312/sanset/internal/sched"
)

// Every failure a source can give on site reaches Diagnose as the right
// class, with the host, a plain sentence and a hint (docs/diagnostics.md).
func TestDiagnoseEveryFailureClass(t *testing.T) {
	for _, tc := range faulttest.Cases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			c, err := New(Options{BaseURL: tc.URL, CAFile: tc.CAFile, TLSServerName: tc.ServerName, Transport: tc.Transport,
				Budget: sched.NewBudget(1, 0), Retries: 0})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if tc.Slow {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
			}
			defer cancel()
			var v map[string]any
			err = c.GetJSON(ctx, "/api/v1/things?x=1", &v)
			if err == nil {
				t.Fatal("no error")
			}
			// Wrapped the way sources and the collector wrap errors.
			d := Diagnose(fmt.Errorf("array 000197900123: %w", sched.Partial(err)))
			if d.Class != tc.Class {
				t.Fatalf("class %q, want %q (err: %v)", d.Class, tc.Class, err)
			}
			if d.What == "" || d.Hint == "" {
				t.Fatalf("no text for %q", d.Class)
			}
			if d.Host == "" || strings.Contains(d.Host, "/") {
				t.Fatalf("host %q from %v", d.Host, err)
			}
			if strings.Contains(err.Error(), "<form>") || strings.Contains(err.Error(), "<body>") {
				t.Fatalf("raw HTML in the error: %v", err)
			}
		})
	}
}

// The dark site has proxy variables set for other tools: sources are never
// reached through them (Transport.Proxy nil, https://pkg.go.dev/net/http#ProxyFromEnvironment).
func TestProxyEnvIgnored(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer srv.Close()
	t.Setenv("HTTP_PROXY", "http://"+faulttest.ClosedPort)
	t.Setenv("HTTPS_PROXY", "http://"+faulttest.ClosedPort)
	t.Setenv("NO_PROXY", "")
	c, _ := New(Options{BaseURL: srv.URL})
	var v map[string]any
	if err := c.GetJSON(context.Background(), "/x", &v); err != nil {
		t.Fatalf("went through the proxy: %v", err)
	}
}

// A page labelled text/html whose body is JSON is still data.
func TestJSONLabelledHTMLStillDecodes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`{"a":1}`))
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL})
	var v map[string]any
	if err := c.GetJSON(context.Background(), "/x", &v); err != nil || v["a"] != 1.0 {
		t.Fatalf("%v %v", v, err)
	}
}

func TestDiagnoseOther(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{context.DeadlineExceeded, ClassTimeout},
		{fmt.Errorf("x: %w", ErrIncomplete), ClassIncomplete},
		{&StatusError{Code: 403, Body: `{"message":"account disabled"}`}, ClassLocked},
		{&StatusError{Code: 400, Body: "Client sent an HTTP request to an HTTPS server."}, ClassHTTPToTLS},
		{&StatusError{Code: 502}, ClassServerError},
		{errors.New("something"), ClassOther},
	} {
		if got := Diagnose(tc.err).Class; got != tc.want {
			t.Errorf("%v: %q want %q", tc.err, got, tc.want)
		}
	}
}
