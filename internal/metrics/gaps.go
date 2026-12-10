package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// GapCheck watches one source instance: how many series of one
// representative metric have a sample in each interval bucket.
type GapCheck struct {
	Source, Instance string
	// Metric is a metric the source writes for every object each interval
	// (e.g. sanset_vm_read_latency_ms for Aria).
	Metric string
	// By, when set, counts objects by this label instead of series, so an
	// object whose other labels change (Aria VMs gaining vc) is counted once
	// in the bucket where both label sets were written.
	By string
	// Refill, when set, asks the source's collector to pull again from
	// this time on its next cycle (sources that keep history).
	Refill func(from time.Time)
}

// GapChecker is no-gap rule 5: every interval it compares the samples
// stored per bucket against the expected count, flags short buckets, and
// triggers a refill or leaves an alertable metric.
type GapChecker struct {
	Q        *VMClient
	Checks   []GapCheck
	Interval time.Duration // bucket size, default 5m
	Lookback time.Duration // how far back to look, default 6h
	// Settle skips the newest buckets, which sources fill late. Default 2 intervals.
	Settle time.Duration
	// MinCoverage below which a bucket is a gap. Default 0.95.
	MinCoverage float64

	// Mem remembers which gaps were asked for and logged. Share one across
	// config reloads (a reload builds a new checker) so a permanent hole is
	// not asked for again after every reload. Nil: the checker keeps its own.
	Mem *GapMemory
}

// GapMemory is what a GapChecker remembers between runs.
type GapMemory struct {
	mu sync.Mutex
	// asked: per instance, gap buckets already handed to Refill. A bucket that
	// stays short after its refill is beyond the source's history: it is
	// reported, never re-requested, so a permanent hole cannot cause a refill
	// storm against the source.
	asked map[string]map[int64]bool
	// logged: per instance, gap buckets already logged. Old gaps that cannot
	// be refilled (MDS, PowerFlex: cumulative counters) are logged once.
	logged map[string]map[int64]bool
}

// recentBuckets is how many of the newest non-empty buckets the expected
// count is the median of.
const recentBuckets = 12

// GapResult is one check's outcome.
type GapResult struct {
	Source, Instance string
	Expected         int         // median series count of the newest non-empty buckets
	Gaps             []time.Time // bucket starts below MinCoverage, oldest first
	Latest           float64     // coverage of the newest settled bucket
	Refilled         time.Time   // refill requested from here (zero: none)
	Err              error
}

// firstNew marks gaps as asked and returns the earliest one not asked before.
func (g *GapChecker) firstNew(instance string, gaps []time.Time, horizon time.Time) (time.Time, bool) {
	m := g.Mem
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.asked == nil {
		m.asked = map[string]map[int64]bool{}
	}
	return markNew(m.asked, instance, gaps, horizon)
}

func (g *GapChecker) newlyLogged(instance string, gaps []time.Time, horizon time.Time) (time.Time, bool) {
	m := g.Mem
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.logged == nil {
		m.logged = map[string]map[int64]bool{}
	}
	return markNew(m.logged, instance, gaps, horizon)
}

// expected is the median count of the newest non-empty buckets. Not the
// maximum of the lookback: after VMs are retired every later bucket would
// be "short" for a day.
func expected(got map[int64]float64) int {
	ends := make([]int64, 0, len(got))
	for t, v := range got {
		if v > 0 {
			ends = append(ends, t)
		}
	}
	if len(ends) == 0 {
		return 0
	}
	sort.Slice(ends, func(i, j int) bool { return ends[i] > ends[j] })
	vals := make([]float64, 0, recentBuckets)
	for _, t := range ends[:min(len(ends), recentBuckets)] {
		vals = append(vals, got[t])
	}
	sort.Float64s(vals)
	return int(vals[len(vals)/2])
}

// markNew marks gaps in seen[instance], forgets marks past horizon, and
// returns the earliest gap not marked before.
func markNew(seen map[string]map[int64]bool, instance string, gaps []time.Time, horizon time.Time) (time.Time, bool) {
	m := seen[instance]
	if m == nil {
		m = map[int64]bool{}
		seen[instance] = m
	}
	for t := range m {
		if t < horizon.Unix() {
			delete(m, t) // out of the lookback
		}
	}
	var first time.Time
	for _, gap := range gaps {
		if m[gap.Unix()] {
			continue
		}
		m[gap.Unix()] = true
		if first.IsZero() {
			first = gap
		}
	}
	return first, !first.IsZero()
}

func (g *GapChecker) defaults() {
	if g.Mem == nil {
		g.Mem = &GapMemory{}
	}
	if g.Interval == 0 {
		g.Interval = 5 * time.Minute
	}
	if g.Lookback == 0 {
		g.Lookback = 6 * time.Hour
	}
	if g.Settle == 0 {
		g.Settle = 2 * g.Interval
	}
	if g.MinCoverage == 0 {
		g.MinCoverage = 0.95
	}
}

