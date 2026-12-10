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
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// Collector runs the 5-minute Aria cycle. Not safe for concurrent cycles;
// the scheduler never overlaps them.
type Collector struct {
	c         *Client
	MaxRefill time.Duration // how far back a refill may reach, default 24h
	// RefillStep caps the refill window one cycle asks for, default 30m. A
	// refill of a day for 18k VMs in one cycle is ~40M samples (over 10 GB)
	// and ran the collector out of memory in the full-scale simulation; a
	// 1-hour step peaked at 700 MB per Aria, 30 minutes at about 350 MB.
	// Each cycle pulls the current window first and then one refill step if
	// time is left, so current data keeps flowing during a catch-up.
	RefillStep time.Duration
	// VCNames returns the kuparashit vCenter names (the topology's), which
	// each VM's Aria vCenter is matched to; nil leaves every vc empty unless
	// aria.vcenters maps it.
	VCNames func() []string
	// VMVCs returns the kuparashit vCenters that have a VM of this name
	// (any case); nil turns the name fallback off (vcfallback.go).
	VMVCs func(name string) []string
	// vcVote / vmVC: vCenters found by VM name (fallbackVCs); byNameVMs
	// counts the single VMs mapped that way.
	vcVote, vmVC map[string]string
	byNameVMs    int
	// Hosts returns the kuparashit ESXi hosts (vCenter, name, WWPNs, LUNs)
	// the Aria HostSystems are matched to (hosts.go); nil leaves them
	// under Aria's names with no per-LUN stats.
	Hosts func() []KupHost
	h     *hostCol // ESXi host paths and latency (hosts.go)

	res []Resource
	// aliasTried: when an alias was last looked for, per empty key (keyalias.go).
	aliasTried map[string]time.Time
	peakAt     time.Time // when the peak keys were last looked for (peakkeys.go)
	byID       map[string]Resource
	resAt      time.Time
	adapters   []Resource        // vCenter adapter instances, listed with the resources
	vcKey      string            // the names and adapters vcOf was built from
	vcOf       map[string]string // lower-case VMEntityVCID -> kuparashit vCenter name
	lastEnd    time.Time         // newest source timestamp stored so far
	// vcNewest is the newest stored source timestamp per vCenter (lower-case
	// VMEntityVCID). A vCenter whose Aria collector (a remote collector or
	// cloud proxy) publishes later than the others keeps the window open
	// back to its own newest sample, so its late samples are still read.
	vcNewest map[string]time.Time
	wideAt   time.Time // last cycle that looked back a whole step for vCenters never read
	gapFrom  time.Time // pending refill range [gapFrom, gapTo); zero when none
	gapTo    time.Time
	refill   atomic.Pointer[time.Time]
	// refused are VMs the stats query refused (QueryBatch): left out of
	// the cycles until the next complete resource list, so one VM deleted
	// since the hourly list costs one split, not one every cycle.
	refused   map[string]bool
	refusedAt time.Time // when refused started; asked again after an hour in any case
	// notExisting is how many listed VMs Aria marks NOT_EXISTING (left out).
	notExisting int
	// Skip, when set, says a vCenter's numbers are read by a vcenter source
	// now (read directly, vcenter.prefer_perf: direct): its VMs and hosts
	// are not asked here, so no VM is counted twice and Aria is not loaded
	// for nothing. Nil: every vCenter is read.
	Skip    func(vc string) bool
	skipped int
	// empty are VMs that came back with no numbers in the last cycle, also
	// after the re-fetch (powered off, templates, a stopped adapter). They are
	// still asked in their batch every cycle, but not re-fetched again:
	// before, every one of them cost a second query every cycle.
	empty map[string]bool
	// emptyKeys are configured stat keys no VM had a value for (reported
	// once, when a key goes empty).
	emptyKeys map[string]bool
}

// NewCollector wraps a client.
func NewCollector(c *Client) *Collector {
	return &Collector{c: c, MaxRefill: 24 * time.Hour, RefillStep: 30 * time.Minute}
}

