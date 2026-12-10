package vcenter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

const step = 5 * time.Minute

// RealtimeKeep is how far back the vCenter keeps 20-second samples (an
// hour; a little less to stay clear of the edge). Older windows are refilled
// from the 5-minute history (kept a day), when the stats level holds them.
const RealtimeKeep = 55 * time.Minute

// RefillStep caps the history one cycle asks for.
const RefillStep = 2 * time.Hour

// CountersEvery is how often the counter list is read again.
const CountersEvery = 24 * time.Hour

// Collector runs one vCenter's cycle. Not safe for concurrent cycles; the
// scheduler never overlaps them.
type Collector struct {
	c   *Client
	src config.Source
	vc  string
	// Dir is the exports folder the vCenter's kuparashit-layout file is
	// written to (the collector's vcenter exports folder); "" writes none.
	Dir string
	// PerfAllowed, when set, says whether this source writes the vCenter's
	// numbers now (false while Aria is preferred and has them: dedupe).
	PerfAllowed func(vc string) bool
	MaxRefill   time.Duration

	mu         sync.Mutex
	inv        *Inventory
	invAt      time.Time
	invErrAt   time.Time
	counters   map[string]Counter
	byKey      map[int]string
	countersAt time.Time
	lastEnd    time.Time
	refill     atomic.Pointer[time.Time]
	missing    []string     // VMs without numbers in the last cycle (after the re-fetch)
	perfOff    bool         // last cycle skipped numbers (Aria preferred)
	covered    atomic.Int64 // unix seconds of the newest point written, 0 while numbers come from Aria
}

// NewCollector builds a collector for a vcenter source.
func NewCollector(c *Client, dir string) *Collector {
	return &Collector{c: c, src: c.src, vc: c.src.VCName(), Dir: dir, MaxRefill: 24 * time.Hour}
}

// VC is the vCenter's name in SANset.
func (col *Collector) VC() string { return col.vc }

// Inventory is the last inventory read (nil before the first).
func (col *Collector) Inventory() *Inventory {
	col.mu.Lock()
	defer col.mu.Unlock()
	return col.inv
}

// SeedLastEnd sets the newest stored sample on a new collector so its
// first cycle refills the hole. Does nothing once a window is known.
func (col *Collector) SeedLastEnd(t time.Time) {
	if col.lastEnd.IsZero() && !t.IsZero() {
		col.lastEnd = t
	}
}

// RefillFrom asks the next cycle to pull again from t (gap checker).
func (col *Collector) RefillFrom(t time.Time) { col.refill.Store(&t) }

// Result of one cycle.
type Result struct {
	Samples []metrics.Sample // numbers, source timestamps
	State   []metrics.Sample // inventory gauges, re-emitted
	Pull    metrics.PullResult
	Commit  func()
	Newest  time.Time
	Wrote   bool // the export file changed
}

