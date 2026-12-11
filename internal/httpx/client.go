// Package httpx is the one HTTP client every source uses. It enforces the
// read-only rule (GET, plus POSTs on an explicit allowlist of query/login
// endpoints), the per-source budget, retries with jittered backoff, gzip and
// keep-alive, and it counts calls and wire bytes for the pull metrics.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// Options configure a Client.
type Options struct {
	BaseURL string
	CAFile  string
	// TLSServerName is the name checked against the server certificate when
	// BaseURL uses an IP address but the certificate carries a host name.
	TLSServerName      string
	InsecureSkipVerify bool
	// LegacyTLS also allows TLS 1.0/1.1 and the CBC and 3DES cipher suites
	// Go leaves out by default, for old gear that offers nothing newer
	// (config: tls_legacy, docs/tls.md).
	LegacyTLS bool
	// ResponseHeaderTimeout bounds the wait for an answer's headers after the
	// request is sent, so a source that accepts the connection and never
	// answers cannot hold a job. Zero means DefaultResponseHeaderTimeout.
	ResponseHeaderTimeout time.Duration
	// BodyIdleTimeout, when set, fails a call whose answer sends no byte for
	// this long (a stalled server), however long the whole download takes.
	// The error counts as a cut answer: a GET is tried again. Zero means
	// DefaultBodyIdleTimeout; negative turns the check off.
	BodyIdleTimeout time.Duration
	Budget          *sched.Budget
	Retries         int
	// Source and Instance label the per-source request counters
	// (sanset_source_requests_total, sanset_source_busy_total).
	Source, Instance string
	// PostAllowlist holds the only paths that may be POSTed to: read-only
	// query endpoints (Aria stats query) and login. Everything else must be GET.
	PostAllowlist []string
	// Auth is called on every request to set credentials.
	Auth func(*http.Request)
	// Transport overrides the default transport (tests).
	Transport http.RoundTripper
	// Jar keeps session cookies between calls (NX-API nxapi_auth).
	Jar http.CookieJar
	// RawBodyLimit, when set, caps an answer read whole into a *[]byte:
	// past it the call fails with ErrBodyTooLarge (not retried) instead of
	// holding an unbounded answer in memory.
	RawBodyLimit int64
	// Final, when set, marks a 5xx answer as final: not tried again. A
	// PowerFlex gateway answers 500 "Could not find the volume" for a deleted
	// volume; retrying only spends calls on the source.
	Final func(code int, body []byte) bool
	// NoTimeoutRetry: a call that timed out waiting for the answer is not
	// sent again. For a source that builds the whole answer before it sends
	// anything (NX-API), the same ask times out again and only adds load;
	// the caller splits the call instead.
	NoTimeoutRetry bool
	// AuthPaths are credential checks (a login, a version call): a 401 there
	// means the user name or password is wrong, and those credentials are
	// not sent again for AuthPause (no account lockout from our retries).
	AuthPaths []string
	// AuthProbe, when set, is a GET credential check asked once after a 401
	// elsewhere, to tell wrong credentials (paused) from one refused object.
	AuthProbe string
	// ErrorBodyLimit: how much of a non-2xx answer is kept in
	// StatusError.Body (default 512 bytes). NX-API answers a refused
	// command with HTTP 400/500 and the per-command outputs as JSON in the
	// body; the caller needs the whole of it to keep the other outputs.
	ErrorBodyLimit int
}

// DefaultResponseHeaderTimeout is the wait for headers when Options leaves it zero.
const DefaultResponseHeaderTimeout = 30 * time.Second

// DefaultBodyIdleTimeout fails an answer that stops sending for this long
// (a stalled server or a half-open connection), so the call is tried again
// instead of holding the whole cycle until its deadline.
const DefaultBodyIdleTimeout = 2 * time.Minute

// ErrBodyTooLarge: an answer passed Options.RawBodyLimit.
var ErrBodyTooLarge = errors.New("answer too large to hold in memory")

// MaxRetryAfter caps a server's Retry-After so one answer cannot park a job.
const MaxRetryAfter = 60 * time.Second

// Client is safe for concurrent use.
type Client struct {
	opt   Options
	hc    *http.Client
	posts map[string]bool

	latch authLatch

	calls atomic.Int64
	bytes atomic.Int64
	// certEnd: the NotAfter (unix) last exported for the source's TLS certificate.
	certEnd atomic.Int64
}

// Stats are cumulative since the client was made.
type Stats struct {
	Calls int64
	Bytes int64
}

