package httpx

import (
	"io"
	"net/http"
	"time"
)

// IdleReads wraps h so a request body that stops arriving is dropped after
// idle, without limiting how long a big body takes in total: every Read
// pushes the connection's read deadline out again, so a 2 GB upload over a
// slow link works while a stalled client frees its goroutine (and the temp
// file the handler holds). Servers using it set ReadHeaderTimeout and
// IdleTimeout but no ReadTimeout. The deadline is cleared when the body ends,
// so a long response (streaming, long poll) is never cut by it.
func IdleReads(h http.Handler, idle time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			rc := http.NewResponseController(w)
			r.Body = &idleBody{ReadCloser: r.Body, rc: rc, idle: idle}
		}
		h.ServeHTTP(w, r)
	})
}

type idleBody struct {
	io.ReadCloser
	rc    *http.ResponseController
	idle  time.Duration
	clear bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	if !b.clear {
		_ = b.rc.SetReadDeadline(time.Now().Add(b.idle)) // unsupported writers: no deadline, as before
	}
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.done()
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.done()
	return b.ReadCloser.Close()
}

func (b *idleBody) done() {
	if !b.clear {
		b.clear = true
		_ = b.rc.SetReadDeadline(time.Time{})
	}
}
