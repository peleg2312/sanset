package httpx

import "context"

// Response is one answer as the client read it, for an Observer. Body is the
// decompressed bytes the client consumed (at most MaxObserved); the request
// body is never passed on, so a login password cannot reach an observer.
type Response struct {
	Method    string
	Path      string // as asked, with the query
	Status    int
	Body      []byte
	Truncated bool // the answer was longer than MaxObserved
	XML       bool // asked for XML (UCS)
}

// Observer sees every answer a client reads under a context made by
// WithObserver. `sanset probe` uses it for the field check and -capture.
// It must be safe for concurrent use.
type Observer interface {
	Observe(Response)
}

// MaxObserved caps the bytes kept per answer for an Observer.
var MaxObserved = 64 << 20

type observerKey struct{}

// WithObserver returns a context under which every call reports its answer to o.
func WithObserver(ctx context.Context, o Observer) context.Context {
	return context.WithValue(ctx, observerKey{}, o)
}

func observerFrom(ctx context.Context) Observer {
	o, _ := ctx.Value(observerKey{}).(Observer)
	return o
}

// capped keeps the first max bytes written to it.
type capped struct {
	b    []byte
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - len(c.b); room > 0 {
		if len(p) > room {
			c.b = append(c.b, p[:room]...)
			c.over = true
		} else {
			c.b = append(c.b, p...)
		}
	} else if len(p) > 0 {
		c.over = true
	}
	return len(p), nil
}

// observes: an Observer may say up front that it does not want a call's
// answer (Wants(path) false), so the client does not copy the body for it.
func observes(o Observer, path string) bool {
	if w, ok := o.(interface{ Wants(path string) bool }); ok {
		return w.Wants(path)
	}
	return true
}
