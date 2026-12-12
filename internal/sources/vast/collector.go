package vast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// Collector runs the cycle for one VAST cluster.
type Collector struct {
	c        *Client
	Dir      string
	inv      *Inventory
	invAt    time.Time
	lastHash string
	guard    sources.Guard

	mu      sync.Mutex
	lastEnd time.Time // end of the last window stored (no-gap rule 3)
	// MaxRefill: how far back a missed window is asked again (collector.refill_max).
	MaxRefill time.Duration
	// Batch: most object ids per analytics call.
	Batch int
	// TopN: how many of the busiest objects monitors/topn is asked for on
	// versions without the ad hoc query for a type (0: 100).
	TopN int

	// learned per object type, for an hour: props to ask, and whether the
	// ad hoc query refuses the type (then monitors/topn is read).
	props     map[string][]string
	propsAt   time.Time
	noAdHoc   map[string]time.Time
	unitsSeen map[string]unitGuess
	// Notes for probe: how each object type was read.
	How map[string]string
}

// NewCollector wraps a client.
func NewCollector(c *Client, dir string) *Collector {
	return &Collector{c: c, Dir: dir, Batch: 200, noAdHoc: map[string]time.Time{}, unitsSeen: map[string]unitGuess{}, How: map[string]string{}}
}

// maxWindow is the most history one cycle asks: a longer gap is refilled
// over the next cycles.
const maxWindow = 2 * time.Hour

const learnTTL = time.Hour

// SeedLastEnd sets where the next window starts, from the newest stored
// sample (collector seeder) after a restart or a failover.
func (col *Collector) SeedLastEnd(m map[string]time.Time) {
	col.mu.Lock()
	defer col.mu.Unlock()
	for _, t := range m {
		if t.After(col.lastEnd) {
			col.lastEnd = t
		}
	}
}

// RefillFrom asks the window from t again next cycle (gap checker).
func (col *Collector) RefillFrom(t time.Time) {
	col.mu.Lock()
	defer col.mu.Unlock()
	if col.lastEnd.IsZero() || t.Before(col.lastEnd) {
		col.lastEnd = t
	}
}

// Result of one cycle.
type Result struct {
	Samples   []metrics.Sample // analytics, at the source's time
	State     []metrics.Sample // capacity, counts and node state, re-emitted
	Pull      metrics.PullResult
	Newest    time.Time
	Inventory *Inventory // set when a changed inventory was read
}

func (col *Collector) allow(inv *Inventory) bool {
	prev := col.inv
	if prev == nil && col.Dir != "" {
		prev = loadFile(filepath.Join(col.Dir, sources.SafeName("vast-"+inv.Name+".json")))
	}
	if prev == nil {
		return true
	}
	if col.guard.Allow(config.TypeVAST, inv.Name, "volumes", len(prev.Volumes), len(inv.Volumes)) &&
		col.guard.Allow(config.TypeVAST, inv.Name, "views", len(prev.Views), len(inv.Views)) {
		return true
	}
	if col.inv == nil {
		col.inv = prev
	}
	return false
}

func loadFile(p string) *Inventory {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var inv Inventory
	if json.Unmarshal(b, &inv) != nil {
		return nil
	}
	return &inv
}

