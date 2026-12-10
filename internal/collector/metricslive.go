package collector

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// liveMetrics follows the Settings screen's metrics section without a
// restart: an external VictoriaMetrics gets a copy of every write (the
// built-in keeps getting them), Harvest's own database answers the
// collector's Harvest reads, and listed Harvest exporters are scraped here.
type liveMetrics struct {
	tee    *metrics.Tee
	routes *metrics.Routes

	mu    sync.Mutex
	cur   *config.MetricsLive
	stamp string // its CA files when applied (config.FileStamp)
}

func (c *Collector) applyMetrics(n *config.Config) {
	metrics.SetNetAppExclude(n.NetAppExclude)                     // Settings > NetApp: before any Harvest read
	metrics.SetNetAppSites(metrics.SiteNames(n.Sites, n.Sources)) // same cluster name at two sites (netappsites.go)
	// NetApp clusters read directly (netappdirect.go)
	metrics.SetNetAppDirect(config.HasType(n.Sources, config.TypeONTAPRest))
	l := &c.live
	l.mu.Lock()
	defer l.mu.Unlock()
	m := n.Metrics
	stamp := config.FileStamp(m) // a rotated CA file builds the clients again
	if l.cur != nil && reflect.DeepEqual(*l.cur, m) && l.stamp == stamp {
		return
	}
	l.cur, l.stamp = &m, stamp
	dir := n.API.Settings.SecretsDir
	if m.URL == "" {
		l.tee.SetExtra(nil, "")
	} else if w, err := metrics.NewExternalWriter(m.URL, m.WriteURL, m.Read(dir)); err != nil {
		slog.Error("external VictoriaMetrics: no writes", "url", m.URL, "err", err)
		l.tee.SetExtra(nil, "")
	} else {
		l.tee.SetExtra(w, m.URL)
		slog.Info("writing also to an external VictoriaMetrics", "url", m.URL)
	}
	var hq *metrics.VMClient
	if u := m.Harvest.URL; u != "" {
		q, err := metrics.NewVMClient(u, m.Harvest.Read(dir))
		if err != nil {
			slog.Error("harvest database: not read", "url", u, "err", err)
		} else {
			q.MaxConcurrent = metrics.ExternalMaxConcurrentQueries
			hq = q
			slog.Info("reading Harvest from its own database, read only", "url", u)
		}
	}
	l.routes.Set(nil, hq) // the collector reads its own writes from the built-in
}

func (c *Collector) harvestExporters() []string {
	c.live.mu.Lock()
	defer c.live.mu.Unlock()
	if c.live.cur == nil {
		return nil
	}
	return c.live.cur.Harvest.Exporters
}

// exporterClient: plain http to the exporters, keep-alive, no proxy.
var exporterClient = &http.Client{Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 2, IdleConnTimeout: 2 * time.Minute}}

// harvestScrapeJob reads each Harvest exporter set on the Settings screen
// (GET /metrics only, two at a time) and pushes the samples. It runs every
// minute; with no exporters set it does nothing.
func (c *Collector) harvestScrapeJob(hc *http.Client) func(ctx context.Context, now time.Time) error {
	return func(ctx context.Context, now time.Time) error {
		targets := c.harvestExporters()
		if len(targets) == 0 {
			return nil
		}
		sem := make(chan struct{}, 2)
		var wg sync.WaitGroup
		var mu sync.Mutex
		var errs []error
		for _, t := range targets {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer logx.Recover("metricslive:92")
				defer wg.Done()
				defer func() { <-sem }()
				t0 := time.Now()
				s, n, err := metrics.ScrapeExporter(ctx, hc, t, now)
				if bl := (*metrics.BadLines)(nil); errors.As(err, &bl) {
					// A few unreadable lines: the rest is pushed (sansim -fault ontap-bad-line).
					sources.Problem("ontap", t, "harvest_bad_lines", bl.Error())
					err = nil
				}
				if err == nil {
					err = c.sink.Write(ctx, s)
				}
				metrics.RecordPull(metrics.PullResult{Source: "harvest-exporter", Instance: t, Duration: time.Since(t0),
					Objects: len(s), Bytes: n, Calls: 1, Progress: 1, OK: err == nil, Interval: time.Minute})
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if len(errs) == len(targets) {
			return errors.Join(errs...) // all down: the breaker backs off
		}
		for _, err := range errs {
			slog.Warn("harvest exporter", "err", err)
		}
		return nil
	}
}