// RefillFrom asks the next cycle to pull again from t (the gap checker
// found missing buckets). Safe to call from any goroutine.
func (col *Collector) RefillFrom(t time.Time) { metrics.AskRefill(&col.refill, t) }

// SeedLastEnd tells a fresh collector (after a restart or a leader failover)
// the newest source timestamp already stored, read from the metrics store, so
// its first cycle refills the hole instead of leaving it to the gap checker.
// Does nothing once a window is known. Call from the cycle goroutine.
func (col *Collector) SeedLastEnd(t time.Time) {
	if col.lastEnd.IsZero() && !t.IsZero() {
		col.lastEnd = t
	}
}

// Result of one cycle.
type Result struct {
	Samples []metrics.Sample // performance, source timestamps
	State   []metrics.Sample // inventory counts
	Pull    metrics.PullResult
	// Commit moves the stored window forward. Call it only after Samples
	// were written: a failed write then asks for the same window again.
	Commit func()
	// Newest is the newest current source timestamp in Samples (zero if none).
	Newest time.Time
}

// Cycle pulls the current window, then refills older gaps with the time left.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := col.c.src
	c0 := col.c.http.Stats()
	t0 := time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeAria, Instance: src.Name}, Commit: func() {}}
	var newEnd, gapDone time.Time  // applied by Commit, after the write
	var vcEnd map[string]time.Time // newest per vCenter in this cycle, applied by Commit
	finish := func(err error) (Result, error) {
		c1 := col.c.http.Stats()
		r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
		if last := maxTime(col.lastEnd, newEnd); !last.IsZero() {
			r.Pull.Lag = now.Sub(last)
		}
		r.Newest = newEnd
		r.Commit = func() { col.commit(newEnd, gapDone, vcEnd) }
		return r, err
	}

	if err := col.c.Login(ctx); err != nil {
		return finish(err)
	}
	defer col.c.Logout(context.WithoutCancel(ctx))
	if col.c.learn.once("release") {
		// Optional: the release picks the first token scheme (no 401 first).
		if rel := col.c.ReleaseName(ctx); rel != "" {
			slog.Info("aria: release", "instance", col.c.src.Name, "release", rel)
		}
	}

	// Resource IDs are cached for an hour; the 5-minute cycle only asks for numbers.
	if col.res == nil || now.Sub(col.resAt) >= time.Hour {
		res, total, err := col.c.ListResources(ctx)
		if err != nil && col.res == nil && len(res) == 0 {
			return finish(fmt.Errorf("list resources: %w", err))
		}
		complete := err == nil && len(res) >= total
		if complete {
			live, gone := liveOnly(res)
			col.notExisting = gone
			if gone > 0 {
				slog.Info("aria: VMs Aria marks NOT_EXISTING (deleted in vCenter, kept by Aria until its retention ends): left out",
					"instance", src.Name, "vms", gone, "of", len(res))
			}
			col.setResources(live)
			col.resAt = now
			col.refused = nil // a new list: every VM in it is asked again
		} else if len(res) > 0 {
			// VMs created or deleted while paging (36k VMs: often), or a
			// page that failed. Not the whole list: add what came to the
			// list we have, so no VM is dropped and new ones get numbers,
			// and list again next cycle (resAt does not move). Before, the
			// first list after a start that came back short left this Aria
			// with no VMs, and no numbers, until a list matched its total.
			// A VM now NOT_EXISTING replaces its live entry, then goes.
			merged, _ := liveOnly(mergeResources(col.res, res))
			col.setResources(merged)
			slog.Warn("aria: resource list incomplete, merged with the last one; listing again next cycle",
				"instance", src.Name, "announced", total, "received", len(res), "err", err)
		}
		if complete || col.adapters == nil {
			// One more short list per hour: which vCenter each VCID is.
			if ad, err := col.c.ListAdapters(ctx); err != nil {
				slog.Warn("aria: vCenter adapter instances", "instance", src.Name, "err", err)
			} else {
				col.adapters = ad
			}
			col.mapVCenters()
			col.fallbackVCs()
			if complete {
				col.logUnmapped()
			}
			if h := col.adapterHint(); h != "" { // once per list (hourly)
				sources.Problem(config.TypeAria, src.Name, "adapter_not_collecting", strings.TrimPrefix(h, "; "))
			}
		}
	}
	col.mapVCenters() // the vCenter names may have arrived since (first topology build)
	col.fallbackVCs()
	r.State = append(r.State, metrics.NewSample("sanset_aria_resources", float64(len(col.res)), now,
		metrics.L("instance", src.Name), metrics.L("kind", src.Aria.ResourceKind)))
	r.State = append(r.State, metrics.NewSample("sanset_aria_resources_not_existing", float64(col.notExisting), now,
		metrics.L("instance", src.Name), metrics.L("kind", src.Aria.ResourceKind)))
	// Which vCenters this Aria reports: the API marks only their VMs stale
	// when this Aria stops.
	perVC := map[string]int{}
	for _, x := range col.res {
		if vc := col.VC(x); vc != "" && (col.Skip == nil || !col.Skip(vc)) { // not those read directly
			perVC[vc]++
		}
	}
	for vc, n := range perVC {
		r.State = append(r.State, metrics.NewSample("sanset_aria_vcenter_vms", float64(n), now,
			metrics.L("instance", src.Name), metrics.L("vc", vc)))
	}

	iv := src.Interval.Duration
	if col.refused != nil && now.Sub(col.refusedAt) >= time.Hour {
		col.refused = nil // lists that never complete must not keep them out for good
	}
	ids := make([]string, 0, len(col.res))
	unmapped := 0
	col.skipped = 0
	for _, x := range col.res { // NOT_EXISTING ones were left out at listing (liveOnly)
		if col.VC(x) == "" {
			unmapped++
		} else if col.Skip != nil && col.Skip(col.VC(x)) {
			col.skipped++ // read directly from its vCenter (dedupe)
			continue
		}
		if !col.refused[x.ID] { // refused by the stats query: not asked again until the next list
			ids = append(ids, x.ID)
		}
	}
	// VMs whose vCenter is unknown carry vc="": the VM page finds their
	// numbers only when the name is unique in the estate. Counted every
	// cycle (logged once per list by logUnmapped).
	r.State = append(r.State,
		metrics.NewSample("sanset_aria_unmapped_vms", float64(unmapped), now, metrics.L("instance", src.Name)),
		metrics.NewSample("sanset_aria_vms_read_directly", float64(col.skipped), now, metrics.L("instance", src.Name)))
	for _, a := range col.adapters {
		v := 1.0
		if !a.Collecting() || a.Gone {
			v = 0
		}
		r.State = append(r.State, metrics.NewSample("sanset_aria_adapter_collecting", v, now,
			metrics.L("instance", src.Name), metrics.L("vc", col.adapterName(a))))
	}

	// Current first. After an outage the current window is the last two
	// intervals; the older part becomes a refill gap, pulled below with the
	// time left in this cycle. Current data never waits behind a refill.
	// A source clock ahead of ours must not push the window into our future:
	// lastEnd counts as at most now.
	last := col.lastEnd
	if last.After(now) {
		last = now
	}
	begin := last.Add(-iv) // one interval overlap: resources publish at slightly different times
	if last.IsZero() {
		begin = now.Add(-2 * iv)
	} else if late := col.lateStart(now); !late.IsZero() && late.Before(begin) {
		begin = late
	}
	if cur := now.Add(-2 * iv); col.RefillStep > 0 && now.Sub(begin) > col.RefillStep {
		col.addGap(begin, cur)
		begin = cur
	}
	if t := col.refill.Swap(nil); t != nil {
		col.addGap(*t, begin)
	}
	if col.gapTo.After(begin) {
		col.gapTo = begin
	}
	if floor := now.Add(-col.MaxRefill); col.gapFrom.Before(floor) {
		col.gapFrom = floor
	}
	if !col.gapFrom.Before(col.gapTo) {
		col.gapFrom, col.gapTo = time.Time{}, time.Time{}
	}

	t1 := time.Now()
	f, err := col.fetch(ctx, ids, begin, now)
	samples, missing := f.samples, f.missing
	col.noteFetch(f, now)
	// No-gap rule 4: re-fetch resources that came back empty, once. Not
	// those already empty last cycle after their re-fetch: a powered-off
	// VM or a template stays empty, and a second query for each of them
	// every cycle is load for nothing (they are still asked in the batch).
	// Nor those Aria says it receives no data for, and none at all when most
	// came back empty: then Aria has no numbers to give (an adapter that
	// stopped), and asking again only doubles the calls of every cycle.
	if err == nil && len(missing) > 0 {
		var again, still []string
		for _, id := range missing {
			if x, ok := col.byID[id]; col.empty[id] || ok && !x.Collecting() || len(missing) > len(ids)/2 {
				still = append(still, id)
			} else {
				again = append(again, id)
			}
		}
		if len(again) > 0 {
			f2, err2 := col.fetch(ctx, again, begin, now)
			col.noteFetch(f2, now)
			samples = append(samples, f2.samples...)
			still = append(append(still, f2.missing...), f2.refused...)
			err = err2
		}
		missing = still
	}
	if err == nil {
		col.empty = make(map[string]bool, len(missing))
		for _, id := range missing {
			col.empty[id] = true
		}
		r.State = append(r.State, col.checkKeys(samples, now)...)
		col.findAliases(ctx, samples, now)
	}
	// ESXi hosts: paths (hourly properties) and HBA and per-LUN latency
	// (hosts.go). Their own failure never fails the VM numbers.
	var hs, hst []metrics.Sample
	var herr error
	if !httpx.IsUnavailable(err) { // Aria busy: not more calls this cycle
		hs, hst, herr = col.hostCycle(ctx, now)
	}
	r.Samples, r.State = append(r.Samples, hs...), append(r.State, hst...)
	if herr != nil {
		slog.Warn("aria: ESXi host paths and latency", "instance", src.Name, "err", herr)
		sources.Problem(config.TypeAria, src.Name, "host_stats", "ESXi host paths and HBA latency not read this cycle: "+sources.Explain(herr))
	}
	r.Pull.Progress = float64(f.done) / float64(max(f.total, 1))
	r.Pull.Objects = len(ids) - len(missing) - len(f.refused)
	r.State = append(r.State, metrics.NewSample("sanset_pull_missing_objects", float64(len(missing)), now,
		metrics.L("source", config.TypeAria), metrics.L("instance", src.Name)))
	var newest time.Time
	r.Samples, newest = col.append(r.Samples, samples)
	if err == nil {
		newEnd = newest
		vcEnd = col.newestPerVC(samples)
	}
	// How old each vCenter's newest numbers are: one Aria can be fine while
	// one of its vCenter adapters stopped collecting (password, certificate).
	for vc, t := range col.vcAges(vcEnd) {
		r.State = append(r.State, metrics.NewSample("sanset_aria_vcenter_newest_timestamp_seconds", float64(t.Unix()), now,
			metrics.L("instance", src.Name), metrics.L("vc", vc)))
	}
	if err != nil {
		// The window does not move; the next cycle asks again from the same
		// point (and turns it into a refill gap if it grew too long).
		return finish(err)
	}
	// Aria answered every batch, but is it collecting? An adapter or a
	// collector that stopped still answers 200, with no numbers or with old
	// ones. That is not a success: the Sources page must say why the VM
	// pages have no latency, instead of "healthy".
	if serr := col.staleness(ids, samples, newest, now); serr != nil {
		slog.Warn("aria: answers but sends no new numbers", "instance", src.Name, "err", serr)
		return finish(serr)
	}

	// Refill with what is left: one step of at most RefillStep, oldest first,
	// only if the time left before the cycle deadline covers its estimate.
	if !col.gapFrom.IsZero() && col.refillFits(ctx, time.Since(t1), now.Sub(begin)) {
		end := col.gapFrom.Add(col.RefillStep)
		if col.RefillStep <= 0 || end.After(col.gapTo) {
			end = col.gapTo
		}
		old, rerr := col.fetch(ctx, ids, col.gapFrom, end)
		col.noteFetch(old, now)
		r.Samples, _ = col.append(r.Samples, old.samples)
		if rerr != nil {
			// Current data is in; the refill tries the same step next cycle.
			slog.Warn("aria refill step", "source", src.Name, "from", col.gapFrom, "to", end, "err", rerr)
		} else {
			gapDone = end // the step counts as done once its samples are written
		}
	}
	behind := 0.0 // what stays pending once this cycle is written
	if from := maxTime(col.gapFrom, gapDone); !col.gapFrom.IsZero() && from.Before(col.gapTo) {
		behind = col.gapTo.Sub(from).Seconds()
	}
	r.State = append(r.State, metrics.NewSample("sanset_pull_refill_pending_seconds", behind, now,
		metrics.L("source", config.TypeAria), metrics.L("instance", src.Name)))
	return finish(nil)
}

