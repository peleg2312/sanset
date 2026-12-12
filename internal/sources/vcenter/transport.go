package vcenter

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// readOnly are the only vSphere API methods SANset sends. Every SOAP call
// is a POST, so the HTTP method says nothing: the transport reads the
// method element of each request and refuses any other (a bug can never
// change vCenter). The view, collector and filter calls create objects of
// this session only, which vCenter drops with the session.
var readOnly = map[string]bool{
	"RetrieveServiceContent": true, "Login": true, "Logout": true, "CurrentTime": true,
	"RetrievePropertiesEx": true, "ContinueRetrievePropertiesEx": true, "CancelRetrievePropertiesEx": true, "RetrieveProperties": true,
	"CreateContainerView": true, "DestroyView": true,
	"CreatePropertyCollector": true, "DestroyPropertyCollector": true,
	"CreateFilter": true, "DestroyPropertyFilter": true, "WaitForUpdatesEx": true, "CancelWaitForUpdates": true,
	"QueryPerf": true, "QueryPerfCounter": true, "QueryAvailablePerfMetric": true, "QueryPerfProviderSummary": true,
	"QueryOptions": true,
	// Events (events.go): a query, or a history collector of this session paged and dropped.
	"QueryEvents": true, "CreateCollectorForEvents": true, "RewindCollector": true, "ReadNextEvents": true, "DestroyCollector": true,
}

// ErrNotReadOnly: a request for a method SANset never sends.
var ErrNotReadOnly = errors.New("refused: SANset only reads from vCenter")

// soapMethod is the first element inside the SOAP Body.
func soapMethod(b []byte) string {
	i := bytes.Index(b, []byte("Body>"))
	if i < 0 {
		return ""
	}
	b = b[i+5:]
	j := bytes.IndexByte(b, '<')
	if j < 0 {
		return ""
	}
	b = b[j+1:]
	end := bytes.IndexAny(b, " >/\t\r\n")
	if end < 0 {
		return ""
	}
	name := string(b[:end])
	if k := strings.IndexByte(name, ':'); k >= 0 {
		name = name[k+1:]
	}
	return name
}

// meteredRT is the http.RoundTripper under govmomi's SOAP client. It does
// for SOAP what httpx.Client does for REST sources: the per-source budget
// (sessions, calls/s, the 429/503 slow-down), retries with backoff on busy
// answers and broken connections, the request counters, and the read-only
// check.
type meteredRT struct {
	base             http.RoundTripper
	budget           *sched.Budget
	retries          int
	source, instance string
	calls, bytes     atomic.Int64
	busy             atomic.Int64
	// method is the last method name sent (tests, probe).
	perMethod map[string]*atomic.Int64
}

func newMeteredRT(base http.RoundTripper, b *sched.Budget, retries int, source, instance string) *meteredRT {
	m := &meteredRT{base: base, budget: b, retries: retries, source: source, instance: instance, perMethod: map[string]*atomic.Int64{}}
	for k := range readOnly {
		m.perMethod[k] = new(atomic.Int64)
	}
	return m
}

// Stats are the calls and answer bytes so far.
func (m *meteredRT) Stats() httpx.Stats {
	return httpx.Stats{Calls: m.calls.Load(), Bytes: m.bytes.Load()}
}

// MethodCalls counts calls of one method so far.
func (m *meteredRT) MethodCalls(name string) int64 {
	if c := m.perMethod[name]; c != nil {
		return c.Load()
	}
	return 0
}

func (m *meteredRT) count(name string) {
	if m.source == "" {
		return
	}
	metrics.Self.GetOrCreateCounter(fmt.Sprintf(`%s{source=%q,instance=%q}`, name, m.source, m.instance)).Inc()
}

func (m *meteredRT) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
		body = b
	}
	if req.Method != http.MethodPost && req.Method != http.MethodGet {
		return nil, fmt.Errorf("%s %s: %w", req.Method, req.URL.Path, ErrNotReadOnly)
	}
	method := ""
	if req.Method == http.MethodPost {
		method = soapMethod(body)
		if !readOnly[method] {
			return nil, fmt.Errorf("vSphere method %q: %w", method, ErrNotReadOnly)
		}
	}
	ctx := req.Context()
	var lastErr error
	for attempt := 0; attempt <= m.retries; attempt++ {
		if attempt > 0 {
			if err := sleepCtx(ctx, backoff(attempt, lastErr)); err != nil {
				return nil, lastErr
			}
		}
		resp, retry, err := m.once(ctx, req, body, method)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if !retry {
			return nil, err
		}
	}
	return nil, lastErr
}

// busyErr is an answer that asks us to slow down (429, 503).
type busyErr struct {
	code  int
	after time.Duration
}

func (b *busyErr) Error() string {
	return fmt.Sprintf("vCenter is busy (HTTP %d)", b.code)
}

func (m *meteredRT) once(ctx context.Context, req *http.Request, body []byte, method string) (*http.Response, bool, error) {
	release, err := m.budget.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	r := req.Clone(ctx)
	if body != nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	}
	// gzip: vCenter compresses SOAP answers when asked (pyVmomi asks by
	// default); property and QueryPerf XML shrinks about 10x. Asking
	// explicitly turns Go's transparent decoding off, so the answer is
	// decoded below, after its wire bytes are counted.
	r.Header.Set("Accept-Encoding", "gzip")
	m.calls.Add(1)
	if c := m.perMethod[method]; c != nil {
		c.Add(1)
	}
	m.count("sanset_source_requests_total")
	resp, err := m.base.RoundTrip(r)
	if err != nil {
		release()
		return nil, ctx.Err() == nil, err
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		release()
		d, _ := time.ParseDuration(resp.Header.Get("Retry-After") + "s")
		m.budget.Slow(d)
		m.busy.Add(1)
		m.count("sanset_source_busy_total")
		return nil, true, &busyErr{code: resp.StatusCode, after: d}
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		release()
		return nil, true, fmt.Errorf("vCenter answered HTTP %d", resp.StatusCode)
	}
	cb := &countedBody{rc: resp.Body, n: &m.bytes, release: release}
	resp.Body = cb
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		resp.Body = &gunzipBody{src: cb}
		resp.Header.Del("Content-Encoding")
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
		resp.Uncompressed = true
	}
	return resp, false, nil
}

// gunzipBody decodes a gzip answer as it is read (stream decode: the XML
// decoder never waits for the whole answer).
type gunzipBody struct {
	src *countedBody
	zr  *gzip.Reader
	err error
}

func (g *gunzipBody) Read(p []byte) (int, error) {
	if g.zr == nil && g.err == nil {
		g.zr, g.err = gzip.NewReader(g.src)
	}
	if g.err != nil {
		return 0, g.err
	}
	return g.zr.Read(p)
}

func (g *gunzipBody) Close() error { return g.src.Close() }

// countedBody counts answer bytes and frees the budget slot once read.
type countedBody struct {
	rc      io.ReadCloser
	n       *atomic.Int64
	release func()
	done    atomic.Bool
}

func (c *countedBody) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func (c *countedBody) Close() error {
	if c.done.CompareAndSwap(false, true) {
		c.release()
	}
	return c.rc.Close()
}

func backoff(attempt int, last error) time.Duration {
	var b *busyErr
	if errors.As(last, &b) && b.after > 0 {
		return min(max(b.after, 2*time.Second), httpx.MaxRetryAfter)
	}
	d := 500 * time.Millisecond << (attempt - 1)
	d = min(d, 30*time.Second)
	return time.Duration(rand.Int64N(int64(d)) + 1)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