// New builds a Client.
func New(opt Options) (*Client, error) {
	warnPlainHTTP(opt)
	rt := opt.Transport
	w, wrap := rt.(TransportWrapper)
	if rt == nil || wrap {
		base, err := NewTransport(opt)
		if err != nil {
			return nil, err
		}
		rt = base
		if wrap {
			rt = w.WrapTransport(base) // the probe's clock around the source's own transport
		}
	}
	if opt.BodyIdleTimeout == 0 {
		opt.BodyIdleTimeout = DefaultBodyIdleTimeout
	}
	if opt.Budget == nil {
		opt.Budget = sched.NewBudget(1, 0)
	}
	if opt.AuthProbe != "" {
		opt.AuthPaths = append(slices.Clone(opt.AuthPaths), opt.AuthProbe)
	}
	posts := map[string]bool{}
	for _, p := range opt.PostAllowlist {
		posts[p] = true
	}
	return &Client{opt: opt, hc: &http.Client{Transport: rt, Jar: opt.Jar, CheckRedirect: CheckRedirect}, posts: posts}, nil
}

// Stats returns call and byte counts so far.
func (c *Client) Stats() Stats { return Stats{Calls: c.calls.Load(), Bytes: c.bytes.Load()} }

// StatusError is a non-2xx answer.
type StatusError struct {
	Method, Path string
	Code         int
	Body         string
}

func (e *StatusError) Error() string {
	s := fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Code, e.Body)
	if p := e.Plain(); p != "" && e.Code != http.StatusNotFound {
		s += " [" + p + "]"
	}
	return s
}

// ErrNotReadOnly is returned for any write the client refuses to send.
var ErrNotReadOnly = errors.New("refused: SANset is read-only")

// GetJSON GETs path (with query) and stream-decodes the answer into v.
func (c *Client) GetJSON(ctx context.Context, path string, v any) error {
	return c.do(ctx, http.MethodGet, path, nil, v, false)
}

// PostJSON POSTs body to an allowlisted query endpoint and decodes into v.
func (c *Client) PostJSON(ctx context.Context, path string, body, v any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, path, b, v, false)
}

// PostXML POSTs an XML body to an allowlisted endpoint and decodes the XML
// answer into v (UCS XML API). The caller is responsible for sending only
// read methods to an endpoint that also accepts writes.
func (c *Client) PostXML(ctx context.Context, path string, body []byte, v any) error {
	return c.do(ctx, http.MethodPost, path, body, v, true)
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, v any, isXML bool) error {
	if method != http.MethodGet && !(method == http.MethodPost && c.posts[stripQuery(path)]) {
		return fmt.Errorf("%s %s: %w", method, path, ErrNotReadOnly)
	}
	var lastErr error
	for attempt := 0; attempt <= c.opt.Retries; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, backoff(attempt, lastErr)); err != nil {
				return withLastAnswer(err, lastErr)
			}
		}
		retry, err := c.once(ctx, method, path, body, v, isXML)
		if err == nil {
			return nil
		}
		var se *StatusError
		if errors.As(err, &se) && se.Code == http.StatusUnauthorized {
			c.noteAuth(ctx, method, path, body)
		}
		err = withLastAnswer(err, lastErr)
		lastErr = err
		if !retry {
			return err
		}
	}
	return lastErr
}

// withLastAnswer keeps what the source said when a later attempt ends only
// because the deadline passed or the call was cancelled (a long Retry-After
// ate the time left): "context deadline exceeded" alone hides the 503.
func withLastAnswer(err, last error) error {
	if last == nil || err == nil || !(errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		return err
	}
	if errors.Is(last, context.DeadlineExceeded) || errors.Is(last, context.Canceled) {
		return err // last already carries it
	}
	return fmt.Errorf("%w (the source's last answer: %w)", err, last)
}