// Cycle reads the inventory hourly and the analytics of the window since the
// last stored one.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := col.c.src
	c0, t0 := col.c.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeVAST, Instance: src.Name, Interval: src.Interval.Duration}}
	var errs []error
	if col.inv == nil || now.Sub(col.invAt) >= time.Hour {
		inv, err := col.c.ReadInventory(ctx, now)
		if err == nil && !col.allow(inv) {
			inv = nil
		}
		if err != nil {
			errs = append(errs, err)
		} else if inv != nil {
			for _, p := range inv.Problems {
				slog.Warn("vast: "+p, "instance", src.Name)
			}
			col.inv, col.invAt = inv, now
			metrics.SourceInfo(config.TypeVAST, src.Name, inv.Version)
			if col.Dir != "" {
				if err := inv.Save(col.Dir); err != nil {
					errs = append(errs, err)
				}
			}
			if h := inv.Hash(); h != col.lastHash {
				col.lastHash, r.Inventory = h, inv
			}
		}
	}
	inv := col.inv
	if inv == nil {
		return col.finish(r, t0, c0, errors.Join(errs...))
	}
	iv := src.Interval.Duration
	if iv <= 0 {
		iv = 5 * time.Minute
	}
	to := now.Truncate(iv)
	col.mu.Lock()
	from := col.lastEnd
	col.mu.Unlock()
	if from.IsZero() || !from.Before(to) {
		from = to.Add(-iv)
	}
	if max := col.MaxRefill; max > 0 && to.Sub(from) > max {
		from = to.Add(-max)
	}
	if to.Sub(from) > maxWindow {
		to = from.Add(maxWindow).Truncate(iv) // the rest next cycle
	}
	if now.Sub(col.propsAt) > learnTTL || col.props == nil {
		col.props = col.c.Catalogue(ctx)
		col.propsAt = now
		if col.props == nil {
			col.props = map[string][]string{}
		}
	}

	want, labels := col.objects(inv)
	got := 0
	expected := 0
	for _, typ := range []string{ObjCluster, ObjCNode, ObjView, ObjVolume} {
		ids := want[typ]
		if typ != ObjCluster && len(ids) == 0 {
			continue
		}
		s, seen, err := col.read(ctx, typ, ids, from, to, now, iv, labels[typ])
		if err != nil {
			errs = append(errs, fmt.Errorf("%s analytics: %w", typ, err))
		}
		// Expect only what this version can give: every object by the ad
		// hoc query; on versions without it for this type (VAST 4.x views
		// and volumes: top 100 from monitors/topn; cluster and CNodes: the
		// cluster object's own numbers) the objects it answered. vast-02
		// (4.x) read "late, 16%" every cycle for views it cannot be asked.
		if h := col.How[typ]; h == "ad hoc" || h == "" {
			expected += max(len(ids), 1)
		} else {
			expected += len(seen)
		}
		r.Samples = append(r.Samples, s...)
		got += len(seen)
		// No-gap rule 4: objects that answered nothing are asked once more by id.
		if typ != ObjCluster && len(seen) < len(ids) && err == nil && col.How[typ] == "ad hoc" {
			var miss []string
			for _, id := range ids {
				if !seen[id] {
					miss = append(miss, id)
				}
			}
			s2, seen2, _ := col.adhoc(ctx, typ, miss, from, to, iv, labels[typ], true)
			r.Samples = append(r.Samples, s2...)
			got += len(seen2)
		}
	}
	// The cluster object carries its own current numbers: used when the
	// analytics gave nothing for the cluster.
	if !hasPrefix(r.Samples, "sanset_vast_cluster_") {
		r.Samples = append(r.Samples, col.clusterNow(ctx, inv, now)...)
	}
	for _, s := range r.Samples {
		if s.Time.After(r.Newest) {
			r.Newest = s.Time
		}
	}
	r.State = append(r.State, State(inv, now)...)
	r.Pull.Objects = got
	r.Pull.Progress = 1
	if expected > 0 {
		r.Pull.Progress = min(1, float64(got)/float64(expected))
	}
	if !r.Newest.IsZero() {
		r.Pull.Lag = now.Sub(r.Newest)
	}
	err := errors.Join(errs...)
	if len(r.Samples) > 0 || err == nil {
		col.mu.Lock()
		col.lastEnd = to
		col.mu.Unlock()
	}
	r.State = append(r.State,
		metrics.NewSample("sanset_pull_unreadable_objects", float64(len(inv.Problems)), now,
			metrics.L("source", config.TypeVAST), metrics.L("instance", src.Name)))
	return col.finish(r, t0, c0, err)
}

func hasPrefix(ss []metrics.Sample, p string) bool {
	for _, s := range ss {
		if strings.HasPrefix(s.Name, p) {
			return true
		}
	}
	return false
}

// objects gives, per object type, the ids to ask and each id's labels.
// Volumes: only those mapped to a host (an unmapped one does no I/O), all
// when no mapping is known.
func (col *Collector) objects(inv *Inventory) (map[string][]string, map[string]map[string][]metrics.Label) {
	base := func(extra ...metrics.Label) []metrics.Label {
		return append([]metrics.Label{metrics.L("instance", inv.Name), metrics.L("cluster", inv.Cluster)}, extra...)
	}
	want := map[string][]string{}
	lab := map[string]map[string][]metrics.Label{ObjCluster: {}, ObjCNode: {}, ObjView: {}, ObjVolume: {}}
	lab[ObjCluster]["*"] = base()
	for _, n := range inv.CNodes {
		want[ObjCNode] = append(want[ObjCNode], n.ID)
		lab[ObjCNode][n.ID] = base(metrics.L("cnode", firstNonEmpty(n.Name, n.ID)))
		lab[ObjCNode][n.Name] = lab[ObjCNode][n.ID]
	}
	for _, v := range inv.Views {
		want[ObjView] = append(want[ObjView], v.ID)
		lab[ObjView][v.ID] = base(metrics.L("view", firstNonEmpty(v.Path, v.Name)), metrics.L("tenant", v.Tenant))
		if v.Path != "" {
			lab[ObjView][v.Path] = lab[ObjView][v.ID]
		}
	}
	mapped := false
	for _, v := range inv.Volumes {
		if len(v.Hosts) > 0 || v.HostCount > 0 {
			mapped = true
			break
		}
	}
	for _, v := range inv.Volumes {
		l := base(metrics.L("volume", v.Name), metrics.L("volume_id", v.ID), metrics.L("view", v.View), metrics.L("tenant", v.Tenant))
		lab[ObjVolume][v.ID] = l
		lab[ObjVolume][v.Name] = l
		if !mapped || len(v.Hosts) > 0 || v.HostCount > 0 {
			want[ObjVolume] = append(want[ObjVolume], v.ID)
		}
	}
	return want, lab
}