// lateStart is where the current window must start so that a vCenter
// published late by its Aria collector is read again from its own newest
// sample: the oldest per-vCenter newest that is still within a refill step
// of now. A vCenter further behind has stopped (adapter down), not lagging;
// it must not hold every cycle's window open. Zero when none.
func (col *Collector) lateStart(now time.Time) time.Time {
	iv := col.c.src.Interval.Duration
	span := col.RefillStep
	if span <= 0 {
		span = 6 * iv
	}
	// A vCenter with VMs but no sample stored yet may be one published so
	// late that it was never in a window: once an hour, look back almost a
	// whole step (not past it: that would become a refill) to find it.
	if now.Sub(col.wideAt) >= time.Hour && span > 2*iv {
		for _, x := range col.res {
			if _, ok := col.vcNewest[strings.ToLower(x.VCID)]; !ok {
				col.wideAt = now
				return now.Add(-span + iv)
			}
		}
	}
	var out time.Time
	for _, t := range col.vcNewest {
		if now.Sub(t) >= span {
			continue
		}
		if out.IsZero() || t.Before(out) {
			out = t
		}
	}
	return out
}

// checkKeys counts this cycle's samples per configured stat key. A key no
// VM had a value for, while others had, is not collected by this Aria (a
// version that does not know it, a key named differently, a policy that
// turned it off): its numbers are missing everywhere, and nothing said so.
// Reported once when it goes empty; the per-key count is a gauge.
func (col *Collector) checkKeys(in []Sample, now time.Time) []metrics.Sample {
	src := col.c.src
	per := map[string]int{}
	for _, s := range in {
		per[s.Key]++
	}
	var out []metrics.Sample
	for _, k := range src.Aria.StatKeys {
		out = append(out, metrics.NewSample("sanset_aria_stat_key_samples", float64(per[k]), now,
			metrics.L("instance", src.Name), metrics.L("key", k)))
		if len(in) == 0 {
			continue // nothing came at all: not about one key
		}
		if per[k] > 0 {
			delete(col.emptyKeys, k)
			continue
		}
		if col.emptyKeys[k] {
			continue
		}
		if col.emptyKeys == nil {
			col.emptyKeys = map[string]bool{}
		}
		col.emptyKeys[k] = true
		sources.Problem(config.TypeAria, src.Name, "stat_key_empty", emptyKeyLine(k, len(col.res)))
	}
	return out
}