func (c *Client) once(ctx context.Context, method, path string, body []byte, v any, isXML bool) (retry bool, err error) {
	release, err := c.opt.Budget.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	parent := ctx
	var stall *time.Timer
	if idle := c.opt.BodyIdleTimeout; idle > 0 {
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		stall = time.AfterFunc(time.Hour, func() { cancel(ErrStalled) })
		stall.Stop() // armed once the headers are in (ResponseHeaderTimeout covers the wait for them)
		defer stall.Stop()
		defer func() {
			if err != nil && parent.Err() == nil && errors.Is(context.Cause(ctx), ErrStalled) {
				retry = method == http.MethodGet
				err = fmt.Errorf("%s %s: %w after %s without data (%w)", method, stripQuery(path), ErrStalled, idle, io.ErrUnexpectedEOF)
			}
		}()
	}

	var rb io.Reader
	if body != nil {
		rb = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.opt.BaseURL+path, rb)
	if err != nil {
		return false, err
	}
	ct := "application/json"
	if isXML {
		ct = "application/xml"
	}
	req.Header.Set("Accept", ct)
	req.Header.Set("Accept-Encoding", "gzip")
	if body != nil {
		req.Header.Set("Content-Type", ct)
	}
	if c.opt.Auth != nil {
		c.opt.Auth(req)
	}
	key := c.credKey(req, path, body)
	if until, ok := c.latch.paused(key, time.Now()); ok {
		return false, &AuthPausedError{Method: method, Path: stripQuery(path), Until: until}
	}
	ph := &phase{start: time.Now()}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn:              func(httptrace.GotConnInfo) { ph.connected = true },
		WroteRequest:         func(httptrace.WroteRequestInfo) { ph.wrote = true },
		GotFirstResponseByte: func() { ph.firstByte = true },
	}))
	cond, _ := v.(Conditional)
	if cond != nil {
		for k, vals := range cond.RequestHeaders() {
			for _, x := range vals {
				req.Header.Add(k, x)
			}
		}
	}

	c.calls.Add(1)
	c.count("sanset_source_requests_total")
	resp, err := c.hc.Do(req)
	if err != nil {
		var ne net.Error
		retry := parent.Err() == nil // network errors retry unless we were cancelled
		if c.opt.NoTimeoutRetry && errors.As(err, &ne) && ne.Timeout() {
			retry = false
		}
		if errors.Is(context.Cause(ctx), ErrStalled) {
			return retry, err // the stall handler above says it plainly
		}
		ce := connErr(method, stripQuery(path), err, ph, parent).(*ConnError)
		if strings.HasPrefix(ce.Kind, "tls_") || ce.Kind == KindNotTLS || ce.Kind == KindDNS {
			retry = false // the same answer again: only adds calls and delay
		}
		return retry, ce
	}
	defer resp.Body.Close()
	c.noteCert(resp)

	var r io.Reader = &countingReader{r: resp.Body, n: &c.bytes}
	if stall != nil {
		stall.Reset(c.opt.BodyIdleTimeout)
		r = &idleReader{r: r, t: stall, d: c.opt.BodyIdleTimeout}
	}
	ok2xx := resp.StatusCode >= 200 && resp.StatusCode <= 299
	if dr, err := decompress(r, resp); err != nil {
		if ok2xx {
			return method == http.MethodGet && errors.Is(err, io.ErrUnexpectedEOF), fmt.Errorf("%s %s: %w", method, stripQuery(path), err)
		}
		// An error answer whose encoding we cannot read: keep its status
		// (a 503 is still retried), the body is only for the message.
	} else {
		r = dr
	}
	if obs := observerFrom(ctx); obs != nil && observes(obs, path) {
		tee := &capped{max: MaxObserved}
		if l, ok := obs.(interface{ ObserveLimit() int }); ok && l.ObserveLimit() > 0 {
			tee.max = min(tee.max, l.ObserveLimit())
		}
		r = io.TeeReader(r, tee)
		defer func() {
			obs.Observe(Response{Method: method, Path: path, Status: resp.StatusCode, Body: tee.b, Truncated: tee.over, XML: isXML})
		}()
	}

	if cond != nil && method == http.MethodGet && resp.StatusCode == http.StatusNotModified {
		cond.ResponseHeaders(resp.StatusCode, resp.Header)
		_, _ = io.Copy(io.Discard, r)
		return false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		limit := int64(512)
		if c.opt.ErrorBodyLimit > 0 {
			limit = int64(c.opt.ErrorBodyLimit)
		}
		msg, _ := io.ReadAll(io.LimitReader(r, limit))
		se := &StatusError{Method: method, Path: stripQuery(path), Code: resp.StatusCode, Body: string(bytes.TrimSpace(msg))}
		if resp.StatusCode == http.StatusUnauthorized && c.authPath(path) {
			c.logPause(path, c.latch.set(key, time.Now()))
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if retryable && !busy(resp.StatusCode) && c.opt.Final != nil && c.opt.Final(resp.StatusCode, msg) {
			retryable = false
		}
		if !retryable {
			return false, se
		}
		d, hasRA := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		if !hasRA && resp.StatusCode == http.StatusTooManyRequests {
			d, hasRA = bodyRetryAfter(msg)
		}
		if busy(resp.StatusCode) {
			// The source says it is overloaded: slow every call to it, not
			// only this one's retry (sched.Budget.Slow).
			c.opt.Budget.Slow(d)
			c.count("sanset_source_busy_total")
		}
		if hasRA {
			return true, &retryAfter{StatusError: se, d: d}
		}
		return true, se
	}
	if c.authPath(path) {
		c.latch.clear(key) // these credentials work
	}
	if cond != nil {
		cond.ResponseHeaders(resp.StatusCode, resp.Header)
	}
	// A body cut mid-stream is worth another try for a GET: it is idempotent.
	cut := func(err error) bool { return method == http.MethodGet && errors.Is(err, io.ErrUnexpectedEOF) }
	if v == nil {
		_, err = io.Copy(io.Discard, r)
		return cut(err), err
	}
	if raw, ok := v.(*[]byte); ok { // the caller decodes (answers that may be JSON or XML)
		if lim := c.opt.RawBodyLimit; lim > 0 {
			*raw, err = io.ReadAll(io.LimitReader(r, lim+1))
			if err == nil && int64(len(*raw)) > lim {
				*raw = nil
				return false, fmt.Errorf("%s %s: %w (over %d MB)", method, stripQuery(path), ErrBodyTooLarge, lim>>20)
			}
			if err != nil {
				return cut(err), bodyErr(method, path, err, parent)
			}
			return false, nil
		}
		*raw, err = io.ReadAll(r)
		if err != nil {
			return cut(err), bodyErr(method, path, err, parent)
		}
		return false, nil
	}
	if sd, ok := v.(StreamDecoder); ok { // the caller decodes as the bytes arrive
		sn := &sniff{r: r}
		if err := sd.DecodeStream(sn); err != nil {
			if why := notData(resp, sn.head, path, isXML); why != "" {
				return false, fmt.Errorf("%s %s: decode: %w (%s): %w", method, stripQuery(path), err, why, ErrHTMLAnswer)
			}
			return cut(err), bodyErr(method, path, err, parent)
		}
		r = sn
		_, _ = io.Copy(io.Discard, r)
		return false, nil
	}
	sn := &sniff{r: r}
	r = sn
	var dec interface{ Decode(any) error } = json.NewDecoder(r)
	if isXML {
		dec = xml.NewDecoder(r)
	}
	if err := dec.Decode(v); err != nil {
		if why := notData(resp, sn.head, path, isXML); why != "" {
			return false, fmt.Errorf("%s %s: decode: %w (%s): %w", method, stripQuery(path), err, why, ErrHTMLAnswer)
		}
		return cut(err), bodyErr(method, path, err, parent)
	}
	_, _ = io.Copy(io.Discard, r) // drain so the connection is reused
	return false, nil
}

