package metrics

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// Tee writes to the primary sink (vmagent, built-in VictoriaMetrics) and,
// best effort, to an extra one set at run time (an external VictoriaMetrics
// chosen on the Settings screen). The extra write never slows or fails the
// primary: batches wait in a small queue, the oldest is dropped when it is
// full, and the 5-minute re-emit fills what was dropped.
type Tee struct {
	Primary Sink
	extra   atomic.Pointer[asyncSink]
}

// Write sends to the primary and queues a copy for the extra target.
func (t *Tee) Write(ctx context.Context, s []Sample) error {
	if a := t.extra.Load(); a != nil && len(s) > 0 {
		a.push(append([]Sample(nil), s...))
	}
	return t.Primary.Write(ctx, s)
}

// SetExtra changes the extra target; nil stops it. The old one drains no more.
func (t *Tee) SetExtra(s Sink, name string) {
	var a *asyncSink
	if s != nil {
		a = newAsync(s, name, 64)
	}
	if old := t.extra.Swap(a); old != nil {
		old.stop()
	}
}

// Extra is the extra target's name, "" when none.
func (t *Tee) Extra() string {
	if a := t.extra.Load(); a != nil {
		return a.name
	}
	return ""
}

type asyncSink struct {
	sink  Sink
	name  string
	q     chan []Sample
	done  chan struct{}
	once  sync.Once
	drops atomic.Int64
}

func newAsync(s Sink, name string, depth int) *asyncSink {
	a := &asyncSink{sink: s, name: name, q: make(chan []Sample, depth), done: make(chan struct{})}
	go a.run()
	return a
}

func (a *asyncSink) push(b []Sample) {
	for {
		select {
		case a.q <- b:
			return
		default:
		}
		select { // full: drop the oldest batch, re-emit covers it
		case <-a.q:
			a.drops.Add(1)
			Self.GetOrCreateCounter(fmt.Sprintf(`sanset_extra_write_dropped_total{target=%q}`, a.name)).Inc()
		default:
		}
	}
}

// teeLogEvery is how often a failing extra target is logged again: one
// line per failed batch (dozens a minute while it is down) buried the log.
var teeLogEvery = time.Minute

func (a *asyncSink) run() {
	var failing int       // failed batches since the last log line
	var lastLog time.Time // of a failure
	for {
		select {
		case <-a.done:
			return
		case b := <-a.q:
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			err := a.sink.Write(ctx, b) // Writer retries 4 times
			cancel()
			if err != nil {
				Self.GetOrCreateCounter(fmt.Sprintf(`sanset_extra_write_errors_total{target=%q}`, a.name)).Inc()
				failing++
				if time.Since(lastLog) >= teeLogEvery {
					slog.Warn("external VictoriaMetrics write", "target", a.name, "failed_batches", failing,
						"dropped_batches", a.drops.Load(), "err", err)
					failing, lastLog = 0, time.Now()
				}
				continue
			}
			Gauge(fmt.Sprintf(`sanset_extra_write_last_success_timestamp{target=%q}`, a.name), float64(time.Now().Unix()))
			if !lastLog.IsZero() {
				slog.Info("external VictoriaMetrics write works again", "target", a.name, "failed_batches_since_last_log", failing)
				failing, lastLog = 0, time.Time{}
			}
		}
	}
}

func (a *asyncSink) stop() { a.once.Do(func() { close(a.done) }) }

// NewExternalWriter writes to an external VictoriaMetrics' import endpoint
// (WriteBase(base) + /api/v1/import/prometheus) with the read credentials of r.
func NewExternalWriter(base, writeURL string, r config.MetricsRead) (*Writer, error) {
	w := &Writer{URL: WriteTarget(base, writeURL) + "/api/v1/import/prometheus"}
	if writeURL == "" && WriteBase(base) != strings.TrimRight(base, "/") {
		// A cluster read URL with no write_url: vminsert is assumed on the
		// same host and port (a vmauth does that). Say what to do if not.
		w.Hint = " (a cluster read URL: if vminsert is on another host or port, set write_url, e.g. http://vminsert:8480)"
	}
	hc, auth, err := httpFor(base, r)
	if err != nil {
		return nil, err
	}
	w.Client, w.Auth = hc, auth
	if w.Client == nil {
		w.Client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil}}
	}
	return w, nil
}

