package httpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A 500 the source's Final hook calls final ("Could not find the volume") is
// not retried; any other 500 still is.
func TestFinalAnswerNotRetried(t *testing.T) {
	for _, c := range []struct {
		body  string
		calls int32
	}{
		{`{"message":"Could not find the volume"}`, 1},
		{`{"message":"internal error"}`, 3},
	} {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			w.WriteHeader(500)
			w.Write([]byte(c.body))
		}))
		cl, _ := New(Options{BaseURL: srv.URL, Retries: 2, Final: func(code int, b []byte) bool {
			return strings.Contains(string(b), "Could not find")
		}})
		var v any
		if err := cl.GetJSON(context.Background(), "/x", &v); err == nil {
			t.Errorf("%s: want an error", c.body)
		}
		if got := n.Load(); got != c.calls {
			t.Errorf("%s: %d calls, want %d", c.body, got, c.calls)
		}
		srv.Close()
	}
}