// emptyKeyLine is the plain line for a stat key without values.
func emptyKeyLine(key string, _ int) string {
	return fmt.Sprintf("stat key %s: no samples on this Aria (may not exist on this version)", key)
}

// liveOnly leaves out the resources Aria marks NOT_EXISTING; n is how many.
func liveOnly(res []Resource) (live []Resource, n int) {
	live = make([]Resource, 0, len(res))
	for _, x := range res {
		if x.Gone {
			n++
			continue
		}
		live = append(live, x)
	}
	return live, n
}

// newestPerVC is the newest sample time per vCenter (lower-case VCID).
func (col *Collector) newestPerVC(in []Sample) map[string]time.Time {
	out := map[string]time.Time{}
	for _, s := range in {
		id := strings.ToLower(col.byID[s.ResourceID].VCID)
		if s.Time.After(out[id]) {
			out[id] = s.Time
		}
	}
	return out
}

// vcAges is the newest sample time per mapped vCenter name, stored and
// pending (this cycle's) together. vCenters not mapped to a name are left
// out.
func (col *Collector) vcAges(pending map[string]time.Time) map[string]time.Time {
	out := map[string]time.Time{}
	for _, m := range []map[string]time.Time{col.vcNewest, pending} {
		for id, t := range m {
			vc := col.vcOf[id]
			if vc == "" {
				continue
			}
			if t.After(out[vc]) {
				out[vc] = t
			}
		}
	}
	return out
}

