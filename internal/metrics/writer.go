package metrics

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Sink receives samples.
type Sink interface {
	Write(ctx context.Context, samples []Sample) error
}

// Writer pushes samples to vmagent's Prometheus text import endpoint
// (/api/v1/import/prometheus). vmagent keeps an on-disk queue and writes to
// both VictoriaMetrics nodes, so a short vmagent outage loses nothing.
type Writer struct {
	URL       string // e.g. http://vmagent:8429/api/v1/import/prometheus
	BatchSize int    // samples per request, default 50k
	Client    *http.Client
	Auth      func(*http.Request) // optional credentials (an external VictoriaMetrics)
	Hint      string              // added to a final failure (what to change)

	// fit is the largest batch a proxy in front of the database took after
	// one answered 413 (0: no limit seen), so later writes start there
	// instead of being refused again every cycle.
	fit atomic.Int64
}

// errTooLarge is a 413: a proxy or vmauth in front of an external
// VictoriaMetrics caps the request body (nginx's default is 1 MB).
var errTooLarge = errors.New("metrics write: HTTP 413: request too large")

// writeClient is the writer's default: never through a proxy (an
// HTTP_PROXY in the pod's environment sent the pushes to vmagent through
// it with http.DefaultTransport), keep-alive to vmagent, 30 s per post.
var writeClient = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
	Proxy: nil, MaxIdleConnsPerHost: 8, IdleConnTimeout: 90 * time.Second}}

// writeBackoff is the wait before the first retry (then 2x, 3x).
var writeBackoff atomic.Int64 // time.Duration; tests shorten it

func init() { writeBackoff.Store(int64(time.Second)) }

// maxSplits bounds how often one refused batch is halved (1/64 of it).
const maxSplits = 6

// Write sends samples in gzip batches, retrying each batch a few times.
func (w *Writer) Write(ctx context.Context, samples []Sample) error {
	samples = dropUnwritable(samples)
	n := w.BatchSize
	if n <= 0 {
		n = 50000
	}
	if f := int(w.fit.Load()); f > 0 && f < n {
		n = f
	}
	for len(samples) > 0 {
		k := min(n, len(samples))
		if err := w.sendSplit(ctx, samples[:k], maxSplits); err != nil {
			return err
		}
		samples = samples[k:]
	}
	return nil
}

// minSampleTime is the earliest source time worth writing (Unix 0). A zero time.Time
// (a source field that was missing) is year 1: as a Unix millisecond it is
// far before any retention, so the database ignores the sample without a word.
var minSampleTime = time.Unix(0, 0)

// dropUnwritable removes samples that would do harm or vanish unseen: NaN and
// +-Inf values (one +Inf poisons every sum(), avg() and max() over its
// series; a division by a zero total in a collector makes them) and
// timestamps before 1970. They are counted in
// sanset_samples_dropped_total{reason} and the first of each batch is logged,
// so a collector bug shows up instead of a blank panel. The slice is copied
// only when something is dropped.
func dropUnwritable(samples []Sample) []Sample {
	bad := -1
	for i := range samples {
		if unwritable(&samples[i]) != "" {
			bad = i
			break
		}
	}
	if bad < 0 {
		return samples
	}
	out := append(make([]Sample, 0, len(samples)), samples[:bad]...)
	counts := map[string]int{}
	for i := bad; i < len(samples); i++ {
		s := &samples[i]
		if r := unwritable(s); r != "" {
			if counts[r] == 0 {
				slog.Warn("sample not written", "reason", r, "series", s.Key(), "value", s.Value, "time", s.Time)
			}
			counts[r]++
			continue
		}
		out = append(out, *s)
	}
	for r, n := range counts {
		Self.GetOrCreateCounter(fmt.Sprintf(`sanset_samples_dropped_total{reason=%q}`, r)).Add(n)
	}
	return out
}