// read gets one object type's analytics: the ad hoc query, or monitors/topn
// on versions whose ad hoc query refuses the type (remembered for an hour).
func (col *Collector) read(ctx context.Context, typ string, ids []string, from, to, now time.Time, iv time.Duration, lab map[string][]metrics.Label) ([]metrics.Sample, map[string]bool, error) {
	if at, ok := col.noAdHoc[typ]; ok && now.Sub(at) < learnTTL {
		return col.topn(ctx, typ, iv, now, lab)
	}
	s, seen, err := col.adhoc(ctx, typ, ids, from, to, iv, lab, false)
	if err != nil && (refused(err) || missing(err)) {
		col.noAdHoc[typ] = now
		if typ == ObjCluster || typ == ObjCNode {
			col.How[typ] = "cluster object"
			return nil, nil, nil // the cluster object's numbers stand in (clusterNow)
		}
		return col.topn(ctx, typ, iv, now, lab)
	}
	return s, seen, err
}

func (col *Collector) adhoc(ctx context.Context, typ string, ids []string, from, to time.Time, iv time.Duration, lab map[string][]metrics.Label, byID bool) ([]metrics.Sample, map[string]bool, error) {
	props := col.props[typ]
	if len(props) == 0 {
		props = defaultProps
	}
	labels := func(id string) []metrics.Label {
		if typ == ObjCluster {
			return lab["*"]
		}
		return lab[id]
	}
	var batches [][]string
	if typ == ObjCluster || !byID && len(ids) > 0 {
		batches = [][]string{nil} // every object of the type in one call
	}
	if byID {
		for i := 0; i < len(ids); i += col.Batch {
			batches = append(batches, ids[i:min(i+col.Batch, len(ids))])
		}
	}
	var out []metrics.Sample
	seen := map[string]bool{}
	var errs []error
	for _, b := range batches {
		pts, units, err := col.c.AdHoc(ctx, typ, props, b, from, to)
		if err != nil {
			if len(errs) == 0 && len(out) == 0 && (refused(err) || missing(err)) {
				return nil, nil, err
			}
			errs = append(errs, err)
			continue
		}
		g, ok := col.unitsSeen[typ]
		if !ok || len(pts) > 0 {
			g = guessUnits(pts, units)
			if len(pts) > 0 {
				col.unitsSeen[typ] = g
			}
		}
		s, sn := bucketed(typ, pts, units, g, iv, to, labels)
		out = append(out, s...)
		for k := range sn {
			seen[k] = true
		}
	}
	col.How[typ] = "ad hoc"
	if typ == ObjCluster && len(out) > 0 {
		seen = map[string]bool{"*": true}
	}
	// Ids answered by name are counted by id.
	if typ != ObjCluster {
		ids2 := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				ids2[id] = true
			}
		}
		for k := range seen {
			if l := lab[k]; l != nil {
				for _, x := range l {
					if x.Name == "volume_id" {
						ids2[x.Value] = true
					}
				}
			}
		}
		if len(ids2) > 0 {
			seen = ids2
		}
	}
	return out, seen, errors.Join(errs...)
}