// Run checks every source once. It records sanset_gap_buckets and
// sanset_gap_coverage_ratio per source and calls Refill for the earliest gap.
func (g *GapChecker) Run(ctx context.Context, now time.Time) []GapResult {
	g.defaults()
	end := now.Truncate(g.Interval).Add(-g.Settle)
	start := end.Add(-g.Lookback)
	var out []GapResult
	for _, c := range g.Checks {
		// Latest starts at 1: with nothing stored yet in the window (a new
		// install or source) there is nothing missing to report; a source that
		// stops sending is caught by sanset_source_last_success_timestamp.
		r := GapResult{Source: c.Source, Instance: c.Instance, Latest: 1}
		q := fmt.Sprintf(`count(count_over_time(%s{instance=%q}[%ds]))`, c.Metric, c.Instance, int(g.Interval.Seconds()))
		if c.By != "" {
			q = fmt.Sprintf(`count(count by (%s) (count_over_time(%s{instance=%q}[%ds])))`, c.By, c.Metric, c.Instance, int(g.Interval.Seconds()))
		}
		// Each source gets its own deadline, so one slow query cannot use up
		// the whole run and leave the other sources unchecked.
		qctx, cancel := context.WithTimeout(ctx, DefaultQueryTimeout)
		series, err := g.Q.QueryRange(qctx, q, start, end, g.Interval)
		cancel()
		if err != nil {
			r.Err = err
			out = append(out, r)
			slog.Warn("gap check", "source", c.Source, "instance", c.Instance, "err", err)
			continue
		}
		// count_over_time at t covers (t-interval, t]: the bucket that ends at t.
		got := map[int64]float64{}
		for _, s := range series {
			for _, p := range s.Points {
				got[int64(p[0])] = p[1]
			}
		}
		r.Expected = expected(got)
		if r.Expected > 0 {
			var ends []int64
			for t := start.Add(g.Interval); !t.After(end); t = t.Add(g.Interval) {
				ends = append(ends, t.Unix())
			}
			sort.Slice(ends, func(i, j int) bool { return ends[i] < ends[j] })
			// Buckets before the first stored sample are before SANset polled
			// this instance (a new install or a newly added source), not gaps:
			// counting them would alert for a day and refill a whole day at once.
			lead := 0
			for lead < len(ends) && got[ends[lead]] == 0 {
				lead++
			}
			// ...unless the instance did write before the window: then the
			// empty buckets at its start are an outage longer than the window
			// (both collectors down overnight, a lost leader's memory of
			// its window), and they are gaps to refill like any other.
			if lead == 0 || !g.wroteBefore(ctx, c, start) {
				ends = ends[lead:]
			}
			for _, t := range ends {
				cov := got[t] / float64(r.Expected)
				if cov < g.MinCoverage {
					r.Gaps = append(r.Gaps, time.Unix(t, 0).UTC().Add(-g.Interval))
				}
				r.Latest = cov
			}
		}
		l := fmt.Sprintf(`{source=%q,instance=%q}`, c.Source, c.Instance)
		gauge("sanset_gap_buckets"+l, float64(len(r.Gaps)))
		gauge("sanset_gap_coverage_ratio"+l, r.Latest)
		if len(r.Gaps) > 0 {
			if from, ok := g.newlyLogged(c.Instance, r.Gaps, start); ok { // new gaps only: a known hole stays quiet
				slog.Warn("gaps found", "source", c.Source, "instance", c.Instance, "buckets", len(r.Gaps), "from", from, "expected", r.Expected)
			}
			if c.Refill != nil {
				if from, ok := g.firstNew(c.Instance, r.Gaps, start); ok {
					c.Refill(from)
					r.Refilled = from
					Self.GetOrCreateCounter("sanset_gap_refills_total" + l).Inc()
				}
			}
		}
		out = append(out, r)
	}
	return out
}

// wroteBefore reports whether the instance stored c.Metric in the week
// before start (VictoriaMetrics tlast_over_time). Asked only when the
// window starts with empty buckets; an error counts as no (a new source).
func (g *GapChecker) wroteBefore(ctx context.Context, c GapCheck, start time.Time) bool {
	q := fmt.Sprintf(`max(tlast_over_time(%s{instance=%q}[7d]))`, c.Metric, c.Instance)
	qctx, cancel := context.WithTimeout(ctx, DefaultQueryTimeout)
	defer cancel()
	series, err := g.Q.QueryRange(qctx, q, start, start, g.Interval)
	if err != nil {
		return false
	}
	for _, s := range series {
		for _, p := range s.Points {
			if p[1] > 0 && p[1] < float64(start.Unix()) {
				return true
			}
		}
	}
	return false
}
