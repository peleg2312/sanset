// Package httpx is the one HTTP client every source uses. It enforces the
// read-only rule (GET, plus POSTs on an explicit allowlist of query/login
// endpoints), the per-source budget, retries with jittered backoff, gzip and
// keep-alive, and it counts calls and wire bytes for the pull metrics.
package httpx

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
)

// Options configure a Client.
type Options struct {
	BaseURL            string
	CAFile             string
	InsecureSkipVerify bool
	Budget             *sched.Budget
	Retries            int
	// PostAllowlist holds the only paths that may be POSTed to: read-only
	// query endpoints (Aria stats query) and login. Everything else must be GET.
	PostAllowlist []string
	// Auth is called on every request to set credentials.
	Auth func(*http.Request)
	// Transport overrides the default transport (tests).
	Transport http.RoundTripper
	// Jar keeps session cookies between calls (NX-API nxapi_auth).
	Jar http.CookieJar
}

// Client is safe for concurrent use.
type Client struct {
	opt   Options
	hc    *http.Client
	posts map[string]bool

	calls atomic.Int64
	bytes atomic.Int64
}

// Stats are cumulative since the client was made.
type Stats struct {
	Calls int64
	Bytes int64
}

// New builds a Client.
func New(opt Options) (*Client, error) {
	rt := opt.Transport
	if rt == nil {
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: opt.InsecureSkipVerify} //nolint:gosec // opt-in per source for lab use
		if opt.CAFile != "" {
			pem, err := os.ReadFile(opt.CAFile)
			if err != nil {
				return nil, err
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("no certificates in %s", opt.CAFile)
			}
			tlsCfg.RootCAs = pool
		}
		rt = &http.Transport{
			Proxy:               nil, // dark site: never use an environment proxy
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSClientConfig:     tlsCfg,
			TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConnsPerHost: 8,
			IdleConnTimeout:     90 * time.Second,
			// We ask for gzip ourselves so that Bytes counts what crossed the wire.
			DisableCompression: true,
		}
	}
	if opt.Budget == nil {
		opt.Budget = sched.NewBudget(1, 0)
	}
	posts := map[string]bool{}
	for _, p := range opt.PostAllowlist {
		posts[p] = true
	}
	return &Client{opt: opt, hc: &http.Client{Transport: rt, Jar: opt.Jar}, posts: posts}, nil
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
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Code, e.Body)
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
				return err
			}
		}
		retry, err := c.once(ctx, method, path, body, v, isXML)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retry {
			return err
		}
	}
	return lastErr
}

func (c *Client) once(ctx context.Context, method, path string, body []byte, v any, isXML bool) (retry bool, err error) {
	release, err := c.opt.Budget.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer release()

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

	c.calls.Add(1)
	resp, err := c.hc.Do(req)
	if err != nil {
		return ctx.Err() == nil, err // network errors retry unless we were cancelled
	}
	defer resp.Body.Close()

	var r io.Reader = &countingReader{r: resp.Body, n: &c.bytes}
	if resp.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return false, err
		}
		defer gz.Close()
		r = gz
	}
	if obs := observerFrom(ctx); obs != nil {
		tee := &capped{max: MaxObserved}
		r = io.TeeReader(r, tee)
		defer func() {
			obs.Observe(Response{Method: method, Path: path, Status: resp.StatusCode, Body: tee.b, Truncated: tee.over, XML: isXML})
		}()
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(r, 512))
		se := &StatusError{Method: method, Path: stripQuery(path), Code: resp.StatusCode, Body: string(bytes.TrimSpace(msg))}
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if s, err := strconv.Atoi(ra); err == nil {
				return true, &retryAfter{StatusError: se, d: time.Duration(s) * time.Second}
			}
		}
		return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, se
	}
	if v == nil {
		_, err = io.Copy(io.Discard, r)
		return false, err
	}
	if raw, ok := v.(*[]byte); ok { // the caller decodes (answers that may be JSON or XML)
		*raw, err = io.ReadAll(r)
		return false, err
	}
	var dec interface{ Decode(any) error } = json.NewDecoder(r)
	if isXML {
		dec = xml.NewDecoder(r)
	}
	if err := dec.Decode(v); err != nil {
		return false, fmt.Errorf("%s %s: decode: %w", method, stripQuery(path), err)
	}
	_, _ = io.Copy(io.Discard, r) // drain so the connection is reused
	return false, nil
}

type retryAfter struct {
	*StatusError
	d time.Duration
}

func (r *retryAfter) Unwrap() error { return r.StatusError }

// backoff is exponential with full jitter, base 500 ms, cap 30 s, or the server's Retry-After.
func backoff(attempt int, last error) time.Duration {
	var ra *retryAfter
	if errors.As(last, &ra) && ra.d > 0 {
		return ra.d
	}
	d := 500 * time.Millisecond << (attempt - 1)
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
