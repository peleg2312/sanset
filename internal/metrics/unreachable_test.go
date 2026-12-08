package metrics

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A metrics database that does not answer gives one short reason a page can show, not Go's
// Post "http://…/api/v1/query_range": dial tcp …: connect: connection refused.
func TestQueryRangeNotAnswering(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + ln.Addr().String()
	ln.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(300 * time.Millisecond) }))
	defer slow.Close()
	hangup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	}))
	defer hangup.Close()
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer plain.Close()

	for name, tc := range map[string]struct {
		url     string
		timeout time.Duration
		cancel  bool
		want    string
		is      error
	}{
		"refused":       {url: closed, want: "metrics database " + strings.TrimPrefix(closed, "http://") + " is not answering (connection refused)"},
		"timed out":     {url: slow.URL, timeout: 50 * time.Millisecond, want: "is not answering (timed out)", is: context.DeadlineExceeded},
		"hung up":       {url: hangup.URL, want: "is not answering (connection closed)"},
		"https to http": {url: strings.Replace(plain.URL, "http:", "https:", 1), want: "server gave HTTP response to HTTPS client"},
		"cancelled":     {url: slow.URL, cancel: true, want: "context canceled", is: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var stop context.CancelFunc
			if tc.timeout > 0 {
				ctx, stop = context.WithTimeout(ctx, tc.timeout)
			} else {
				ctx, stop = context.WithCancel(ctx)
			}
			defer stop()
			if tc.cancel {
				time.AfterFunc(30*time.Millisecond, stop)
			}
			_, err := (&VMClient{URL: tc.url}).QueryRange(ctx, "up", time.Now().Add(-time.Hour), time.Now(), time.Minute)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			for _, bad := range []string{"query_range", "dial tcp", "Post \""} {
				if !tc.cancel && strings.Contains(err.Error(), bad) {
					t.Errorf("err %q still has %q", err, bad)
				}
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("errors.Is(%v, %v) = false", err, tc.is)
			}
		})
	}
}