// Cycle reads the inventory when due, then the numbers since the last
// stored point.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	c0 := col.c.Stats()
	t0 := time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeVCenter, Instance: col.src.Name, Interval: col.src.Interval.Duration}, Commit: func() {}}
	var newEnd time.Time
	var warn []string
	finish := func(err error) (Result, error) {
		c1 := col.c.Stats()
		r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes
		r.Pull.OK = err == nil
		if last := maxT(col.lastEnd, newEnd); !last.IsZero() && !col.perfOff {
			r.Pull.Lag = now.Sub(last)
		}
		r.Pull.Warn = strings.Join(warn, "; ")
		r.Newest = newEnd
		r.Commit = func() {
			if newEnd.After(col.lastEnd) {
				col.lastEnd = newEnd
			}
			if col.perfOff || col.lastEnd.IsZero() {
				col.covered.Store(0)
			} else {
				col.covered.Store(col.lastEnd.Unix())
			}
		}
		return r, err
	}
	opt := col.src.VCenter
	inv, invErr := col.inventory(ctx, now, &r)
	if inv == nil {
		if invErr == nil {
			invErr = errors.New("no inventory yet")
		}
		return finish(invErr)
	}
	if invErr != nil {
		warn = append(warn, "inventory not read, the last one is used: "+invErr.Error())
		r.Pull.Partial = true
	}
	r.State = append(r.State, col.state(inv, now)...)
	r.Pull.Objects = len(inv.Hosts) + len(inv.VMs) + len(inv.DS)
	if !opt.PerfOn() {
		r.Pull.Progress = 1
		return finish(nil)
	}
	if col.PerfAllowed != nil && !col.PerfAllowed(col.vc) {
		col.perfOff = true
		r.Pull.Progress = 1
		r.Pull.Warn = "VM and host numbers come from Aria (vcenter.prefer_perf: aria); this source reads them when Aria has none"
		return finish(nil)
	}
	col.perfOff = false
	if err := col.loadCounters(ctx, now); err != nil {
		return finish(err)
	}
	from := col.lastEnd
	switch {
	case from.IsZero():
		from = now.Truncate(step).Add(-2 * step) // first cycle: the last complete points
	case now.Sub(from) > col.MaxRefill:
		from = now.Add(-col.MaxRefill).Truncate(step)
	}
	if p := col.refill.Swap(nil); p != nil && p.Before(from) && now.Sub(*p) <= col.MaxRefill {
		from = p.Truncate(step)
	}
	rtFrom := maxT(from, now.Add(-RealtimeKeep).Truncate(step))
	samples, newest, done, total, err := col.perf(ctx, inv, rtFrom, now, 20)
	r.Samples = samples
	newEnd = newest
	if total > 0 {
		r.Pull.Progress = float64(done) / float64(total)
	}
	if err != nil && len(samples) == 0 {
		return finish(err)
	}
	if err != nil {
		r.Pull.Partial = true
		warn = append(warn, err.Error())
	}
	if from.Before(rtFrom) && ctx.Err() == nil { // older than real time keeps: the 5-minute history
		hFrom := maxT(from, rtFrom.Add(-RefillStep))
		hs, _, _, _, herr := col.perf(ctx, inv, hFrom, rtFrom, 300)
		r.Samples = append(r.Samples, hs...)
		if herr != nil {
			warn = append(warn, "history refill: "+herr.Error())
		} else if hFrom.After(from) {
			col.RefillFrom(from) // the rest next cycle
		}
	}
	if len(col.missing) > 0 {
		warn = append(warn, fmt.Sprintf("%d powered-on VMs sent no numbers (asked twice): %s", len(col.missing), preview(col.missing)))
	}
	// Host storage detail the inventory had no time for: a few hosts a cycle,
	// after the numbers, in what is left of the cycle.
	if inv.DetailPending > 0 {
		col.detailCatchUp(ctx, inv, now, &r)
	}
	// Which vCenter this source writes numbers for, and its newest: the API
	// reads these as it reads Aria's (Sources page, stale VM numbers).
	vl := []metrics.Label{metrics.L("instance", col.src.Name), metrics.L("vc", col.vc)}
	r.State = append(r.State, metrics.NewSample("sanset_aria_vcenter_vms", float64(len(inv.VMs)), now, cp(vl)...))
	if n := maxT(col.lastEnd, newEnd); !n.IsZero() {
		r.State = append(r.State, metrics.NewSample("sanset_aria_vcenter_newest_timestamp_seconds", float64(n.Unix()), now, cp(vl)...))
	}
	return finish(nil)
}

// timeBox is the time when frac of what is left before ctx's deadline has
// passed; zero without a deadline.
func timeBox(ctx context.Context, frac float64) time.Time {
	d, ok := ctx.Deadline()
	if !ok {
		return time.Time{}
	}
	return time.Now().Add(time.Duration(frac * float64(time.Until(d))))
}

// detailCatchUp reads pending host storage detail and rewrites the export.
func (col *Collector) detailCatchUp(ctx context.Context, inv *Inventory, now time.Time, r *Result) {
	err := col.c.ReadDetail(ctx, inv, now, timeBox(ctx, 0.5))
	if inv.Detailed == 0 {
		if err != nil {
			slog.Warn("vcenter: host storage detail not read", "instance", col.src.Name, "err", err)
		}
		return
	}
	inv.resolveRDMs()
	if col.Dir != "" && col.src.VCenter.InventoryOn() {
		if wrote, werr := WriteExport(col.Dir, inv.Export()); werr == nil {
			r.Wrote = r.Wrote || wrote
		}
	}
	slog.Info("vcenter: host storage detail read", "instance", col.src.Name, "vc", col.vc, "hosts", inv.Detailed, "pending", inv.DetailPending)
}

