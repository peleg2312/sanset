package ontaprest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// countEvery: the cheap count check between inventory reads.
const countEvery = 15 * time.Minute

// Collector runs one cluster's cycle. Not safe for concurrent cycles; the
// scheduler never overlaps them.
type Collector struct {
	c       *Client
	inv     *Inventory
	invAt   time.Time
	checkAt time.Time
	schemas map[string]map[string]counterSchema
	prev    map[string]*snap
	mode    map[string]string // table -> "table", "stats" or "none" (this release has neither)
	modeAt  map[string]time.Time
	ems     emsState
	dc      string
	// ratesAt: when the last cycle delivered rates (zero until a second
	// read cooks against the first). perf is claimed in the marker only
	// from then on, so Harvest's numbers are not hidden while this reader
	// only sets its counter base (every start and failover).
	ratesAt time.Time
	// PerfPath says how the numbers were read last cycle, per table (probe).
	PerfPath map[string]string
	// Via is the sanset_source value written (ViaDirect, or ViaAIQUM for a
	// cluster read through Unified Manager's gateway).
	Via string
	// Excluded: the whole cluster is on Settings > NetApp's exclude list:
	// nothing of it is polled (one cluster call an hour notices a rename).
	Excluded bool
}

// NewCollector makes the collector of one ontap-rest source.
func NewCollector(c *Client) *Collector {
	dc := c.src.Site
	if dc == "" {
		dc = "sanset"
	}
	return &Collector{c: c, schemas: map[string]map[string]counterSchema{}, prev: map[string]*snap{},
		mode: map[string]string{}, modeAt: map[string]time.Time{}, dc: dc, PerfPath: map[string]string{}, Via: ViaDirect}
}

// Result is one cycle's output.
type Result struct {
	Samples []metrics.Sample // performance, at the ONTAP time of each table read
	State   []metrics.Sample // inventory series and events, re-emitted until the next cycle
	Pull    metrics.PullResult
	Newest  time.Time
	Inv     *Inventory
}

// Inventory is the last inventory read (nil before the first).
func (col *Collector) Inventory() *Inventory { return col.inv }

