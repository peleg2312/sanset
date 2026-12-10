package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A source that answers 503 with a long Retry-After: the call waits for it
// and the deadline ends the wait. The error must still say what the source
// answered ("HTTP 503"), not only "context deadline exceeded".
func TestDeadlineKeepsLastAnswer(t *testing.T) {
	tests := []struct {
		name  string
		code  int
		retry string
		want  string
	}{
		{"503 busy", 503, "120", "HTTP 503"},
		{"429 slow down", 429, "120", "HTTP 429"},
		{"500 no header", 500, "", "HTTP 500"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.retry != "" {
					w.Header().Set("Retry-After", tc.retry)
				}
				w.WriteHeader(tc.code)
				w.Write([]byte("busy now"))
			}))
			defer srv.Close()
			// Many retries: with full-jitter backoff, 3 retries could all end
			// before the 600 ms deadline on a busy machine (flaky "HTTP 500"
			// without the deadline); 50 cannot.
			c, err := New(Options{BaseURL: srv.URL, Retries: 50})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
			defer cancel()
			err = c.GetJSON(ctx, "/x", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to name %q", err, tc.want)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want it to still be a deadline error", err)
			}
		})
	}
}
