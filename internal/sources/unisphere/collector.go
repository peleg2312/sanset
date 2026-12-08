package unisphere

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Collector runs the 5-minute Unisphere cycle for every array of one server.
type Collector struct {
	c *Client
	// Dir is where the hourly device inventory (devices, WWNs, storage
	// groups) is saved for the topology; empty = not saved.
	Dir      string
	lastHash string

	arrays   []string
	invAt    time.Time
	sgIDs    map[string][]string      // array -> storage group ids (hourly)
	counts   map[string][2]int        // array -> volumes, storage groups
	srps     map[string][]SRPCapacity // array -> pool capacity (hourly)
	rep      map[string]Replication   // array -> SRDF and snapshot state (hourly)
	lastEnd  map[string]time.Time     // array/category -> newest stored source timestamp
	maxHours int                      // refill reach, default 24 (the largest time_range Unisphere accepts)
	refill   atomic.Pointer[time.Time]
	delays   []delaySample // now minus newest source timestamp, last 24h (noteSkew)
}

// RefillFrom asks the next cycle to pull every array and category again
// from t (the gap checker found missing buckets). Safe from any goroutine.
func (col *Collector) RefillFrom(t time.Time) { col.refill.Store(&t) }

// NewCollector wraps a client.
func NewCollector(c *Client) *Collector {
	return &Collector{c: c, sgIDs: map[string][]string{}, counts: map[string][2]int{}, srps: map[string][]SRPCapacity{}, rep: map[string]Replication{}, lastEnd: map[string]time.Time{}, maxHours: 24}
}

// Result of one cycle.
type Result struct {
	Samples []metrics.Sample
	State   []metrics.Sample
	Pull    metrics.PullResult
	// Commit moves each array/category window forward. Call it only after
	// Samples were written: a failed write asks for the same window again.
	Commit func()
	// Newest is the newest source timestamp in Samples (zero if none).
	Newest time.Time
}

// Cycle reads the performance categories of every array, refilling from the
// last stored interval, plus the hourly inventory.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := col.c.src
	c0, t0 := col.c.http.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeUnisphere, Instance: src.Name}}
	ends := map[string]time.Time{} // array/category -> newest timestamp, applied by Commit
	r.Commit = func() { col.commit(ends) }
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if col.arrays == nil || now.Sub(col.invAt) >= time.Hour {
		keep(col.inventory(ctx))
		if col.arrays == nil {
			return col.finish(r, t0, c0, firstErr)
		}
	}

	if t := col.refill.Swap(nil); t != nil {
		for _, a := range col.arrays {
			for _, cat := range src.Unisphere.Categories {
				if k := a + "/" + cat; col.lastEnd[k].IsZero() || t.Before(col.lastEnd[k]) {
					col.lastEnd[k] = *t
				}
			}
		}
	}
	steps, done := len(col.arrays)*len(src.Unisphere.Categories), 0
	var newest time.Time
	for _, a := range col.arrays {
		cnt := col.counts[a]
		labels := []metrics.Label{metrics.L("array", a), metrics.L("instance", src.Name)}
		r.State = append(r.State,
			metrics.NewSample("sanset_powermax_volumes", float64(cnt[0]), now, labels...),
			metrics.NewSample("sanset_powermax_storage_groups", float64(cnt[1]), now, labels...))
		r.State = append(r.State, srpSamples(src.Name, a, col.srps[a], now)...)
		r.State = append(r.State, repSamples(src.Name, a, col.rep[a], now)...)
		// SRDF/A lag: one RDFA call on arrays with an asynchronous group.
		// Best effort: a failure never fails the cycle.
		if col.rep[a].HasAsync() && !slices.Contains(src.Unisphere.Categories, "RDFA") {
			key := a + "/RDFA"
			if m, err := col.c.CategoryFiltered(ctx, a, "RDFA", col.window(key, now)); err != nil {
				slog.Warn("unisphere rdfa", "source", src.Name, "array", a, "err", err)
			} else {
				samples, ts := rdfaSamples(src.Name, a, m, col.lastEnd[key])
				r.Samples = append(r.Samples, samples...)
				ends[key] = ts
			}
		}

		for _, cat := range src.Unisphere.Categories {
			key := a + "/" + cat
			filters := col.window(key, now)
			m, err := col.c.CategoryFiltered(ctx, a, cat, filters)
			if err != nil {
				keep(fmt.Errorf("%s %s: %w", a, cat, err))
				continue
			}
			// No-gap rule 4: storage groups that did not report get one re-fetch by id.
			if cat == "StorageGroup" {
				if miss := missingIDs(col.sgIDs[a], m); len(miss) > 0 {
					for _, ids := range chunk(miss, 50) {
						more, err := col.c.CategoryFiltered(ctx, a, cat, append(filters, "id in ("+strings.Join(ids, ";")+")"))
						if err == nil {
							m.MetricInstances = append(m.MetricInstances, more.MetricInstances...)
						}
					}
				}
				// Always written (also 0), so a re-emitted old count never outlives the fix.
				r.State = append(r.State, metrics.NewSample("sanset_pull_missing_objects",
					float64(len(missingIDs(col.sgIDs[a], m))), now, metrics.L("source", config.TypeUnisphere), metrics.L("instance", src.Name), metrics.L("array", a)))
			}
			samples, ts := toSamples(src.Name, a, cat, m, col.lastEnd[key])
			r.Samples = append(r.Samples, samples...)
			if cat == "RDFA" {
				lag, _ := rdfaSamples(src.Name, a, m, col.lastEnd[key])
				r.Samples = append(r.Samples, lag...)
			}
			r.Pull.Objects += m.Instances()
			ends[key] = ts
			if ts.After(newest) {
				newest = ts
			}
			done++
		}
	}
	r.Pull.Progress = float64(done) / float64(max(steps, 1))
	if !newest.IsZero() {
		r.Pull.Lag = now.Sub(newest)
		col.noteSkew(now, newest)
	}
	r.Newest = newest
	return col.finish(r, t0, c0, firstErr)
}

