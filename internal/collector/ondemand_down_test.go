package collector

import (
	"errors"
	"testing"

	"github.com/peleg2312/sanset/internal/httpx"
)

// After a source answers 5xx, further on-demand reads to it fail at once;
// a 4xx is about the request and does not mark the source down.
func TestOndemandFailsFastWhenSourceDown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		wantCall bool // the second read still calls the source
	}{
		{"5xx marks down", &httpx.StatusError{Code: 503}, false},
		{"network error marks down", errors.New("connection refused"), false},
		{"4xx does not", &httpx.StatusError{Code: 400}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var o ondemand
			calls := 0
			load := func() (any, error) { calls++; return nil, tc.err }
			if _, err := o.get("a", o.guard("u1", load)); err == nil {
				t.Fatal("want the source's error")
			}
			if _, err := o.get("b", o.guard("u1", load)); err == nil {
				t.Fatal("want an error")
			}
			if got := calls == 2; got != tc.wantCall {
				t.Fatalf("calls %d", calls)
			}
			// Another source is not affected.
			if _, err := o.get("c", o.guard("u2", func() (any, error) { return 1, nil })); err != nil {
				t.Fatal(err)
			}
		})
	}
}