func preview(l []string) string {
	if len(l) > 5 {
		return strings.Join(l[:5], ", ") + fmt.Sprintf(" and %d more", len(l)-5)
	}
	return strings.Join(l, ", ")
}

func maxT(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// inventory reads the inventory when due and writes the export.
func (col *Collector) inventory(ctx context.Context, now time.Time, r *Result) (*Inventory, error) {
	col.mu.Lock()
	prev, at, errAt := col.inv, col.invAt, col.invErrAt
	col.mu.Unlock()
	every := col.src.VCenter.InventoryEvery.Duration
	if every <= 0 {
		every = time.Hour
	}
	if prev != nil && now.Sub(at) < every {
		return prev, nil
	}
	if prev != nil && !errAt.IsZero() && now.Sub(errAt) < 15*time.Minute {
		return prev, nil // failed lately: not every cycle
	}
	inv, err := col.c.ReadInventory(ctx, col.vc, col.src.VCenter.PageSize, prev, now, timeBox(ctx, 0.4))
	if err != nil {
		col.mu.Lock()
		col.invErrAt = now
		col.mu.Unlock()
		sources.Problem(config.TypeVCenter, col.src.Name, "inventory", err.Error())
		return prev, err
	}
	// A sharp drop is a vCenter hiccup (an inventory service restarting), not
	// half the estate gone: keep the last until it repeats.
	if prev != nil && len(prev.VMs) > 100 && len(inv.VMs) < len(prev.VMs)/2 && now.Sub(at) < 3*every {
		col.mu.Lock()
		col.invErrAt = now
		col.mu.Unlock()
		err := fmt.Errorf("the vCenter listed %d VMs, %d last time: kept the last list (read again in 15 minutes)", len(inv.VMs), len(prev.VMs))
		sources.Problem(config.TypeVCenter, col.src.Name, "inventory_drop", err.Error())
		return prev, err
	}
	for _, p := range inv.Problems {
		sources.Problem(config.TypeVCenter, col.src.Name, "inventory_part", p)
	}
	if col.Dir != "" && col.src.VCenter.InventoryOn() {
		x := inv.Export()
		wrote, err := WriteExport(col.Dir, x)
		if err != nil {
			return prev, err
		}
		r.Wrote = wrote
		if inv.DupVMs > 0 {
			sources.Problem(config.TypeVCenter, col.src.Name, "duplicate_vm_names", fmt.Sprintf("%d VMs share a name with another VM of this vCenter: only the first is in the topology", inv.DupVMs))
		}
	}
	slog.Info("vcenter: inventory read", "instance", col.src.Name, "vc", col.vc, "hosts", len(inv.Hosts), "vms", len(inv.VMs), "datastores", len(inv.DS), "detail_read", inv.Detailed, "detail_pending", inv.DetailPending, "version", inv.About.Version)
	col.mu.Lock()
	col.inv, col.invAt, col.invErrAt = inv, now, time.Time{}
	col.mu.Unlock()
	return inv, nil
}

// state are the inventory gauges: per host its paths, active paths and
// policy (as Aria's sanset_esx_paths*), and the vCenter's counts.
func (col *Collector) state(inv *Inventory, now time.Time) []metrics.Sample {
	in := col.src.Name
	var out []metrics.Sample
	var dead int
	for _, h := range inv.Hosts {
		l := []metrics.Label{metrics.L("vc", col.vc), metrics.L("host", h.Name), metrics.L("instance", in)}
		total, active := 0, 0
		policies := map[string]int{}
		for n, ps := range h.Paths {
			total += len(ps)
			for _, p := range ps {
				if strings.HasPrefix(p.State, "active") {
					active++
				} else if p.State == "dead" {
					dead++
				}
			}
			if d := h.LUNs[n]; d.PSP != "" {
				policies[d.PSP]++
			}
		}
		if len(h.Paths) == 0 {
			continue
		}
		out = append(out,
			metrics.NewSample("sanset_esx_paths", float64(total), now, cp(l)...),
			metrics.NewSample("sanset_esx_paths_active", float64(active), now, cp(l)...))
		if p := topPolicy(policies); p != "" {
			out = append(out, metrics.NewSample("sanset_esx_multipath_policy", 1, now, append(cp(l), metrics.L("policy", kuparashit.NormPSP(p)))...))
		}
	}
	vcl := func(extra ...metrics.Label) []metrics.Label {
		return append([]metrics.Label{metrics.L("vc", col.vc), metrics.L("instance", in)}, extra...)
	}
	on := 0
	for _, v := range inv.VMs {
		if v.Power == "poweredOn" {
			on++
		}
	}
	out = append(out,
		metrics.NewSample("sanset_vcenter_hosts", float64(len(inv.Hosts)), now, vcl()...),
		metrics.NewSample("sanset_vcenter_vms", float64(len(inv.VMs)), now, vcl()...),
		metrics.NewSample("sanset_vcenter_vms_powered_on", float64(on), now, vcl()...),
		metrics.NewSample("sanset_vcenter_datastores", float64(len(inv.DS)), now, vcl()...),
		metrics.NewSample("sanset_vcenter_paths_dead", float64(dead), now, vcl()...),
		metrics.NewSample("sanset_vcenter_missing_vms", float64(len(col.missing)), now, vcl()...),
		metrics.NewSample("sanset_vcenter_info", 1, now, vcl(metrics.L("version", inv.About.Version), metrics.L("build", inv.About.Build), metrics.L("api_version", inv.About.APIVersion))...))
	return out
}

func cp(l []metrics.Label) []metrics.Label { return append([]metrics.Label(nil), l...) }

func topPolicy(m map[string]int) string {
	best, n := "", 0
	for p, c := range m {
		if c > n || c == n && p < best {
			best, n = p, c
		}
	}
	return best
}

func (col *Collector) loadCounters(ctx context.Context, now time.Time) error {
	if col.counters != nil && now.Sub(col.countersAt) < CountersEvery {
		return nil
	}
	m, err := col.c.ReadCounters(ctx)
	if err != nil {
		if col.counters != nil {
			return nil // keep the old list
		}
		return err
	}
	col.counters, col.countersAt = m, now
	col.byKey = make(map[int]string, len(m))
	for n, c := range m {
		col.byKey[c.Key] = n
	}
	var miss []string
	for _, n := range append(append([]string{}, vmDiskCounters...), lunCounters...) {
		if _, ok := m[n]; !ok {
			miss = append(miss, n)
		}
	}
	if len(miss) > 0 {
		sources.Problem(config.TypeVCenter, col.src.Name, "counters_missing", "the vCenter has no counter "+strings.Join(miss, ", ")+": those numbers stay empty")
	}
	return nil
}

func (col *Collector) ids(names []string, inst string) []MetricID {
	var out []MetricID
	for _, n := range names {
		if c, ok := col.counters[n]; ok {
			out = append(out, MetricID{Counter: c.Key, Instance: inst})
		}
	}
	return out
}

// perf reads the numbers of [from, to): VMs then hosts, in batches.
func (col *Collector) perf(ctx context.Context, inv *Inventory, from, to time.Time, interval int) (out []metrics.Sample, newest time.Time, done, total int, err error) {
	opt := col.src.VCenter
	in := col.src.Name
	vmIDs := col.ids(vmDiskCounters, "*")
	vmIDs = append(vmIDs, col.ids(vmCPUCounters[:1], "")...)
	if _, ok := col.counters[vmCPUCounters[0]]; !ok {
		vmIDs = append(vmIDs, col.ids(vmCPUCounters[1:], "")...)
	}
	if opt.ExtraOn() {
		vmIDs = append(vmIDs, col.ids(vmExtraCounters, "")...)
	}
	var vms []*VM
	for _, v := range inv.VMs {
		if v.Power == "poweredOn" && !v.Template {
			vms = append(vms, v)
		}
	}
	byRef := make(map[string]*VM, len(vms))
	for _, v := range vms {
		byRef[v.Ref] = v
	}
	got := map[string]bool{}
	var errs []error
	vmBatch := func(list []*VM) {
		specs := make([]Spec, 0, len(list))
		for _, v := range list {
			specs = append(specs, Spec{Entity: Ref{Type: "VirtualMachine", Value: v.Ref}, IDs: vmIDs})
		}
		ems, err := col.c.QueryPerf(ctx, specs, from, to, interval)
		if err != nil {
			errs = append(errs, err)
			return
		}
		done++
		for i := range ems {
			v := byRef[ems[i].Entity.Value]
			if v == nil || len(ems[i].Times) == 0 {
				continue
			}
			got[v.Ref] = true
			var n time.Time
			out, n = col.vmPoints(out, &ems[i], v, from, in)
			newest = maxT(newest, n)
		}
	}
	nb := max(opt.VMBatch, 1)
	total = (len(vms)+nb-1)/nb + (len(inv.Hosts)+max(opt.HostBatch, 1)-1)/max(opt.HostBatch, 1)
	for i := 0; i < len(vms) && ctx.Err() == nil; i += nb {
		vmBatch(vms[i:min(len(vms), i+nb)])
	}
	// Rule 4: the VMs that came back without numbers are asked once more, in small batches.
	if interval == 20 && ctx.Err() == nil {
		var miss []*VM
		for _, v := range vms {
			if !got[v.Ref] {
				miss = append(miss, v)
			}
		}
		if len(miss) > 0 && len(miss) < len(vms) {
			for i := 0; i < len(miss) && ctx.Err() == nil; i += 20 {
				vmBatch(miss[i:min(len(miss), i+20)])
			}
		}
		col.missing = col.missing[:0]
		for _, v := range miss {
			if !got[v.Ref] {
				col.missing = append(col.missing, v.Name)
			}
		}
		sort.Strings(col.missing)
	}
	hs, hn, hd, herr := col.hostPerf(ctx, inv, from, to, interval)
	out = append(out, hs...)
	done += hd
	newest = maxT(newest, hn)
	if herr != nil {
		errs = append(errs, herr)
	}
	if ctx.Err() != nil {
		errs = append(errs, fmt.Errorf("cycle time ran out after %d of %d batches: %w", done, total, ctx.Err()))
	}
	return out, newest, done, total, errors.Join(errs...)
}

func (col *Collector) vmPoints(out []metrics.Sample, em *EntityMetrics, v *VM, after time.Time, in string) ([]metrics.Sample, time.Time) {
	s := vmSamples(em, col.byKey, v.CPUs)
	lab := func() []metrics.Label {
		return []metrics.Label{metrics.L("vm", v.Name), metrics.L("vc", col.vc), metrics.L("aria_id", col.vc+"/"+v.Ref), metrics.L("instance", in)}
	}
	var newest, n time.Time
	for _, x := range []struct {
		vals       []float64
		name, peak string
	}{
		{s.rLat, "sanset_vm_read_latency_ms", "sanset_vm_read_latency_peak_ms"},
		{s.wLat, "sanset_vm_write_latency_ms", "sanset_vm_write_latency_peak_ms"},
		{s.rIOPS, "sanset_vm_read_iops", "sanset_vm_read_iops_peak"},
		{s.wIOPS, "sanset_vm_write_iops", "sanset_vm_write_iops_peak"},
		{s.rKB, "sanset_vm_read_kbps", "sanset_vm_read_kbps_peak"},
		{s.wKB, "sanset_vm_write_kbps", "sanset_vm_write_kbps_peak"},
		{s.oio, "sanset_vm_outstanding_io", ""},
		{s.ready, "sanset_vm_cpu_ready_pct", ""},
	} {
		out, n = emit(out, em.Times, x.vals, step, after, x.name, x.peak, lab())
		newest = maxT(newest, n)
	}
	// read and write together: only the peak (Aria's sanset_vm_latency_peak_ms)
	for b, x := range points(em.Times, s.lat, step, after) {
		out = append(out, metrics.NewSample("sanset_vm_latency_peak_ms", round2(x.max), b, lab()...))
	}
	names := make([]string, 0, len(s.extra))
	for k := range s.extra {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		out, _ = emit(out, em.Times, s.extra[k], step, after, k, "", lab())
	}
	return out, newest
}

// hostPerf reads the hosts' HBA, per-LUN, CPU and memory numbers. Per-LUN
// numbers are asked for the LUNs the host's VMs use first, up to host_luns.
func (col *Collector) hostPerf(ctx context.Context, inv *Inventory, from, to time.Time, interval int) (out []metrics.Sample, newest time.Time, done int, err error) {
	opt := col.src.VCenter
	in := col.src.Name
	used := col.usedLUNs(inv)
	var hosts []*Host
	for _, h := range inv.Hosts {
		if h.State == "" || h.State == "connected" {
			hosts = append(hosts, h)
		}
	}
	byRef := map[string]*Host{}
	hbaIDs := col.ids(hbaCounters, "*")
	hostIDs := col.ids(hostCounters, "")
	var errs []error
	nb := max(opt.HostBatch, 1)
	for i := 0; i < len(hosts) && ctx.Err() == nil; i += nb {
		var specs []Spec
		for _, h := range hosts[i:min(len(hosts), i+nb)] {
			byRef[h.Ref] = h
			ids := append(append([]MetricID{}, hbaIDs...), hostIDs...)
			if opt.HostLUNs > 0 {
				for _, n := range hostLUNs(h, used[h.Ref], opt.HostLUNs) {
					ids = append(ids, col.ids(lunCounters, n)...)
				}
			}
			specs = append(specs, Spec{Entity: Ref{Type: "HostSystem", Value: h.Ref}, IDs: ids})
		}
		ems, err := col.c.QueryPerf(ctx, specs, from, to, interval)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		done++
		for j := range ems {
			h := byRef[ems[j].Entity.Value]
			if h == nil {
				continue
			}
			var n time.Time
			out, n = col.hostPoints(out, &ems[j], h, from, in)
			newest = maxT(newest, n)
		}
	}
	return out, newest, done, errors.Join(errs...)
}

func (col *Collector) hostPoints(out []metrics.Sample, em *EntityMetrics, h *Host, after time.Time, in string) ([]metrics.Sample, time.Time) {
	wwpn := map[string]string{}
	for _, a := range h.HBAs {
		wwpn[a.Device] = a.WWPN
	}
	var newest, n time.Time
	for _, s := range em.Series {
		name := col.byKey[s.Counter]
		var m string
		var l []metrics.Label
		switch {
		case hbaMetric[name] != "" && s.Instance != "":
			w, fc := wwpn[s.Instance]
			if !fc && len(wwpn) > 0 {
				continue // not an FC adapter
			}
			m, l = hbaMetric[name], []metrics.Label{metrics.L("vc", col.vc), metrics.L("host", h.Name), metrics.L("hba", s.Instance), metrics.L("wwpn", w), metrics.L("instance", in)}
		case lunMetric[name] != "" && s.Instance != "":
			m, l = lunMetric[name], []metrics.Label{metrics.L("vc", col.vc), metrics.L("host", h.Name), metrics.L("naa", kuparashit.NormNAA(s.Instance)), metrics.L("instance", in)}
		case hostMetric[name] != "" && s.Instance == "":
			vals := make([]float64, len(s.Values))
			for i, v := range s.Values {
				vals[i] = v
				if v >= 0 {
					vals[i] = percent(v)
				}
			}
			out, n = emit(out, em.Times, vals, step, after, hostMetric[name], "", []metrics.Label{metrics.L("vc", col.vc), metrics.L("host", h.Name), metrics.L("instance", in)})
			newest = maxT(newest, n)
			continue
		default:
			continue
		}
		out, n = emit(out, em.Times, s.Values, step, after, m, "", l)
		newest = maxT(newest, n)
	}
	return out, newest
}

// usedLUNs are, per host ref, the devices its VMs use (datastore extents, RDMs).
func (col *Collector) usedLUNs(inv *Inventory) map[string][]string {
	out := map[string][]string{}
	for _, v := range inv.VMs {
		if v.Power != "poweredOn" {
			continue
		}
		for _, r := range v.DS {
			if d := inv.DSOf(r); d != nil {
				out[v.Host] = append(out[v.Host], d.Extents...)
			}
		}
		for _, k := range v.Disks {
			if k.RDM != "" {
				out[v.Host] = append(out[v.Host], k.RDM)
			}
		}
	}
	return out
}

// hostLUNs: the host's devices its VMs use first, then the others, up to max.
func hostLUNs(h *Host, used []string, limit int) []string {
	sees := map[string]bool{}
	for _, n := range h.LUNsOf() {
		sees[n] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, n := range used {
		if sees[n] && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	if len(out) < limit {
		for _, n := range h.LUNsOf() {
			if !seen[n] && len(out) < limit {
				out = append(out, n)
			}
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Covered says whether this source read the vCenter's numbers lately
// (since), for the Aria dedupe.
func (col *Collector) Covered(since time.Time) bool {
	t := col.covered.Load()
	return t > 0 && time.Unix(t, 0).After(since)
}