// commit applies a written cycle's newest timestamps per array/category.
func (col *Collector) commit(ends map[string]time.Time) {
	for k, ts := range ends {
		if ts.After(col.lastEnd[k]) {
			col.lastEnd[k] = ts
		}
	}
}

// noteSkew records how far the source's newest interval is behind our
// clock. Unisphere closes intervals minutes late, and its clock may differ
// from ours; window() measures gaps on the source's clock, using the
// smallest delay of the last day (a stalled source raises the delay, it
// never lowers it, so a stall still counts as a gap).
func (col *Collector) noteSkew(now, newest time.Time) {
	col.delays = append(col.delays, delaySample{at: now, d: now.Sub(newest)})
	cut := 0
	for cut < len(col.delays) && now.Sub(col.delays[cut].at) > 24*time.Hour {
		cut++
	}
	col.delays = col.delays[cut:]
}

// sourceDelay is the smallest recorded delay of the last day, 0 when none.
func (col *Collector) sourceDelay() time.Duration {
	if len(col.delays) == 0 {
		return 0
	}
	d := col.delays[0].d
	for _, x := range col.delays[1:] {
		d = min(d, x.d)
	}
	return d
}

type delaySample struct {
	at time.Time
	d  time.Duration
}

func (col *Collector) finish(r Result, t0 time.Time, c0 httpx.Stats, err error) (Result, error) {
	c1 := col.c.http.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
	return r, err
}

// inventory refreshes arrays and per-array id lists (hourly, select=id only).
func (col *Collector) inventory(ctx context.Context) error {
	ver, err := col.c.GetVersion(ctx)
	if err != nil {
		return err
	}
	metrics.SourceInfo(config.TypeUnisphere, col.c.src.Name, ver.Version)
	if !ver.Enhanced() {
		return fmt.Errorf("unisphere %s has no enhanced API; SANset needs 10.1 or later", ver.Version)
	}
	arrays, err := col.c.Arrays(ctx, ver.APIVersion)
	if err != nil {
		return err
	}
	inv := &Inventory{Source: col.c.src.Name, Version: ver.Version, Collected: time.Now().UTC()}
	for _, a := range arrays {
		vols, err := col.c.Volumes(ctx, a)
		if err != nil {
			return err
		}
		ai := ArrayInventory{Array: a, Volumes: vols}
		// Ports are best effort too: without them the VM diagnosis has no FE port row.
		if ports, err := col.c.Ports(ctx, a); err != nil {
			slog.Warn("unisphere ports", "source", col.c.src.Name, "array", a, "err", err)
		} else {
			ai.Ports = ports
		}
		inv.Arrays = append(inv.Arrays, ai)
		sgs, err := col.c.ListIDs(ctx, a, "storage-groups")
		if err != nil {
			return err
		}
		col.sgIDs[a] = sgs
		col.counts[a] = [2]int{len(vols), len(sgs)}
		// Capacity is best effort: a failed read keeps last hour's numbers
		// and never blocks the performance pull.
		if srps, err := col.c.SRPs(ctx, ver.APIVersion, a); err != nil {
			slog.Warn("unisphere srp capacity", "source", col.c.src.Name, "array", a, "err", err)
		} else {
			col.srps[a] = srps
		}
		// Replication is best effort as well; a failed read keeps last hour's state.
		if rep, err := col.c.Replication(ctx, ver.APIVersion, a, col.rep[a], MaxRepSGs); err != nil {
			slog.Warn("unisphere replication", "source", col.c.src.Name, "array", a, "err", err)
			if len(rep.Groups) > 0 && len(col.rep[a].Groups) == 0 {
				col.rep[a] = rep
			}
		} else {
			if rep.Failed > 0 {
				slog.Warn("unisphere replication: storage groups not read", "source", col.c.src.Name, "array", a, "failed", rep.Failed)
			}
			col.rep[a] = rep
		}
	}
	col.arrays, col.invAt = arrays, time.Now()
	if h := inv.Hash(); col.Dir != "" && h != col.lastHash {
		if err := inv.Save(col.Dir); err != nil {
			return err
		}
		col.lastHash = h
	}
	return nil
}