// setResources makes res the VM list.
func (col *Collector) setResources(res []Resource) {
	col.res = res
	col.byID = make(map[string]Resource, len(res))
	for _, x := range res {
		col.byID[x.ID] = x
	}
}

// mergeResources is old with the entries of add (new ones appended, known
// ones updated: a renamed VM takes its new name).
func mergeResources(old, add []Resource) []Resource {
	at := make(map[string]int, len(old)+len(add))
	out := make([]Resource, 0, len(old)+len(add))
	for _, list := range [][]Resource{old, add} {
		for _, x := range list {
			if i, ok := at[x.ID]; ok {
				out[i] = x
				continue
			}
			at[x.ID] = len(out)
			out = append(out, x)
		}
	}
	return out
}

// addGap widens the pending refill range to cover [from, to).
func (col *Collector) addGap(from, to time.Time) {
	if !from.Before(to) {
		return
	}
	if col.gapFrom.IsZero() || from.Before(col.gapFrom) {
		col.gapFrom = from
	}
	if to.After(col.gapTo) {
		col.gapTo = to
	}
}

// refillFits says whether a refill step should start. Its cost is estimated
// from the current pull, scaled by window length (a 30-minute step against a
// 10-minute current window costs about three times as much).
func (col *Collector) refillFits(ctx context.Context, took, curWin time.Duration) bool {
	dl, ok := ctx.Deadline()
	if !ok {
		return true
	}
	est := took
	if curWin > 0 && col.RefillStep > curWin {
		est = time.Duration(float64(took) * float64(col.RefillStep) / float64(curWin))
	}
	return time.Until(dl) > est
}

