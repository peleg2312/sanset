package aria

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Collector runs the 5-minute Aria cycle. Not safe for concurrent cycles;
// the scheduler never overlaps them.
type Collector struct {
	c         *Client
	MaxRefill time.Duration // how far back a refill may reach, default 24h
	// RefillStep caps the window one cycle asks for, default 30m. A refill of
	// a day for 18k VMs in one cycle is ~40M samples (over 10 GB) and ran the
	// collector out of memory in the full-scale simulation; a 1-hour step
	// peaked at 700 MB per Aria, 30 minutes at about 350 MB. A day is caught
	// up in about four hours of normal cycles.
	RefillStep time.Duration
	// VCNames returns the kuparashit vCenter names (the topology's), which
	// each VM's Aria vCenter is matched to; nil leaves every vc empty unless
	// aria.vcenters maps it.
	VCNames func() []string

	res      []Resource
	byID     map[string]Resource
	resAt    time.Time
	adapters []Resource        // vCenter adapter instances, listed with the resources
	vcKey    string            // the names and adapters vcOf was built from
	vcOf     map[string]string // lower-case VMEntityVCID -> kuparashit vCenter name
	lastEnd  time.Time         // newest source timestamp stored so far
	refill   atomic.Pointer[time.Time]
}

// NewCollector wraps a client.
func NewCollector(c *Client) *Collector {
	return &Collector{c: c, MaxRefill: 24 * time.Hour, RefillStep: 30 * time.Minute}
}

// RefillFrom asks the next cycle to pull again from t (the gap checker
// found missing buckets). Safe to call from any goroutine.
func (col *Collector) RefillFrom(t time.Time) { col.refill.Store(&t) }

// Result of one cycle.
type Result struct {
	Samples []metrics.Sample // performance, source timestamps
	State   []metrics.Sample // inventory counts
	Pull    metrics.PullResult
}

// Cycle pulls everything from the last stored sample to now.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := col.c.src
	c0 := col.c.http.Stats()
	t0 := time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeAria, Instance: src.Name}}
	finish := func(err error) (Result, error) {
		c1 := col.c.http.Stats()
		r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
		if !col.lastEnd.IsZero() {
			r.Pull.Lag = now.Sub(col.lastEnd)
		}
		return r, err
	}

	if err := col.c.Login(ctx); err != nil {
		return finish(err)
	}
	defer col.c.Logout(context.WithoutCancel(ctx))

	// Resource IDs are cached for an hour; the 5-minute cycle only asks for numbers.
	if col.res == nil || now.Sub(col.resAt) >= time.Hour {
		res, total, err := col.c.ListResources(ctx)
		if err != nil && col.res == nil {
			return finish(fmt.Errorf("list resources: %w", err))
		}
		if err == nil && len(res) == total {
			col.res, col.resAt = res, now
			col.byID = make(map[string]Resource, len(res))
			for _, x := range res {
				col.byID[x.ID] = x
			}
			// One more short list per hour: which vCenter each VCID is.
			if ad, err := col.c.ListAdapters(ctx); err != nil {
				slog.Warn("aria: vCenter adapter instances", "instance", src.Name, "err", err)
			} else {
				col.adapters = ad
			}
			col.mapVCenters()
			col.logUnmapped()
		}
	}
	col.mapVCenters() // the vCenter names may have arrived since (first topology build)
	r.State = append(r.State, metrics.NewSample("sanset_aria_resources", float64(len(col.res)), now,
		metrics.L("instance", src.Name), metrics.L("kind", src.Aria.ResourceKind)))

	if t := col.refill.Swap(nil); t != nil && (col.lastEnd.IsZero() || t.Before(col.lastEnd)) {
		col.lastEnd = *t
	}
	// Window: from the newest stored sample (refill after an outage), capped.
	// It overlaps one interval because resources publish at slightly different
	// times; VictoriaMetrics stores a repeated (series, timestamp) once.
	begin := col.lastEnd.Add(-src.Interval.Duration)
	if col.lastEnd.IsZero() {
		begin = now.Add(-2 * src.Interval.Duration)
	}
	if floor := now.Add(-col.MaxRefill); begin.Before(floor) {
		begin = floor
	}

	end := now
	if col.RefillStep > 0 && end.Sub(begin) > col.RefillStep {
		end = begin.Add(col.RefillStep) // catching up: one step per cycle
	}

	ids := make([]string, len(col.res))
	for i, x := range col.res {
		ids[i] = x.ID
	}
	samples, missing, done, total, err := col.fetch(ctx, ids, begin, end)
	// No-gap rule 4: re-fetch resources that came back empty, once.
	if err == nil && len(missing) > 0 {
		more, still, _, _, err2 := col.fetch(ctx, missing, begin, end)
		samples = append(samples, more...)
		missing, err = still, err2
	}
	r.Pull.Progress = float64(done) / float64(max(total, 1))
	r.Pull.Objects = len(ids) - len(missing)
	r.State = append(r.State, metrics.NewSample("sanset_pull_missing_objects", float64(len(missing)), now,
		metrics.L("source", config.TypeAria), metrics.L("instance", src.Name)))

	for _, s := range samples {
		res := col.byID[s.ResourceID]
		r.Samples = append(r.Samples, metrics.NewSample(MetricName(s.Key), s.Value, s.Time,
			metrics.L("vm", res.Name), metrics.L("vc", col.VC(res)), metrics.L("aria_id", s.ResourceID), metrics.L("instance", src.Name)))
		if s.Time.After(col.lastEnd) && err == nil {
			col.lastEnd = s.Time
		}
	}
	// A catch-up step moves on even if Aria had nothing in it (it may not
	// keep 5-minute data that far back), or the refill would never finish.
	if err == nil && end.Before(now) && end.After(col.lastEnd) {
		col.lastEnd = end
	}
	// Only advance the window when every batch succeeded; otherwise the next
	// cycle asks again from the same point and refills.
	return finish(err)
}