// window picks time_range (hours) to cover the gap since the last stored
// interval. Unisphere accepts 1, 2, 4, 8, 12 or 24. Without a gap, no filter
// returns just the latest interval.
func (col *Collector) window(key string, now time.Time) []string {
	last, ok := col.lastEnd[key]
	// Measure on the source's clock: a Unisphere 10 minutes behind ours is
	// not a gap and must not ask for an hour every cycle.
	srcNow := now.Add(-col.sourceDelay())
	if !ok || srcNow.Sub(last) <= 2*col.c.src.Interval.Duration {
		return nil
	}
	gap := srcNow.Sub(last)
	for _, h := range []int{1, 2, 4, 8, 12, 24} {
		if time.Duration(h)*time.Hour >= gap || h >= col.maxHours {
			return []string{"time_range eq " + strconv.Itoa(h)}
		}
	}
	return []string{"time_range eq 24"}
}

// CategoryFiltered is Category with enhanced-API filters (joined by commas).
func (c *Client) CategoryFiltered(ctx context.Context, array, category string, filters []string) (CategoryMetrics, error) {
	if len(filters) == 0 {
		return c.Category(ctx, array, category)
	}
	var m CategoryMetrics
	q := "?filter=" + url.QueryEscape(strings.Join(filters, ","))
	err := c.http.GetJSON(ctx, "/univmax/rest/v1/systems/"+url.PathEscape(array)+"/performance-categories/"+url.PathEscape(category)+q, &m)
	return m, err
}

// ListIDs returns the id of every object of one type on an array.
func (c *Client) ListIDs(ctx context.Context, array, object string) ([]string, error) {
	q := url.Values{"select": {"id"}}
	var raw json.RawMessage
	if err := c.http.GetJSON(ctx, "/univmax/rest/v1/systems/"+url.PathEscape(array)+"/"+object+"?"+q.Encode(), &raw); err != nil {
		return nil, err
	}
	return itemIDs(raw)
}

func itemIDs(raw json.RawMessage) ([]string, error) {
	var items []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("unexpected list shape: %w", err)
		}
		found := false
		for _, v := range obj {
			if json.Unmarshal(v, &items) == nil {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("no list in response (keys: %s)", keys(obj))
		}
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids, nil
}

func missingIDs(expected []string, m CategoryMetrics) []string {
	got := make(map[string]bool, len(m.MetricInstances))
	for _, in := range m.MetricInstances {
		got[in.ID] = true
	}
	var miss []string
	for _, id := range expected {
		if !got[id] {
			miss = append(miss, id)
		}
	}
	return miss
}

// toSamples turns every numeric field of every row newer than after into a
// sample at the row's own Timestamp. Returns the newest timestamp seen.
func toSamples(instance, array, category string, m CategoryMetrics, after time.Time) ([]metrics.Sample, time.Time) {
	var out []metrics.Sample
	var newest time.Time
	prefix := "sanset_powermax_" + snake(category) + "_"
	for _, inst := range m.MetricInstances {
		for _, row := range inst.Metrics {
			var ts time.Time
			for k, v := range row {
				if strings.EqualFold(k, "timestamp") {
					var ms int64
					if json.Unmarshal(v, &ms) == nil {
						ts = time.UnixMilli(ms).UTC()
					}
				}
			}
			if ts.IsZero() || !ts.After(after) {
				continue
			}
			if ts.After(newest) {
				newest = ts
			}
			for k, v := range row {
				if strings.EqualFold(k, "timestamp") {
					continue
				}
				var f float64
				if json.Unmarshal(v, &f) != nil {
					continue // non-numeric field
				}
				out = append(out, metrics.NewSample(prefix+snake(k), f, ts,
					metrics.L("array", array), metrics.L("id", inst.ID), metrics.L("instance", instance)))
			}
		}
	}
	return out, newest
}

// snake turns "HostIOs" into "host_ios", "FEPort" into "fe_port".
func snake(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if unicode.IsUpper(r) {
			// Split before an upper letter after a lower one ("HostIOs" -> host_),
			// or at the end of an acronym that starts a word ("FEPort" -> fe_port),
			// but not before a plural "s" ("IOs" stays ios).
			if i > 0 && (unicode.IsLower(rs[i-1]) || (unicode.IsUpper(rs[i-1]) && lowerRun(rs[i+1:]) > 1)) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func lowerRun(rs []rune) int {
	n := 0
	for n < len(rs) && unicode.IsLower(rs[n]) {
		n++
	}
	return n
}

func chunk(ids []string, n int) [][]string {
	var out [][]string
	for len(ids) > 0 {
		k := min(n, len(ids))
		out = append(out, ids[:k])
		ids = ids[k:]
	}
	return out
}