func (col *Collector) topn(ctx context.Context, typ string, iv time.Duration, now time.Time, lab map[string][]metrics.Label) ([]metrics.Sample, map[string]bool, error) {
	if typ != ObjVolume && typ != ObjView {
		return nil, nil, nil
	}
	n := col.TopN
	if n <= 0 {
		n = 100
	}
	pts, units, err := col.c.TopN(ctx, typ, n)
	if err != nil {
		col.How[typ] = "not on this version"
		if missing(err) || refused(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	col.How[typ] = fmt.Sprintf("top %d (monitors/topn)", n)
	g := guessUnits(pts, units)
	at := now.Truncate(iv)
	for i := range pts {
		pts[i].At = at
	}
	s, seen := bucketed(typ, pts, units, g, iv, at, func(id string) []metrics.Label { return lab[id] })
	return s, seen, nil
}

// clusterNow reads the numbers the cluster object itself carries (rd_iops,
// wr_latency ...), at collection time. Units are found as for analytics.
func (col *Collector) clusterNow(ctx context.Context, inv *Inventory, now time.Time) []metrics.Sample {
	cls, err := col.c.List(ctx, "clusters", nil, fCluster)
	if err != nil || len(cls) == 0 {
		return nil
	}
	p := Point{At: now, Object: "*", Values: map[string]float64{}}
	units := map[string]propUnit{}
	for k, v := range cls[0] {
		if u, ok := classify(k); ok {
			if f, ok := toNum(v); ok {
				p.Values[k], units[k] = f, u
			}
		}
	}
	if len(p.Values) == 0 {
		return nil
	}
	col.How[ObjCluster] = firstNonEmpty(col.How[ObjCluster], "cluster object")
	base := []metrics.Label{metrics.L("instance", inv.Name), metrics.L("cluster", inv.Cluster)}
	var out []metrics.Sample
	g := guessUnits([]Point{p}, units)
	for k, v := range p.Values {
		u := units[k]
		scale := u.scale
		if scale == 0 {
			if strings.HasSuffix(u.metric, "_latency_ms") {
				scale = g.LatencyScale
			} else {
				scale = g.BWScale
			}
		}
		out = append(out, metrics.NewSample("sanset_vast_cluster_"+u.metric, v*scale, now, base...))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// State gives the inventory numbers re-emitted every cycle: capacity, data
// reduction, node states, quota and volume sizes, counts.
func State(inv *Inventory, now time.Time) []metrics.Sample {
	base := []metrics.Label{metrics.L("instance", inv.Name), metrics.L("cluster", inv.Cluster)}
	var out []metrics.Sample
	add := func(name string, v float64, extra ...metrics.Label) {
		out = append(out, metrics.NewSample(name, v, now, append(append([]metrics.Label{}, base...), extra...)...))
	}
	c := inv.Capacity
	for _, x := range []struct {
		n string
		v int64
	}{{"physical_bytes", c.PhysicalBytes}, {"physical_used_bytes", c.PhysicalUsedBytes}, {"logical_bytes", c.LogicalBytes}, {"logical_used_bytes", c.LogicalUsedBytes}} {
		if x.v > 0 {
			// pool: the Capacity page's row name (one pool per cluster).
			add("sanset_vast_cluster_"+x.n, float64(x.v), metrics.L("pool", "physical"))
		}
	}
	if c.DRR > 0 {
		add("sanset_vast_data_reduction_ratio", c.DRR)
	}
	for _, n := range inv.CNodes {
		add("sanset_vast_node_up", boolf(NodeUp(n.State)), metrics.L("kind", "cnode"), metrics.L("node", firstNonEmpty(n.Name, n.ID)), metrics.L("state", n.State))
	}
	for _, n := range inv.DNodes {
		add("sanset_vast_node_up", boolf(NodeUp(n.State)), metrics.L("kind", "dnode"), metrics.L("node", firstNonEmpty(n.Name, n.ID)), metrics.L("state", n.State))
	}
	for _, q := range inv.Quotas {
		l := []metrics.Label{metrics.L("path", q.Path), metrics.L("tenant", q.Tenant)}
		add("sanset_vast_quota_used_bytes", float64(q.UsedBytes), l...)
		if q.HardBytes > 0 {
			add("sanset_vast_quota_hard_bytes", float64(q.HardBytes), l...)
		}
	}
	for _, v := range inv.Volumes {
		l := []metrics.Label{metrics.L("volume", v.Name), metrics.L("volume_id", v.ID), metrics.L("view", v.View), metrics.L("tenant", v.Tenant)}
		add("sanset_vast_volume_size_bytes", float64(v.SizeBytes), l...)
		if v.UsedBytes > 0 {
			add("sanset_vast_volume_used_bytes", float64(v.UsedBytes), l...)
		}
	}
	add("sanset_vast_volumes", float64(len(inv.Volumes)))
	add("sanset_vast_views", float64(len(inv.Views)))
	add("sanset_vast_block_hosts", float64(len(inv.Hosts)))
	qosSamples(inv, add)
	return out
}

func boolf(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// NodeUp says whether a CNode or DNode state is a working one. VMS states:
// ACTIVE, ACTIVATING, RUNNING, ONLINE, ... are up; FAILED, INACTIVE, DOWN,
// UNKNOWN, PHASING_OUT ... are not. An empty state is taken as up.
func NodeUp(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "", "ACTIVE", "ACTIVATING", "RUNNING", "ONLINE", "OK", "HEALTHY", "UP", "ENABLED", "IN_SERVICE":
		return true
	}
	return false
}

func (col *Collector) finish(r Result, t0 time.Time, c0 httpx.Stats, err error) (Result, error) {
	c1 := col.c.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
	if err != nil && len(r.Samples) > 0 {
		r.Pull.Partial = true
	}
	return r, err
}
