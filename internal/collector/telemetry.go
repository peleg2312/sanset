package collector

// OTLP/HTTP receiver for PowerMax 10.5 metric streams
// (docs/powermax-telemetry.md). The storage team points each array's
// OpenTelemetry export at this port; SANset never configures the array.
// Points go to the telemetry hub, which the Unisphere collectors read in
// their cycle (internal/sources/unisphere/telemetry.go).
//
// Only the leader keeps points: a standby hands each request to the leader
// (the same peer proxy as /topology.db), or answers 503 when it knows no
// leader, so the array retries (OTLP senders retry 503 with backoff).

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// serveTelemetry starts the receiver when collector.telemetry.listen is set.
// The returned wait blocks until it has shut down.
func (c *Collector) serveTelemetry(ctx context.Context) (wait func()) {
	tc := c.cfg.Collector.Telemetry
	if !tc.On() || c.tel == nil {
		return func() {}
	}
	srv := &http.Server{Addr: tc.Listen, Handler: c.otlpHandler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: time.Minute, IdleTimeout: 120 * time.Second}
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	go func() {
		var err error
		if tc.TLSCertFile != "" {
			slog.Info("telemetry receiver (OTLP/HTTP, TLS)", "listen", tc.Listen)
			err = srv.ListenAndServeTLS(tc.TLSCertFile, tc.TLSKeyFile)
		} else {
			slog.Info("telemetry receiver (OTLP/HTTP)", "listen", tc.Listen)
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("telemetry receiver", "err", err)
		}
	}()
	return func() { stop(); <-done }
}

// otlpHandler serves POST /v1/metrics (the OTLP/HTTP path).
func (c *Collector) otlpHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/metrics", c.otlpMetrics)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		otlpCount("404")
		http.Error(w, "SANset takes OTLP/HTTP metrics at POST /v1/metrics (no traces, no logs, no gRPC)", http.StatusNotFound)
	})
	return mux
}

func otlpCount(code string) {
	metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_telemetry_requests_total{code=%q}`, code)).Inc()
}

// otlpToken checks the bearer token (read from its file each time, so a
// rotated Secret applies without a restart).
func (c *Collector) otlpToken(r *http.Request) bool {
	tc := c.cfg.Collector.Telemetry
	if tc.TokenFile == "" {
		return tc.NoToken
	}
	b, err := os.ReadFile(tc.TokenFile)
	want := strings.TrimSpace(string(b))
	if err != nil || want == "" {
		slog.Warn("telemetry receiver: token file unreadable or empty: every push refused", "file", tc.TokenFile, "err", err)
		return false
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(want)) == 1
}

func (c *Collector) otlpMetrics(w http.ResponseWriter, r *http.Request) {
	if c.tel == nil {
		otlpCount("404")
		http.Error(w, "the telemetry receiver is off (collector.telemetry.listen)", http.StatusNotFound)
		return
	}
	if !c.otlpToken(r) {
		otlpCount("401")
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "missing or wrong bearer token", http.StatusUnauthorized)
		return
	}
	ct := r.Header.Get("Content-Type")
	isJSON := strings.Contains(strings.ToLower(ct), "json")
	if !isJSON && !strings.Contains(strings.ToLower(ct), "protobuf") && ct != "" {
		otlpCount("415")
		http.Error(w, "Content-Type must be application/x-protobuf or application/json (OTLP/HTTP); gRPC is not served", http.StatusUnsupportedMediaType)
		return
	}
	// A standby hands the push to the leader; only the leader keeps points.
	if p := c.leaderProxy(r); p != nil {
		otlpCount("proxied")
		p.ServeHTTP(w, r)
		return
	}
	c.mu.RLock()
	leading, elected := c.leading, c.holder != nil
	c.mu.RUnlock()
	if elected && !leading {
		otlpCount("503")
		w.Header().Set("Retry-After", "20")
		http.Error(w, "this collector is a standby and knows no leader yet; retry", http.StatusServiceUnavailable)
		return
	}
	limit := c.cfg.Collector.Telemetry.MaxBody()
	var body io.Reader = http.MaxBytesReader(w, r.Body, limit)
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		zr, err := gzip.NewReader(body)
		if err != nil {
			otlpCount("400")
			http.Error(w, "gzip: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer zr.Close()
		body = io.LimitReader(zr, limit+1)
	}
	b, err := io.ReadAll(body)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) || int64(len(b)) > limit {
		otlpCount("413")
		http.Error(w, fmt.Sprintf("request over %d MB (collector.telemetry.max_body_mb)", limit>>20), http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		otlpCount("400")
		http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
		return
	}
	res, err := c.tel.Ingest(b, ct, time.Now())
	for k, n := range map[string]int{"mapped": res.Mapped, "unmapped": res.Unmapped, "no_array": res.NoArray, "skipped": res.Skipped} {
		if n > 0 {
			metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_telemetry_points_total{result=%q}`, k)).Add(n)
		}
	}
	if err != nil {
		otlpCount("400")
		slog.Warn("telemetry receiver: request not readable", "from", r.RemoteAddr, "err", err)
		http.Error(w, err.Error(), http.StatusBadRequest) // not retryable (OTLP/HTTP)
		return
	}
	if res.NoArray > 0 {
		slog.Warn("telemetry receiver: points without an array id (set collector.telemetry.array_attribute)", "points", res.NoArray, "from", r.RemoteAddr)
	}
	otlpCount("200")
	// ExportMetricsServiceResponse: empty is success. Points SANset cannot
	// place are not an error for the sender (they are counted here).
	if isJSON {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}"))
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

// telemetryStatus serves GET /status/telemetry: every array that streamed (leader's view).
func (c *Collector) telemetryStatus(w http.ResponseWriter, r *http.Request) {
	if p := c.leaderProxy(r); p != nil {
		p.ServeHTTP(w, r)
		return
	}
	var buf bytes.Buffer
	json.NewEncoder(&buf).Encode(map[string]any{"on": c.tel != nil, "listen": c.cfg.Collector.Telemetry.Listen, "arrays": c.tel.All()})
	w.Header().Set("Content-Type", "application/json")
	w.Write(buf.Bytes())
}