func unwritable(s *Sample) string {
	switch {
	case math.IsNaN(s.Value):
		return "nan"
	case math.IsInf(s.Value, 0):
		return "inf"
	case s.Time.Before(minSampleTime):
		return "no_timestamp"
	}
	return ""
}

// sendSplit sends batch; a batch refused as too large is sent again in two
// halves, at most depth times deep. The size that went through is kept.
func (w *Writer) sendSplit(ctx context.Context, batch []Sample, depth int) error {
	err := w.send(ctx, batch)
	if !errors.Is(err, errTooLarge) {
		if err == nil && depth < maxSplits {
			if f := w.fit.Load(); f == 0 || int64(len(batch)) < f {
				w.fit.Store(int64(len(batch)))
			}
		}
		return err
	}
	if depth == 0 || len(batch) < 2 {
		return fmt.Errorf("%w (%d samples; a proxy in front of the metrics database caps the body size)", err, len(batch))
	}
	h := len(batch) / 2
	if err := w.sendSplit(ctx, batch[:h], depth-1); err != nil {
		return err
	}
	return w.sendSplit(ctx, batch[h:], depth-1)
}

func (w *Writer) send(ctx context.Context, batch []Sample) error {
	var text strings.Builder
	for _, s := range batch {
		s.AppendText(&text)
	}
	var body bytes.Buffer
	gz := gzip.NewWriter(&body)
	_, _ = io.WriteString(gz, text.String())
	if err := gz.Close(); err != nil {
		return err
	}
	c := w.Client
	if c == nil {
		c = writeClient
	}
	var last error
	var wait time.Duration // a Retry-After the target asked for
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			d := time.Duration(attempt) * time.Duration(writeBackoff.Load())
			if wait > d {
				d = wait
			}
			select {
			case <-time.After(d):
			case <-ctx.Done():
				if last != nil {
					return fmt.Errorf("%w (gave up: %w)", last, ctx.Err())
				}
				return ctx.Err()
			}
		}
		wait = 0
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body.Bytes()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Encoding", "gzip")
		req.Header.Set("Content-Type", "text/plain")
		if w.Auth != nil {
			w.Auth(req)
		}
		resp, err := c.Do(req)
		if err != nil {
			last = fmt.Errorf("metrics write to %s: %w", w.host(), err)
			continue
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			return nil
		}
		if resp.StatusCode == http.StatusRequestEntityTooLarge {
			return errTooLarge
		}
		last = fmt.Errorf("metrics write to %s: HTTP %d: %s%s", w.host(), resp.StatusCode, oneLine(msg), writeHint(resp.StatusCode))
		// 429: vmauth's concurrency limit (max_concurrent_requests,
		// -maxConcurrentPerUserRequests) or vmagent's full queue: busy, not
		// wrong. Retried like a 5xx, after Retry-After when it gives one.
		if resp.StatusCode == http.StatusTooManyRequests {
			wait = retryAfter(resp.Header.Get("Retry-After"))
			continue
		}
		if resp.StatusCode < 500 {
			return fmt.Errorf("%w%s", last, w.Hint)
		}
	}
	return fmt.Errorf("%w%s", last, w.Hint)
}

// host is the target's host:port for error text (the URL may carry a path).
func (w *Writer) host() string {
	if u, err := url.Parse(w.URL); err == nil && u.Host != "" {
		return u.Host
	}
	return w.URL
}

// writeHint says what an answer means for the person reading the log.
func writeHint(code int) string {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return " (check the metrics username and password or token)"
	case http.StatusNotFound, http.StatusBadRequest, http.StatusMethodNotAllowed:
		return " (check the metrics URL: a VictoriaMetrics cluster takes writes on vminsert's /insert/<tenant>/prometheus)"
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return " (the metrics database is busy)"
	}
	return ""
}

// oneLine is an answer body as one short line (an HTML error page or a
// multi-line message would break a log line or a Settings detail).
func oneLine(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// retryAfter reads a Retry-After of whole seconds, at most 30 s.
func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0
	}
	return min(time.Duration(n)*time.Second, 30*time.Second)
}
