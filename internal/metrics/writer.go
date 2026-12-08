package metrics

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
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
}

// Write sends samples in gzip batches, retrying each batch a few times.
func (w *Writer) Write(ctx context.Context, samples []Sample) error {
	n := w.BatchSize
	if n <= 0 {
		n = 50000
	}
	for len(samples) > 0 {
		k := min(n, len(samples))
		if err := w.send(ctx, samples[:k]); err != nil {
			return err
		}
		samples = samples[k:]
	}
	return nil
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
		last = fmt.Errorf("vmagent: HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
		if resp.StatusCode < 500 {
			return last
		}
	}
	return last
}
