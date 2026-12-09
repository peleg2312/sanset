package probe

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// A panic while checking one answer must not end the probe: Drain still
// returns and the worker takes the next answer.
func TestCaptureWorkerSurvivesPanic(t *testing.T) {
	c := &Capture{Dir: t.TempDir(), PerCall: 5, index: map[string][]string{}} // no sanitizer: process panics
	o := &Observer{c: c, perKind: map[string]int{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.Observe(httpx.Response{Path: "/a", Status: 200, Body: []byte(`{"a":1}`)})
		o.Observe(httpx.Response{Path: "/b", Status: 200, Body: []byte(`{"a":1}`)})
		c.Drain()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Drain hung after a panic in process")
	}
}
