package collector

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
)

// Source answer drift (docs/drift.md): one cycle an hour per source runs
// with a probe.DriftSentinel on its context. It reads only the answers the
// cycle asks for anyway (no extra call), at most 1 MiB of each.

const driftMetric = "sanset_source_field_drift"

var (
	driftMu     sync.Mutex
	driftSeries = map[string]map[string]bool{} // source/instance -> exported series names
)

// driftWatch wraps a source job with the sentinel.
func (c *Collector) driftWatch(src config.Source, job func(context.Context, time.Time) error) func(context.Context, time.Time) error {
	d := probe.NewDriftSentinel(src, c.cfg.Collector.InventoryDir)
	if e := c.cfg.Collector.DriftEvery.Duration; e > 0 {
		d.Every = e
	}
	exportDrift(src.Type, src.Name, d.Open())
	return func(ctx context.Context, now time.Time) error {
		if !d.Begin(now) {
			return job(ctx, now)
		}
		err := job(httpx.WithObserver(ctx, d), now)
		exportDrift(src.Type, src.Name, d.End(time.Now(), err == nil))
		return err
	}
}

// exportDrift publishes each open change as
// sanset_source_field_drift{source,instance,call,field,change,used} = first
// seen (unix), and drops the series of closed ones.
func exportDrift(source, instance string, open []probe.DriftChange) {
	driftMu.Lock()
	defer driftMu.Unlock()
	k := source + "/" + instance
	now := map[string]bool{}
	for _, ch := range open {
		name := fmt.Sprintf(driftMetric+`{source=%q,instance=%q,call=%q,field=%q,change=%q,used=%q,detail=%q}`,
			source, instance, ch.Call, ch.Field, ch.Change, strconv.FormatBool(ch.Used), ch.Detail)
		metrics.Gauge(name, float64(ch.Since))
		now[name] = true
	}
	for name := range driftSeries[k] {
		if !now[name] {
			metrics.Self.UnregisterMetric(name)
		}
	}
	driftSeries[k] = now
}