// bodyErr explains an answer that failed while it was read: the cycle's
// time ran out mid-download, the connection was cut, or it is not readable.
func bodyErr(method, path string, err error, parent context.Context) error {
	p := stripQuery(path)
	switch {
	case errors.Is(err, ErrStalled):
		return err
	case parent.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		return &ConnError{Method: method, Path: p, Kind: KindDeadline, Plain: kindText[KindDeadline] + " (the answer was still downloading: the source is slow or the answer is very large)", Err: err}
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return &ConnError{Method: method, Path: p, Kind: KindClosed, Plain: "the source cut the answer off mid-way (connection closed while it was being sent)", Err: err}
	}
	return fmt.Errorf("%s %s: decode: %w", method, p, err)
}

// IsUnavailable reports whether err is (or wraps) a 503 answer: the source
// said it is unavailable or overloaded, also after the client's retries
// (which the source-wide slow-down already spaced out). A cycle that gets
// one should stop asking that source for the rest of the cycle: its other
// calls would meet the same answer, each one retried. A 429 is different:
// it is about our rate, which the slow-down lowers, so the cycle goes on.
func IsUnavailable(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Code == http.StatusServiceUnavailable
}

// busy: answers that mean "too much load", as opposed to a broken request.
func busy(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable
}

// noteCert exports when the source's certificate ends
// (sanset_source_cert_expiry_timestamp, docs/expiry.md). It is read from
// the handshake every call makes anyway: no extra call to the source.
func (c *Client) noteCert(resp *http.Response) {
	if c.opt.Source == "" || resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return
	}
	end := resp.TLS.PeerCertificates[0].NotAfter.Unix()
	if c.certEnd.Swap(end) == end {
		return
	}
	metrics.Gauge(fmt.Sprintf(`sanset_source_cert_expiry_timestamp{source=%q,instance=%q}`, c.opt.Source, c.opt.Instance), float64(end))
}

