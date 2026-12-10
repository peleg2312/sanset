package ontaprest

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// Auto is one NetApp source: an address and an account. On its first cycle
// (and after a failed one, at most every 10 minutes, and once a day) it finds
// out what the address is (Detect) and reads it that way: a cluster directly,
// every cluster of a Unified Manager through its gateway, a Console agent's
// volumes, or a Harvest exporter's /metrics. Nothing to choose in Settings.
type Auto struct {
	src       config.Source
	transport http.RoundTripper

	mu    sync.Mutex
	det   Detected
	detAt time.Time
	err   error // last cycle's error

	direct  *Collector
	um      *umCollector
	console *consoleCollector
	harvest *http.Client
	clock   func() time.Time // tests: a fake cluster's clock
}

// SetClock replaces the clients' clock (tests).
func (a *Auto) SetClock(now func() time.Time) { a.clock = now }

// NewAuto makes the source's reader; it asks nothing until the first cycle.
func NewAuto(src config.Source, transport http.RoundTripper) *Auto {
	return &Auto{src: src, transport: transport}
}

// redetectAfterError / redetectEvery: when the address is asked again what it is.
const (
	redetectAfterError = 10 * time.Minute
	redetectEvery      = 24 * time.Hour
)

// Detected says what the address was found to be (zero before the first cycle).
func (a *Auto) Detected() Detected {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.det
}

// Clusters is what each cluster behind the address gets (Unified Manager and
// Console; one row for a cluster read directly).
func (a *Auto) Clusters() []UMCluster {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.um != nil:
		return append([]UMCluster(nil), a.um.Status...)
	case a.console != nil:
		return append([]UMCluster(nil), a.console.Status...)
	case a.direct != nil && a.direct.Inventory() != nil:
		st := UMCluster{Name: a.direct.Inventory().Cluster, Version: a.direct.Inventory().Version, State: "read", Why: "read directly"}
		if a.direct.Excluded {
			st.State, st.Why = "excluded", "left out on Settings > NetApp: not polled"
		}
		return []UMCluster{st}
	}
	return nil
}

// Cycle reads the address the way it was found to need.
func (a *Auto) Cycle(ctx context.Context, now time.Time) (Result, error) {
	a.mu.Lock()
	need := a.det.Kind == "" || (a.err != nil && now.Sub(a.detAt) >= redetectAfterError) || now.Sub(a.detAt) >= redetectEvery
	a.mu.Unlock()
	if need {
		c0 := time.Now()
		d, err := Detect(ctx, a.src, a.transport)
		if err != nil {
			a.mu.Lock()
			a.err, a.detAt = err, now
			known := a.det.Kind != ""
			a.mu.Unlock()
			if !known {
				r := Result{Pull: metrics.PullResult{Source: Source, Instance: a.src.Name, Interval: a.src.Interval.Duration, Duration: time.Since(c0)}}
				return r, err
			}
			// Keep reading the way it was found before (a passing outage).
		} else {
			a.setKind(d, now)
		}
	}
	a.mu.Lock()
	kind := a.det.Kind
	a.mu.Unlock()
	var r Result
	var err error
	switch kind {
	case KindAIQUM:
		r, err = a.um.Cycle(ctx, now)
	case KindConsole:
		r, err = a.console.Cycle(ctx, now)
	case KindHarvest:
		r, err = a.scrape(ctx, now)
	default:
		r, err = a.direct.Cycle(ctx, now)
	}
	a.mu.Lock()
	a.err = err
	a.mu.Unlock()
	r.State = append(r.State, a.statusSamples(now)...)
	return r, err
}

// statusSamples say what the address is and what each cluster behind it
// gets (Settings > NetApp reads them: the API pods do not share the
// collector's memory).
func (a *Auto) statusSamples(at time.Time) []metrics.Sample {
	d := a.Detected()
	inst := a.src.Name
	out := []metrics.Sample{metrics.NewSample("sanset_netapp_address_info", 1, at,
		metrics.L("instance", inst), metrics.L("kind", d.Kind), metrics.L("version", d.Version), metrics.L("url", a.src.URL))}
	for _, c := range a.Clusters() {
		out = append(out, metrics.NewSample("sanset_netapp_cluster_state", 1, at,
			metrics.L("instance", inst), metrics.L("kind", d.Kind), metrics.L("cluster", c.Name), metrics.L("state", c.State), metrics.L("why", c.Why)))
	}
	return out
}

func (a *Auto) setKind(d Detected, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	same := a.det.Kind == d.Kind
	a.det, a.detAt, a.err = d, now, nil
	metrics.SourceInfo(Source, a.src.Name, KindName(d.Kind)+" "+d.Version)
	if same {
		return
	}
	slog.Info("ontap-rest: address found to be "+KindName(d.Kind), "instance", a.src.Name, "version", d.Version, "how", d.Why)
	a.direct, a.um, a.console, a.harvest = nil, nil, nil, nil
	switch d.Kind {
	case KindAIQUM:
		c, err := newKind(a.src, a.transport, KindAIQUM)
		if err == nil {
			if a.clock != nil {
				c.SetClock(a.clock)
			}
			a.um = newUM(c)
			return
		}
	case KindConsole:
		c, err := newKind(a.src, a.transport, KindConsole)
		if err == nil {
			a.console = newConsole(c)
			return
		}
	case KindHarvest:
		a.harvest = plainHTTP(a.src, a.transport)
		return
	}
	a.det.Kind = KindONTAP
	if c, err := newKind(a.src, a.transport, KindONTAP); err == nil {
		if a.clock != nil {
			c.SetClock(a.clock)
		}
		a.direct = NewCollector(c)
	}
}

// scrape reads a Harvest exporter found at the address: its series go in as
// Harvest's own (no sanset_source), less excluded clusters and SVMs.
func (a *Auto) scrape(ctx context.Context, now time.Time) (Result, error) {
	t0 := time.Now()
	r := Result{Pull: metrics.PullResult{Source: Source, Instance: a.src.Name, Interval: a.src.Interval.Duration}}
	ss, n, err := metrics.ScrapeExporter(ctx, a.harvest, a.src.URL, now)
	if bl := (*metrics.BadLines)(nil); errorsAs(err, &bl) {
		sources.Problem("ontap", a.src.URL, "harvest_bad_lines", bl.Error())
		err = nil
	}
	r.Samples = retag(ss, ViaDirect) // only drops the excluded: Harvest series carry no sanset_source
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.Objects = time.Since(t0), 1, n, len(r.Samples)
	r.Pull.OK, r.Pull.Progress, r.Newest = err == nil, 1, now
	if err != nil {
		r.Pull.Warn = httpx.ErrDetail(err)
	}
	return r, err
}