// httpFor builds TLS and auth for a URL; a nil client means the default.
func httpFor(u string, r config.MetricsRead) (*http.Client, func(*http.Request), error) {
	var hc *http.Client
	if r.CAFile != "" || r.InsecureSkipVerify || strings.HasPrefix(u, "https://") {
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: r.InsecureSkipVerify}
		if r.CAFile != "" {
			pem, err := os.ReadFile(r.CAFile)
			if err != nil {
				return nil, nil, fmt.Errorf("metrics: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, nil, fmt.Errorf("metrics: no certificates in %s", r.CAFile)
			}
			tlsCfg.RootCAs = pool
		}
		hc = &http.Client{Transport: &http.Transport{Proxy: nil, TLSClientConfig: tlsCfg}}
	}
	var auth func(*http.Request)
	if r.BearerTokenFile != "" {
		f := r.BearerTokenFile
		auth = func(req *http.Request) { // read each call: a rotated Secret applies at once
			tok, _ := os.ReadFile(f)
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
		}
	} else if r.Username != "" || r.PasswordFile != "" {
		user, f := r.Username, r.PasswordFile
		auth = func(req *http.Request) {
			pw, _ := os.ReadFile(f)
			req.SetBasicAuth(user, strings.TrimRight(string(pw), "\r\n"))
		}
	}
	return hc, auth, nil
}

// WriteExtra queues samples for the extra target only (nothing when none is set).
func (t *Tee) WriteExtra(s []Sample) {
	if a := t.extra.Load(); a != nil && len(s) > 0 {
		a.push(s)
	}
}

// WriteBase is where writes go for a metrics URL that also takes queries.
// A VictoriaMetrics cluster reads on /select/<tenant>/prometheus and writes
// on /insert/<tenant>/prometheus (docs.victoriametrics.com, cluster "URL
// format"); behind a vmauth that routes both by path, one URL typed on the
// Settings screen serves both. Appending the import path to the /select/
// URL was refused by vmselect with 400 "unsupported path requested".
// Any other URL is returned as is (without a trailing slash).
func WriteBase(base string) string {
	base = strings.TrimRight(base, "/")
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	parts := strings.Split(u.Path, "/") // .../select/<tenant>/prometheus
	if n := len(parts); n >= 4 && parts[n-3] == "select" && parts[n-2] != "" && parts[n-1] == "prometheus" {
		parts[n-3] = "insert"
		u.Path = strings.Join(parts, "/")
		return u.String()
	}
	return base
}

// WriteTarget is where writes go: write (the optional write_url) when set,
// else WriteBase(read). A write URL with no path takes the tenant from a
// /select/<tenant>/prometheus read URL: http://vminsert:8480 with
// http://vmselect:8481/select/0/prometheus writes on
// http://vminsert:8480/insert/0/prometheus. A write URL with a path, or a
// read URL without a tenant, is used as typed (a /select/ one is converted).
func WriteTarget(read, write string) string {
	write = strings.TrimRight(write, "/")
	if write == "" {
		return WriteBase(read)
	}
	wu, err := url.Parse(write)
	if err != nil || (wu.Path != "" && wu.Path != "/") {
		return WriteBase(write)
	}
	rb := WriteBase(read)
	ru, err := url.Parse(rb)
	if err != nil || rb == strings.TrimRight(read, "/") {
		return write // no tenant to copy: the typed URL as is
	}
	wu.Path = ru.Path
	return wu.String()
}