// VC is the kuparashit vCenter name of a VM resource, "" when unknown.
func (col *Collector) VC(r Resource) string {
	return col.vcOf[strings.ToLower(r.VCID)]
}

// mapVCenters rebuilds VCID -> vCenter name when the names or adapters changed.
func (col *Collector) mapVCenters() {
	var names []string
	if col.VCNames != nil {
		names = col.VCNames()
	}
	var b strings.Builder
	for _, n := range names {
		b.WriteString(n + "\x00")
	}
	for _, a := range col.adapters {
		b.WriteString(a.VCID + "\x01" + a.VCURL + "\x01" + a.Name + "\x00")
	}
	if b.String() == col.vcKey && col.vcOf != nil {
		return
	}
	col.vcKey = b.String()
	col.vcOf = MapVCenters(col.adapters, names, col.c.src.Aria.VCenters)
}

// logUnmapped says, once per resource list (hourly), how many VMs have no
// vCenter: their samples carry vc="" and the API matches them by name only
// where that name is unique.
func (col *Collector) logUnmapped() {
	var none int
	ids := map[string]bool{}
	for _, x := range col.res {
		if col.VC(x) == "" {
			none++
			ids[x.VCID] = true
		}
	}
	if none == 0 {
		return
	}
	var unknown []string
	for id := range ids {
		unknown = append(unknown, id)
	}
	sort.Strings(unknown)
	slog.Warn("aria: VMs without a vCenter (map them with aria.vcenters)", "instance", col.c.src.Name,
		"vms", none, "of", len(col.res), "adapters", len(col.adapters), "vcids", strings.Join(unknown, ","))
}

// fetch runs batches in parallel up to the session budget.
func (col *Collector) fetch(ctx context.Context, ids []string, begin, end time.Time) (all []Sample, missing []string, done, total int, err error) {
	batches := chunk(ids, col.c.src.Aria.BatchSize)
	total = len(batches)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, col.c.src.Budget.MaxSessions)
	for _, b := range batches {
		wg.Add(1)
		sem <- struct{}{}
		go func(b []string) {
			defer wg.Done()
			defer func() { <-sem }()
			samples, seen, e := col.c.QueryStats(ctx, b, begin, end)
			mu.Lock()
			defer mu.Unlock()
			if e != nil {
				if err == nil {
					err = e
				}
				return
			}
			done++
			all = append(all, samples...)
			for _, id := range b {
				if !seen[id] {
					missing = append(missing, id)
				}
			}
		}(b)
	}
	wg.Wait()
	return all, missing, done, total, err
}

// knownNames maps the default stat keys to stable metric names.
var knownNames = map[string]string{
	"virtualDisk|totalReadLatency_average":    "sanset_vm_read_latency_ms",
	"virtualDisk|totalWriteLatency_average":   "sanset_vm_write_latency_ms",
	"virtualDisk|readLatency_peak":            "sanset_vm_read_latency_peak_ms",
	"virtualDisk|writeLatency_peak":           "sanset_vm_write_latency_peak_ms",
	"virtualDisk|numberReadAveraged_average":  "sanset_vm_read_iops",
	"virtualDisk|numberWriteAveraged_average": "sanset_vm_write_iops",
	"virtualDisk|read_average":                "sanset_vm_read_kbps",
	"virtualDisk|write_average":               "sanset_vm_write_kbps",
	"virtualDisk|vDiskOIO":                    "sanset_vm_outstanding_io",
	"cpu|readyPct":                            "sanset_vm_cpu_ready_pct",
}

// MetricName gives the Prometheus name for an Aria stat key.
func MetricName(key string) string {
	if n, ok := knownNames[key]; ok {
		return n
	}
	var b strings.Builder
	b.WriteString("sanset_aria_")
	for _, r := range strings.ToLower(key) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