// Cycle reads the inventory when due and the numbers of every known object.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := col.c.src
	c0, t0 := col.c.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: Source, Instance: src.Name, Interval: src.Interval.Duration}}
	var errs []error
	var warns []string

	// Left out on Settings > NetApp: not polled at all.
	if col.inv != nil && metrics.NetAppExcluded(col.inv.Cluster, "") {
		col.Excluded = true
		if now.Sub(col.invAt) < src.ONTAP.InventoryEvery.Duration {
			r.Pull.Progress = 1
			return col.finish(r, t0, c0, nil)
		}
		if cl, _, err := col.c.ReadCluster(ctx); err == nil && cl.Name != "" {
			col.invAt = now
			if metrics.NetAppExcluded(cl.Name, "") {
				r.Pull.Progress = 1
				return col.finish(r, t0, c0, nil)
			}
		}
	}
	col.Excluded = false

	due := col.inv == nil || now.Sub(col.invAt) >= src.ONTAP.InventoryEvery.Duration
	if !due && now.Sub(col.checkAt) >= countEvery {
		col.checkAt = now
		if ch, err := col.c.Changed(ctx, col.inv); err != nil {
			warns = append(warns, "count check: "+httpx.ErrDetail(err))
		} else if ch {
			due = true
			slog.Info("ontap-rest: object counts changed, reading the inventory now", "instance", src.Name)
		}
	}
	if due {
		inv, err := col.c.ReadInventory(ctx, now)
		switch {
		case err != nil && col.inv == nil:
			return col.finish(r, t0, c0, err)
		case err != nil:
			// The last good inventory stays (its series keep being written).
			warns = append(warns, "inventory kept from "+col.invAt.Format("15:04")+": "+httpx.ErrDetail(err))
		default:
			if col.inv != nil && col.inv.Cluster != inv.Cluster {
				slog.Warn("ontap-rest: the cluster's name changed", "instance", src.Name, "was", col.inv.Cluster, "now", inv.Cluster)
			}
			col.inv, col.invAt, col.checkAt = inv, now, now
			metrics.SourceInfo(Source, src.Name, inv.Version)
			for _, n := range inv.Notes {
				warns = append(warns, n)
			}
			r.Inv = inv
		}
	}
	inv := col.inv
	at := inv.Read
	in := perfInput{vals: map[string]map[string]map[string]float64{}, rows: map[string]map[string]*row{}, at: map[string]time.Time{}}
	objects := 0
	// Harvest is the main NetApp source: numbers Harvest already has for this
	// cluster are not read again here (only what Harvest lacks). The counter
	// base is dropped, so a later read (Harvest gone) starts clean.
	harvestPerf := metrics.HarvestHas(inv.Cluster, "perf")
	if harvestPerf {
		clear(col.prev)
		col.ratesAt = time.Time{}
	}
	harvestEMS := metrics.HarvestHas(inv.Cluster, "events")
	for _, t := range perfTables {
		if harvestPerf {
			break
		}
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		cur, schema, err := col.readTable(ctx, t)
		if err != nil {
			if !errors.Is(err, errNotHere) {
				errs = append(errs, fmt.Errorf("%s: %w", t.Table, err))
			}
			continue
		}
		// No-gap rule 4: fewer LUN rows than LUNs: read once more.
		if t.Table == "lun" && len(cur.Rows) < len(inv.LUNs) && col.PerfPath["lun"] == "table" {
			if again, _, err := col.readTable(ctx, t); err == nil && len(again.Rows) > len(cur.Rows) {
				cur = again
			}
		}
		prev := col.prev[t.Table]
		col.prev[t.Table] = cur
		ts := cur.At
		if ts.IsZero() {
			ts = now
		}
		if ts.After(at) {
			at = ts
		}
		objects += len(cur.Rows)
		if prev == nil {
			continue // the first read only sets the base
		}
		dt := cur.Mono.Sub(prev.Mono).Seconds()
		vals := map[string]map[string]float64{}
		for id, rw := range cur.Rows {
			vals[id] = cook(prev.Rows[id], rw, schema, t.Want, dt)
		}
		in.vals[t.Table], in.rows[t.Table], in.at[t.Table] = vals, cur.Rows, ts
	}
	r.Samples = perfSamples(inv, in, col.dc, src.Name)
	if src.ONTAP.QoSDetailOn() && !harvestPerf && len(inv.Workloads) > 0 && ctx.Err() == nil {
		s, err := col.qos(ctx)
		if err != nil && !errors.Is(err, errNotHere) {
			warns = append(warns, "delay centers: "+httpx.ErrDetail(err))
		}
		r.Samples = append(r.Samples, s...)
	}
	if len(in.vals) > 0 {
		col.ratesAt = now
	}
	inv.Kinds = col.kinds(src.ONTAP.EMSOn() && !harvestEMS, now)
	r.State = inventorySamples(inv, col.dc, src.Name, src.ONTAP.Prefer, at)
	if src.ONTAP.EMSOn() && !harvestEMS && ctx.Err() == nil {
		if err := col.c.readEMS(ctx, &col.ems, now); err != nil && !errors.Is(err, errNotHere) {
			warns = append(warns, "EMS events: "+httpx.ErrDetail(err))
		}
		r.State = append(r.State, emsSamples(&col.ems, inv.Cluster, col.dc, src.Name, at)...)
	}
	if harvestPerf {
		// Numbers left to Harvest: this reader keeps the inventory current
		// (what Harvest lacks), so the Sources page does not read "0 objects".
		objects = len(inv.Volumes) + len(inv.LUNs) + len(inv.LunMaps) + len(inv.LIFs)
	}
	r.Pull.Objects = objects
	r.Newest = at
	r.Pull.Lag = now.Sub(at)
	r.Pull.Progress = 1
	if len(warns) > 0 {
		r.Pull.Warn = strings.Join(warns, "; ")
		for _, w := range warns {
			sources.Problem(Source, src.Name, "partial_read", w)
		}
	}
	if len(errs) == 0 && col.Via == ViaDirect {
		markDirect(inv.Cluster, now)
	}
	return col.finish(r, t0, c0, errors.Join(errs...))
}

// ratesHold: how long perf stays claimed after the last cycle with rates
// (a table switching its way of reading misses one cycle of rates; the
// marker's own lookback is 15 minutes).
const ratesHold = 15 * time.Minute

// kinds is the marker's kinds: perf only while this reader delivers rates.
func (col *Collector) kinds(ems bool, now time.Time) string {
	perf := !col.ratesAt.IsZero() && now.Sub(col.ratesAt) <= ratesHold
	switch {
	case perf && ems:
		return KindsFull
	case perf:
		return KindsNoEvent
	case ems:
		return KindsNoPerf
	}
	return KindsNoPerfEvent
}

func (col *Collector) finish(r Result, t0 time.Time, c0 httpx.Stats, err error) (Result, error) {
	c1 := col.c.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes
	r.Pull.OK = err == nil
	r.Samples, r.State = retag(r.Samples, col.Via), retag(r.State, col.Via)
	r.Pull.Partial = err != nil && len(r.Samples)+len(r.State) > 0
	return r, err
}

