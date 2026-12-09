package metrics

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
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

	// fit is the largest batch a proxy in front of the database took after
	// one answered 413 (0: no limit seen), so later writes start there
	// instead of being refused again every cycle.
	fit atomic.Int64
}

// errTooLarge is a 413: a proxy or vmauth in front of an external
// VictoriaMetrics caps the request body (nginx's default is 1 MB).
var errTooLarge = errors.New("vmagent: HTTP 413: request too large")

// maxSplits bounds how often one refused batch is halved (1/64 of it).
const maxSplits = 6

// Write sends samples in gzip batches, retrying each batch a few times.
func (w *Writer) Write(ctx context.Context, samples []Sample) error {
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
		c = &http.Client{Timeout: 30 * time.Second}
	}
	var last error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(time.Duration(attempt) * time.Second):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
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
			last = err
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
		last = fmt.Errorf("vmagent: HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
		if resp.StatusCode < 500 {
			return last
		}
	}
	return last
}