// count adds one to a per-source counter; a client without labels counts nothing.
func (c *Client) count(name string) {
	if c.opt.Source == "" {
		return
	}
	metrics.Self.GetOrCreateCounter(fmt.Sprintf(`%s{source=%q,instance=%q}`, name, c.opt.Source, c.opt.Instance)).Inc()
}

// Budget is the client's per-source budget (shared by its scheduled cycle
// and on-demand reads).
func (c *Client) Budget() *sched.Budget { return c.opt.Budget }

// Conditional is a GET target that sends validators (If-None-Match,
// If-Modified-Since) and learns the answer's. On 304 Not Modified nothing is
// decoded: ResponseHeaders gets status 304 and the caller keeps what it had.
type Conditional interface {
	RequestHeaders() http.Header
	ResponseHeaders(status int, h http.Header)
}

// StreamDecoder reads an answer itself, as it arrives (a large download
// stream-decoded). It is called again from the start on a retry.
type StreamDecoder interface {
	DecodeStream(io.Reader) error
}

type retryAfter struct {
	*StatusError
	d time.Duration
}

func (r *retryAfter) Unwrap() error { return r.StatusError }

// parseRetryAfter reads a Retry-After header: seconds or an HTTP-date,
// capped at MaxRetryAfter.
func parseRetryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	var d time.Duration
	if s, err := strconv.Atoi(v); err == nil {
		d = time.Duration(s) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	} else {
		return 0, false
	}
	return clampRetry(d), true
}

// bodyRetryAfter reads {"retry_after_ms": N} from a 429 body (Unisphere 10.5+).
func bodyRetryAfter(body []byte) (time.Duration, bool) {
	var b struct {
		RetryAfterMS *float64 `json:"retry_after_ms"`
	}
	if json.Unmarshal(body, &b) != nil || b.RetryAfterMS == nil {
		return 0, false
	}
	return clampRetry(time.Duration(*b.RetryAfterMS * float64(time.Millisecond))), true
}

func clampRetry(d time.Duration) time.Duration {
	return max(0, min(d, MaxRetryAfter))
}

// backoff is exponential with full jitter, base 500 ms, cap 30 s, or the server's Retry-After.
func backoff(attempt int, last error) time.Duration {
	var ra *retryAfter
	if errors.As(last, &ra) && ra.d > 0 {
		return ra.d
	}
	// The shift is capped: past ~36 retries (budget.retries is not bounded)
	// 500ms<<n overflows to a negative duration and rand.Int64N panics.
	d := 500 * time.Millisecond << min(max(attempt-1, 0), 6) // 32 s
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return time.Duration(rand.Int64N(int64(d)) + 1)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func stripQuery(p string) string {
	for i := 0; i < len(p); i++ {
		if p[i] == '?' {
			return p[:i]
		}
	}
	return p
}

type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// ErrStalled: the answer sent no byte for Options.BodyIdleTimeout.
var ErrStalled = errors.New("answer stalled")

// idleReader re-arms the stall timer whenever bytes arrive.
type idleReader struct {
	r io.Reader
	t *time.Timer
	d time.Duration
}

func (i *idleReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 {
		i.t.Reset(i.d)
	}
	return n, err
}

// CleanupTimeout bounds a logout or session close.
const CleanupTimeout = 10 * time.Second

// CleanupContext is for a logout or session close: it runs even after ctx is
// cancelled (the session should still be released), but never longer than
// CleanupTimeout, so a source that stops answering cannot hold the job.
func CleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), CleanupTimeout)
}

// plainWarned keeps the plain-HTTP warning to once per source instance.
var plainWarned sync.Map

// warnPlainHTTP logs once per source that an http:// URL sends the
// password unencrypted (allowed: MDS "nxapi http port", sources with no
// certificate).
func warnPlainHTTP(opt Options) {
	if !strings.HasPrefix(strings.ToLower(opt.BaseURL), "http://") || opt.Source == "" {
		return
	}
	if _, seen := plainWarned.LoadOrStore(opt.Source+"/"+opt.Instance, true); !seen {
		slog.Warn("source uses plain http: its password and answers cross the network unencrypted", "source", opt.Source, "instance", opt.Instance, "url", opt.BaseURL)
	}
}
