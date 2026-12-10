package collector

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/fingerprint"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// Workload fingerprints (docs/fingerprints.md): every 15 minutes the job
// reads from VictoriaMetrics what the compact history does not have yet
// (normally the last hour; after a restart or a failover what was missed, at
// most 5 weeks), and once an hour it runs the analysis, saves the history and
// the report beside topology.db, and writes the state series. The api
// replicas read the report and object details from /fingerprints.json and
// /fingerprints/object (leader only, like /brain.json).

// fpStorePath is where the history is kept between restarts.
func (c *Collector) fpStorePath() string {
	d := c.cfg.Collector.InventoryDir
	if d == "" {
		d = filepath.Dir(c.cfg.Collector.TopologyPath)
	}
	return filepath.Join(d, "fingerprints.store")
}

// fpEngine is the collector's engine (made once; the handler serves it).
func (c *Collector) fpEngine() *fingerprint.Engine {
	c.fpOnce.Do(func() {
		c.fp = fingerprint.NewEngine(api.FingerprintParams(c.cfg.Collector.Fingerprints))
	})
	return c.fp
}

// fpState is the job's state across runs.
type fpState struct {
	once  sync.Once
	store *fingerprint.Store
	ran   time.Time // hour of the last analysis
}

func (c *Collector) fingerprintJob(q *metrics.VMClient) sched.Job {
	st := &fpState{}
	cfg := c.cfg.Collector.Fingerprints
	var kinds map[string]bool
	if len(cfg.Kinds) > 0 {
		kinds = map[string]bool{}
		for _, k := range cfg.Kinds {
			kinds[k] = true
		}
	}
	e := c.fpEngine()
	return func(ctx context.Context, now time.Time) error {
		st.once.Do(func() {
			s, err := fingerprint.Load(c.fpStorePath())
			if err != nil {
				slog.Warn("fingerprints: history not read, starting empty", "err", err)
			}
			st.store = s
		})
		t0 := time.Now()
		fs, err := api.FingerprintFill(ctx, q, st.store, now, kinds)
		metrics.Gauge("sanset_fingerprint_fill_seconds", time.Since(t0).Seconds())
		metrics.Gauge("sanset_fingerprint_fill_points", float64(fs.Points))
		if err != nil {
			slog.Warn("fingerprints: fill", "err", err) // the next run reads the rest
		}
		h := now.Truncate(time.Hour)
		if h.Equal(st.ran) && e.Report() != nil {
			return err
		}
		st.store.Prune(now)
		rep := e.Run(st.store, now)
		st.ran = h
		metrics.Gauge("sanset_fingerprint_objects", float64(rep.Objects))
		metrics.Gauge("sanset_fingerprint_learning", float64(rep.Learning))
		metrics.Gauge("sanset_fingerprint_changed", float64(rep.Changed))
		metrics.Gauge("sanset_fingerprint_run_seconds", float64(rep.RunMs)/1000)
		metrics.Gauge("sanset_fingerprint_store_bytes", float64(st.store.Bytes()))
		if serr := st.store.Save(c.fpStorePath()); serr != nil {
			slog.Warn("fingerprints: history not saved", "err", serr)
		}
		ss := api.FingerprintSamples(rep, now)
		if len(ss) > 0 {
			if werr := c.sink.Write(ctx, ss); werr != nil {
				return werr
			}
			c.lv.ObserveStateFor(ss, 75*time.Minute)
		}
		return err
	}
}