// append converts samples and returns the newest source timestamp among them.
func (col *Collector) append(out []metrics.Sample, in []Sample) ([]metrics.Sample, time.Time) {
	src := col.c.src
	var newest time.Time
	for _, s := range in {
		res := col.byID[s.ResourceID]
		out = append(out, metrics.NewSample(MetricName(s.Key), s.Value, s.Time,
			metrics.L("vm", res.Name), metrics.L("vc", col.VC(res)), metrics.L("aria_id", s.ResourceID), metrics.L("instance", src.Name)))
		if s.Time.After(newest) {
			newest = s.Time
		}
	}
	return out, newest
}

// commit applies a written cycle: the current window ends at newEnd, and
// the refill range starts at gapDone.
func (col *Collector) commit(newEnd, gapDone time.Time, vcEnd map[string]time.Time) {
	if col.h != nil && col.h.pendingEnd.After(col.h.lastEnd) {
		col.h.lastEnd = col.h.pendingEnd // ESXi host stats (hosts.go)
	}
	if newEnd.After(col.lastEnd) {
		col.lastEnd = newEnd
	}
	for id, t := range vcEnd {
		if col.vcNewest == nil {
			col.vcNewest = map[string]time.Time{}
		}
		if t.After(col.vcNewest[id]) {
			col.vcNewest[id] = t
		}
	}
	// Forget vCenters gone longer than a refill reaches.
	for id, t := range col.vcNewest {
		if col.lastEnd.Sub(t) > col.MaxRefill && col.MaxRefill > 0 {
			delete(col.vcNewest, id)
		}
	}
	if !gapDone.IsZero() && gapDone.After(col.gapFrom) && !col.gapFrom.IsZero() {
		if col.gapFrom = gapDone; !col.gapFrom.Before(col.gapTo) {
			col.gapFrom, col.gapTo = time.Time{}, time.Time{}
		}
	}
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// VC is the kuparashit vCenter name of a VM resource, "" when unknown.
func (col *Collector) VC(r Resource) string {
	id := strings.ToLower(r.VCID)
	if v := col.vcOf[id]; v != "" {
		return v
	}
	if v := col.vcVote[id]; v != "" {
		return v
	}
	return col.vmVC[r.ID]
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
	var none, notInKup, shared int
	ids := map[string]bool{}
	for _, x := range col.res {
		if col.VC(x) != "" {
			continue
		}
		none++
		ids[x.VCID] = true
		if col.VMVCs != nil {
			switch len(col.VMVCs(x.Name)) {
			case 0:
				notInKup++
			default:
				shared++
			}
		}
	}
	if col.byNameVMs > 0 || len(col.vcVote) > 0 {
		slog.Info("aria: vCenter found by VM name", "instance", col.c.src.Name,
			"vms", col.byNameVMs, "vcids", len(col.vcVote))
	}
	if none == 0 {
		return
	}
	var unknown []string
	for id := range ids {
		if id == "" {
			id = "(empty)"
		}
		unknown = append(unknown, id)
	}
	sort.Strings(unknown)
	if len(unknown) > 5 {
		unknown = append(unknown[:5], fmt.Sprintf("+%d more", len(unknown)-5))
	}
	why := ""
	if col.VMVCs != nil {
		why = fmt.Sprintf("; %d not in kuparashit (a vCenter kuparashit does not export?), %d named alike in several vCenters", notInKup, shared)
	}
	slog.Warn("aria: VMs without a vCenter (map them with aria.vcenters)", "instance", col.c.src.Name,
		"vms", none, "of", len(col.res), "adapters", len(col.adapters), "vcids", strings.Join(unknown, ","),
		"not_in_kuparashit", notInKup, "name_in_several", shared)
	sources.Problem(config.TypeAria, col.c.src.Name, "vc_unmapped", fmt.Sprintf(
		"%d of %d VMs have no vCenter (VCIDs %s%s): their numbers are still stored and reach a VM page when the VM name is unique; map the VCIDs with aria.vcenters",
		none, len(col.res), strings.Join(unknown, ","), why))
}

// fetched is what fetch brought back.
type fetched struct {
	samples     []Sample
	missing     []string // asked, answered with nothing
	refused     []string // in a half batch Aria refused twice (QueryBatch)
	refusedErr  error
	skipped     Skipped
	done, total int // batches
}

// fetch runs batches in parallel up to the session budget.
func (col *Collector) fetch(ctx context.Context, ids []string, begin, end time.Time) (f fetched, err error) {
	batches := chunk(ids, col.c.src.Aria.BatchSize)
	f.total = len(batches)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var noSplit atomic.Bool
	sem := make(chan struct{}, col.c.src.Budget.MaxSessions)
	for _, b := range batches {
		sem <- struct{}{}
		mu.Lock()
		stop := httpx.IsUnavailable(err)
		mu.Unlock()
		if stop {
			// Aria answered 503, also after retries: the other batches
			// would meet the same answer. They count as not done; the
			// window stays and the next cycle asks again.
			<-sem
			break
		}
		wg.Add(1)
		go func(b []string) {
			defer wg.Done()
			defer func() { <-sem }()
			a, e := col.c.QueryBatch(ctx, b, begin, end, &noSplit)
			mu.Lock()
			defer mu.Unlock()
			if e != nil {
				if err == nil {
					err = e
				}
				return
			}
			f.done++
			f.samples = append(f.samples, a.Samples...)
			f.skipped.add(a.Skipped)
			f.refused = append(f.refused, a.Refused...)
			if f.refusedErr == nil {
				f.refusedErr = a.RefusedErr
			}
			refused := make(map[string]bool, len(a.Refused))
			for _, id := range a.Refused {
				refused[id] = true
			}
			for _, id := range b {
				if !a.Seen[id] && !refused[id] {
					f.missing = append(f.missing, id)
				}
			}
		}(b)
	}
	wg.Wait()
	return f, err
}

// noteFetch reports what a fetch left out (rule: one bad item never fails
// the source; it is counted and said in plain words) and keeps refused IDs
// out of the next cycles until the next complete list.
func (col *Collector) noteFetch(f fetched, now time.Time) {
	name := col.c.src.Name
	for _, l := range f.skipped.Lines() {
		sources.Problem(config.TypeAria, name, "stats_unreadable", l)
	}
	if len(f.refused) == 0 {
		return
	}
	if col.refused == nil {
		col.refused, col.refusedAt = map[string]bool{}, now
	}
	for _, id := range f.refused {
		col.refused[id] = true
	}
	sources.Problem(config.TypeAria, name, "stats_refused", fmt.Sprintf(
		"%d VMs refused by the stats query (%v): left out until the next resource list (deleted since the hourly list?)", len(f.refused), f.refusedErr))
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
	if strings.HasPrefix(key, "sanset_") { // a peak key already renamed (peakkeys.go)
		return key
	}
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

// subtract is a without the entries of b.
func subtract(a, b []string) []string {
	drop := make(map[string]bool, len(b))
	for _, x := range b {
		drop[x] = true
	}
	out := make([]string, 0, len(a))
	for _, x := range a {
		if !drop[x] {
			out = append(out, x)
		}
	}
	return out
}

// staleness is the error for an Aria that answers without new numbers: no
// sample at all for any VM asked, or only samples older than staleAfter.
// Nil when there is nothing to ask for or the numbers are recent.
func (col *Collector) staleness(ids []string, samples []Sample, newest, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	if len(samples) == 0 {
		return fmt.Errorf("Aria answered every stats query but sent no numbers for any of the %d VMs%s: "+
			"its vCenter adapters or collectors may have stopped collecting (Aria: Administration > Integrations / Cloud Proxies)", len(ids), col.adapterHint())
	}
	if after := col.staleAfter(); now.Sub(newest) > after {
		return fmt.Errorf("Aria answers, but its newest numbers are from %s (%s old, more than %s)%s: "+
			"its vCenter adapters or collectors may have stopped collecting", newest.UTC().Format("2006-01-02 15:04 UTC"),
			now.Sub(newest).Round(time.Minute), after, col.adapterHint())
	}
	return nil
}

// staleAfter: Aria publishes a 5-minute point a few minutes after it
// closes (later through a remote collector or cloud proxy); six intervals
// (at least 30 minutes) without a newer one is stale, not late.
func (col *Collector) staleAfter() time.Duration { return StaleAfter(col.c.src.Interval.Duration) }

// StaleAfter is how old Aria's newest number may be before Aria counts as
// not collecting.
func StaleAfter(interval time.Duration) time.Duration { return max(6*interval, 30*time.Minute) }

// adapterHint names the vCenter adapters Aria itself says are not
// collecting ("; adapters not receiving data: vc07 (NO_DATA_RECEIVING: ...)").
func (col *Collector) adapterHint() string {
	bad, n := notCollecting(col.adapters, col.adapterName)
	if n == 0 {
		return ""
	}
	return "; adapters not receiving data: " + bad
}

// adapterName is the vCenter an adapter instance stands for: the mapped
// kuparashit name, else its VCURL host, else its name.
func (col *Collector) adapterName(a Resource) string {
	if vc := col.vcOf[strings.ToLower(a.VCID)]; vc != "" {
		return vc
	}
	if h := urlHost(a.VCURL); h != "" {
		return h
	}
	if a.Name != "" {
		return a.Name
	}
	return a.VCID
}