// modeRetry: how long a release without the counter tables is read from
// the objects' statistics before the tables are tried again (an upgrade).
const modeRetry = 6 * time.Hour

// readTable reads one table by the way this release has.
func (col *Collector) readTable(ctx context.Context, t tableRead) (*snap, map[string]counterSchema, error) {
	m := col.mode[t.Table]
	if m != "" && m != "table" && col.c.now().Sub(col.modeAt[t.Table]) > modeRetry {
		m = ""
	}
	if m == "" || m == "table" {
		schema := col.schemas[t.Table]
		var err error
		if schema == nil {
			schema, err = col.c.readSchema(ctx, t.Table)
		}
		if err == nil {
			col.schemas[t.Table] = schema
			ask := t.Want
			if !t.NoBase {
				ask = need(schema, t.Want)
			}
			cur, err := col.c.readRows(ctx, t.Table, append(slices.Clone(ask), t.Raw...))
			if err == nil {
				col.setMode(t.Table, "table")
				return cur, schema, nil
			}
			if !errors.Is(err, errNotHere) {
				return nil, nil, err
			}
		} else if !errors.Is(err, errNotHere) {
			return nil, nil, err
		}
		delete(col.schemas, t.Table)
		col.setMode(t.Table, "stats")
		delete(col.prev, t.Table) // a base from the other way does not cook
	}
	if col.mode[t.Table] == "stats" {
		cur, err := col.c.readStats(ctx, t.Table)
		if err == nil {
			return cur, statsSchema, nil
		}
		if !errors.Is(err, errNotHere) {
			return nil, nil, err
		}
		col.setMode(t.Table, "none")
	}
	return nil, nil, errNotHere
}

func (col *Collector) setMode(table, m string) {
	if col.mode[table] != m {
		col.modeAt[table] = col.c.now()
		delete(col.prev, table)
	}
	col.mode[table] = m
	col.PerfPath[table] = m
}

// qos reads the workload operations and the delay centers and cooks them.
func (col *Collector) qos(ctx context.Context) ([]metrics.Sample, error) {
	inv := col.inv
	vs, _, err := col.readTable(ctx, qosVolume)
	if err != nil {
		return nil, err
	}
	if col.PerfPath[qosVolume.Table] != "table" {
		return nil, errNotHere // no counter manager: no delay centers
	}
	ds, _, err := col.readTable(ctx, qosDetail)
	if err != nil {
		return nil, err
	}
	pv, pd := col.prev["qos_volume#"], col.prev["qos_detail#"]
	col.prev["qos_volume#"], col.prev["qos_detail#"] = vs, ds
	if pv == nil || pd == nil {
		return nil, nil
	}
	dt := vs.Mono.Sub(pv.Mono).Seconds()
	ops := map[string]float64{}
	for id, rw := range vs.Rows {
		p := pv.Rows[id]
		if p == nil {
			continue
		}
		a, ok1 := p.Vals["ops"]
		b, ok2 := rw.Vals["ops"]
		if !ok1 || !ok2 || b < a {
			continue
		}
		name := cmpOr(rw.Props["name"], strings.SplitN(id, ":", 2)[0])
		ops[name] += b - a
	}
	detail := map[string]map[string]float64{}
	for id, rw := range ds.Rows {
		p := pd.Rows[id]
		if p == nil {
			continue
		}
		wl, res, ok := detailID(id)
		if !ok {
			continue
		}
		var sum float64
		good := false
		for _, k := range qosDetail.Want {
			a, ok1 := p.Vals[k]
			b, ok2 := rw.Vals[k]
			if ok1 && ok2 && b >= a {
				sum += b - a
				good = true
			}
		}
		if !good {
			continue
		}
		if detail[wl] == nil {
			detail[wl] = map[string]float64{}
		}
		detail[wl][resourceName(res)] += sum
	}
	at := ds.At
	if at.IsZero() {
		at = time.Now()
	}
	return qosSamples(inv, ops, dt, detail, at, col.dc, col.c.src.Name), nil
}

// detailID splits a qos_detail_volume row id "<node>:<workload>.<RESOURCE>".
func detailID(id string) (workload, resource string, ok bool) {
	if i := strings.Index(id, ":"); i >= 0 {
		id = id[i+1:]
	}
	j := strings.LastIndex(id, ".")
	if j <= 0 || j == len(id)-1 {
		return "", "", false
	}
	return id[:j], id[j+1:], true
}
