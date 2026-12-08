package collector

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

func TestCollectorDualWrite(t *testing.T) {
	var mu sync.Mutex
	var got, path string
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zr, _ := gzip.NewReader(r.Body)
		b, _ := io.ReadAll(zr)
		mu.Lock()
		got, path = got+string(b), r.URL.Path
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ext.Close()
	cfg := &config.Config{Metrics: config.MetricsLive{URL: ext.URL}}
	prim := &memSink{}
	c, err := New(cfg, prim)
	if err != nil {
		t.Fatal(err)
	}
	s := []metrics.Sample{metrics.NewSample("sanset_x", 2, time.UnixMilli(7000))}
	if err := c.sink.Write(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		mu.Lock()
		done := got != ""
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if got != "sanset_x 2 7000\n" || path != "/api/v1/import/prometheus" {
		t.Fatalf("external got %q at %s", got, path)
	}
	mu.Unlock()
	if len(prim.s) != 1 {
		t.Fatalf("built-in got %d", len(prim.s))
	}
	// Back to built-in only, live.
	c.Reload(&config.Config{})
	if c.live.tee.Extra() != "" {
		t.Fatal("extra kept")
	}
}

func TestCollectorHarvestScrapeAndRead(t *testing.T) {
	var calls []string
	var mu sync.Mutex
	exp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		io.WriteString(w, "# TYPE lun_labels gauge\nlun_labels{cluster=\"c1\",lun=\"l1\"} 1\n")
	}))
	defer exp.Close()
	host := strings.TrimPrefix(exp.URL, "http://")
	prim := &memSink{}
	c, _ := New(&config.Config{}, prim)
	job := c.harvestScrapeJob(exp.Client())
	if err := job(context.Background(), time.Unix(600, 0)); err != nil || len(prim.s) != 0 {
		t.Fatalf("no exporters: %v %d", err, len(prim.s))
	}
	c.Reload(&config.Config{Metrics: config.MetricsLive{Harvest: config.HarvestLive{Exporters: []string{host}}}})
	if err := job(context.Background(), time.Unix(600, 0)); err != nil {
		t.Fatal(err)
	}
	if len(prim.s) != 1 || prim.s[0].Key() != `lun_labels{cluster="c1",instance="`+host+`",job="harvest",lun="l1"}` || prim.s[0].Time.Unix() != 600 {
		t.Fatalf("scraped: %+v", prim.s)
	}
	if len(calls) != 1 || calls[0] != "GET /metrics" {
		t.Fatalf("calls %v", calls)
	}
	// All exporters down: an error, so the breaker backs off.
	c.Reload(&config.Config{Metrics: config.MetricsLive{Harvest: config.HarvestLive{Exporters: []string{"127.0.0.1:1"}}}})
	if err := job(context.Background(), time.Unix(660, 0)); err == nil {
		t.Fatal("want error")
	}
	// Harvest database URL: the collector's Harvest reads go there, others stay.
	c.Reload(&config.Config{Metrics: config.MetricsLive{Harvest: config.HarvestLive{URL: "http://harvest-vm:8428"}}})
	if q := c.live.routes.Pick("max(last_over_time(lun_labels[2h]))"); q == nil || q.URL != "http://harvest-vm:8428" {
		t.Fatalf("harvest route %+v", q)
	}
	if c.live.routes.Pick("sanset_pull_calls") != nil {
		t.Fatal("own metrics routed away")
	}
}
