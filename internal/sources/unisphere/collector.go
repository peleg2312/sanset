package unisphere

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources"
)

// Collector runs the 5-minute Unisphere cycle for every array of one server.
type Collector struct {
	c *Client
	// Dir is where the hourly device inventory (devices, WWNs, storage
	// groups) is saved for the topology; empty = not saved.
	Dir string

	arrays              []string
	invAt               time.Time
	sgIDs               map[string][]string       // array -> storage group ids (hourly)
	counts              map[string][2]int         // array -> volumes, storage groups
	srps                map[string][]SRPCapacity  // array -> pool capacity (hourly)
	rep                 map[string]Replication    // array -> SRDF and snapshot state (hourly)
	lastEnd             map[string]time.Time      // array/category -> newest stored source timestamp
	devFloor            map[string]time.Time      // array -> where per-device reads with no window of their own start (refill, restart seed)
	maxHours            int                       // refill reach, default 24 (the largest time_range Unisphere accepts)
	good                map[string]ArrayInventory // array -> last good inventory
	unread              map[string]UnreadArray    // array -> listed, no devices read (no good copy)
	local               map[string]bool           // array -> local to this Unisphere (asked once)
	info                map[string]ArrayInfo      // array -> model and ucode (every ucodeEvery; versions, advisories)
	dr                  map[string][]SGReduction  // array -> data reduction per storage group (hourly, ransomware signal)
	ioLim               map[string][]SGIOLimit    // array -> host I/O limits per storage group (hourly; iolimit.go)
	slo                 map[string][]SGLevel      // array -> service level per storage group (same hourly call; slo.go)
	guard               sources.Guard
	refill              atomic.Pointer[time.Time]
	delays              []delaySample                   // now minus newest source timestamp, last 24h (noteSkew)
	masks               maskCache                       // classic-API masking details between hours (masking.go)
	resume              string                          // array the last cycle stopped at (Unisphere busy); the next starts there
	invBusy             bool                            // the last inventory stopped: two arrays in a row answered 503
	noRefetch           map[string]map[string]bool      // array -> storage group ids a re-fetch refused alone (until the next inventory)
	served              atomic.Pointer[map[string]bool] // arrays of the last inventory (Serves; read from other goroutines)
	devPlanned, devDone int                             // device chunks asked / answered in this cycle (progress)
	pass                *invPass                        // hourly inventory in progress (invpass.go); nil when done
	invTook             map[string]time.Duration        // array -> how long its last device read took
	stepNotes           []string                        // arrays read in smaller steps this cycle (slowperf.go)
	slow                map[string]*slowKey             // array/category -> a read that timed out (slowperf.go)
	devOff              map[string]time.Time            // array -> when its ranged device answer named no devices (skipped an hour)
	regAt               map[string]time.Time            // array -> when its performance registration was last asked (perf3.go)
	notReg              map[string]bool                 // array -> its last registration answer said not registered
	repSt               map[string]repStatus            // array -> last whole replication read (represult.go)
	alerts              *alertState                     // Unisphere alerts between cycles (alerts.go)
	// Tel: the array telemetry streams (telemetry.go); nil = no receiver, every array polled.
	Tel *Telemetry
}

// Serves says whether this Unisphere's last inventory had the array. known
// is false before the first inventory. Safe from any goroutine.
func (col *Collector) Serves(array string) (yes, known bool) {
	m := col.served.Load()
	if m == nil {
		return false, false
	}
	return (*m)[array], true
}

// RefillFrom asks the next cycle to pull every array and category again
// from t (the gap checker found missing buckets). Safe from any goroutine.
func (col *Collector) RefillFrom(t time.Time) { metrics.AskRefill(&col.refill, t) }

// SeedLastEnd tells a fresh collector (after a restart or a leader failover)
// the newest source timestamp already stored per array, read from the metrics
// store, so its first cycle refills the hole instead of leaving it to the gap
// checker. Keys that already have a window are left alone. Call from the cycle
// goroutine.
func (col *Collector) SeedLastEnd(byArray map[string]time.Time) {
	for a, t := range byArray {
		if t.IsZero() {
			continue
		}
		for _, cat := range col.c.src.Unisphere.Categories {
			if k := a + "/" + cat; col.lastEnd[k].IsZero() {
				col.lastEnd[k] = t
			}
		}
		col.setDevFloor(a, t)
		if k := a + "/FPIN"; col.lastEnd[k].IsZero() {
			col.lastEnd[k] = t // events already stored are not written twice after a restart
		}
	}
}

// NewCollector wraps a client.
func NewCollector(c *Client) *Collector {
	return &Collector{c: c, sgIDs: map[string][]string{}, counts: map[string][2]int{}, srps: map[string][]SRPCapacity{}, rep: map[string]Replication{}, info: map[string]ArrayInfo{}, dr: map[string][]SGReduction{}, lastEnd: map[string]time.Time{}, maxHours: 24, invTook: map[string]time.Duration{}, slow: map[string]*slowKey{}}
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
	r.Commit = func() { col.commit(ends, now) }
	col.stepNotes = nil
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	// busy: Unisphere answered 503 even after the client's retries. The
	// rest of this cycle's calls are skipped (their windows stay where they
	// are, so the next cycle asks for them again): on a busy Unisphere a
	// full cycle was ~90 calls, all refused, against ~35 on a normal one.
	// The next cycle starts at the array where this one stopped, so a
	// Unisphere that is busy at the same point every cycle cannot starve
	// the arrays at the end of the list.
	busy := false
	// suspect: the first array that answered 503 in this cycle. One array
	// can answer 503 every time on its own (offline, degraded, its
	// performance database rebuilding) while the server answers for the
	// others: the server counts as busy only when a second array also
	// answers 503. Until then only the suspect's calls are skipped. Without
	// this, one such array stopped every cycle at itself (and the next cycle
	// started there), so the server's other arrays got no data at all.
	suspect := ""
	note := func(a string, err error) {
		if !httpx.IsUnavailable(err) || busy {
			return
		}
		if a != "" && (suspect == "" || suspect == a) {
			suspect = a // "" is the server itself (inventory said busy twice): busy at once
			return
		}
		busy = true
		keep(fmt.Errorf("busy, rest of this cycle skipped: %w", err))
		slog.Warn("unisphere busy: rest of this cycle skipped", "source", src.Name, "err", err)
	}

	// The inventory (NAAs) never waits for performance reads and never
	// eats the whole cycle: with performance data flowing it may use
	// invShare of the cycle; what it does not reach is read next cycle.
	invProgress := false
	col.devPlanned, col.devDone = 0, 0
	if col.arrays == nil || now.Sub(col.invAt) >= time.Hour {
		err := col.startInventory(ctx, now)
		keep(err)
	}
	invPlanned := col.pass != nil // an hourly inventory pass is under way: one planned step
	if col.pass != nil {
		var share time.Duration
		if dl, ok := ctx.Deadline(); ok && col.arrays != nil {
			share = time.Duration(float64(time.Until(dl)) * invShare)
		}
		p, err := col.runInventory(ctx, share)
		invProgress = p
		keep(err)
		if col.invBusy {
			note("", err)
		}
	}
	if col.arrays == nil {
		return col.finish(r, t0, c0, firstErr)
	}

	refilled := false
	if t := col.refill.Swap(nil); t != nil {
		refilled = true
		for _, a := range col.arrays {
			col.refillDevices(a, *t)
			for _, cat := range src.Unisphere.Categories {
				if k := a + "/" + cat; col.lastEnd[k].IsZero() || t.Before(col.lastEnd[k]) {
					col.lastEnd[k] = *t
				}
			}
		}
	}
	steps, done := len(col.arrays)*len(src.Unisphere.Categories), 0
	if invPlanned && col.pass != nil {
		steps++ // the hourly inventory pass did not finish in this cycle (resumes next cycle)
	}
	var refused []string  // array/category answers refused with a 4xx
	var timeouts []string // array/category reads that ran out of time (perfRead)
	var skipped []string  // array/category not asked: the cycle's time was up
	answered := false     // a best-effort call answered: the server is there (timeouts alone are partial)
	var newest time.Time
	order := col.arrays
	if i := slices.Index(order, col.resume); i > 0 {
		order = append(append([]string{}, order[i:]...), order[:i]...)
	}
	col.resume = ""
arrays:
	for _, a := range order {
		cnt := col.counts[a]
		labels := []metrics.Label{metrics.L("array", a), metrics.L("instance", src.Name)}
		r.State = append(r.State,
			metrics.NewSample("sanset_powermax_volumes", float64(cnt[0]), now, labels...),
			metrics.NewSample("sanset_powermax_storage_groups", float64(cnt[1]), now, labels...))
		r.State = append(r.State, srpSamples(src.Name, a, col.srps[a], now)...)
		r.State = append(r.State, repSamples(src.Name, a, col.rep[a], now)...)
		r.State = append(r.State, col.repReadSample(a, now)...)
		r.State = append(r.State, arrayInfoSample(src.Name, a, col.info[a], now)...)
		r.State = append(r.State, reductionSamples(src.Name, a, col.dr[a], now)...)
		r.State = append(r.State, ioLimitSamples(src.Name, a, col.ioLim[a], now)...)
		r.State = append(r.State, sloSamples(src.Name, a, col.slo[a], now)...)
		// Unisphere 10.5: the categories of this array in one bulk call
		// (bulk105.go); whatever it did not carry is read the old way below.
		var pre map[string]CategoryMetrics
		// PowerMax 10.5 telemetry (telcycle.go): the categories the array's
		// own stream carried are not asked of Unisphere at all.
		tel := col.telemetryPlan(a, now, refilled)
		r.State = append(r.State, col.telemetryState(a, tel, now, labels)...)
		if !busy && suspect != a && col.c.BulkOn() {
			var want []string
			if col.rep[a].HasAsync() && !slices.Contains(src.Unisphere.Categories, "RDFA") {
				want = append(want, "RDFA")
			}
			for _, x := range col.extraReads(a) {
				if x.on && !slices.Contains(src.Unisphere.Categories, x.cat) {
					want = append(want, x.cat)
				}
			}
			want = append(want, src.Unisphere.Categories...)
			want = slices.DeleteFunc(want, func(c string) bool { _, ok := tel.pre[c]; return ok })
			var berr error
			pre, berr = col.bulkRead(ctx, a, col.planBulk(a, now, want))
			note(a, berr)
		}
		bulkUsed := len(pre) > 0
		col.c.notePath(a, bulkUsed)
		if len(tel.pre) > 0 {
			col.c.bulkInfo.Store(a, "telemetry (10.5 stream)")
			if pre == nil {
				pre = map[string]CategoryMetrics{}
			}
			for c, m := range tel.pre {
				pre[c] = m
			}
		}
		r.State = append(r.State, metrics.NewSample("sanset_powermax_bulk_perf", b2f(bulkUsed), now, labels...))
		// SRDF/A lag: one RDFA call on arrays with an asynchronous group.
		// Best effort: a failure never fails the cycle.
		if col.rep[a].HasAsync() && !slices.Contains(src.Unisphere.Categories, "RDFA") {
			key := a + "/RDFA"
			if busy {
				col.resume = cmp.Or(suspect, a) // where the 503s began
				break arrays
			}
			if suspect == a {
				// this array alone answers 503: its calls are skipped this cycle
			} else if m, msg, err := col.readPre(ctx, now, a, "RDFA", key, col.window(key, now), pre); err != nil {
				note(a, err)
				if msg != "" {
					timeouts = append(timeouts, msg)
				}
				slog.Warn("unisphere rdfa", "source", src.Name, "array", a, "err", err)
			} else {
				answered = true
				samples, ts := rdfaSamples(src.Name, a, m, col.lastEnd[key])
				r.Samples = append(r.Samples, samples...)
				ends[key] = ts
			}
		}

		// Write pending (every array) and SRDF/S write time (arrays with a
		// synchronous group): one call each, best effort, only the fields used.
		for _, x := range col.extraReads(a) {
			if !x.on || slices.Contains(src.Unisphere.Categories, x.cat) {
				continue
			}
			if busy {
				col.resume = cmp.Or(suspect, a) // where the 503s began
				break arrays
			}
			if suspect == a {
				continue
			}
			key := a + "/" + x.cat
			if m, msg, err := col.readPre(ctx, now, a, x.cat, key, col.window(key, now), pre); err != nil {
				note(a, err)
				deepNoteErr(src.Name, a, x.cat, err)
				if msg != "" {
					timeouts = append(timeouts, msg)
				}
				slog.Warn("unisphere "+x.cat, "source", src.Name, "array", a, "err", err)
			} else {
				answered = true
				samples, ts := pickSamples(src.Name, a, x.idLabel, x.keys, m, col.lastEnd[key])
				r.Samples = append(r.Samples, samples...)
				r.Samples = append(r.Samples, deepPick(src.Name, a, x.cat, m, col.lastEnd[key])...)
				if ts.After(col.lastEnd[key]) {
					ends[key] = ts // applied by Commit, like the other categories
				}
			}
		}

		for _, cat := range src.Unisphere.Categories {
			if busy {
				col.resume = cmp.Or(suspect, a) // where the 503s began
				break arrays
			}
			if suspect == a {
				continue
			}
			key := a + "/" + cat
			filters := col.window(key, now)
			if ctx.Err() != nil {
				// The cycle's time is up: not this key's fault, its window stays.
				skipped = append(skipped, a+" "+cat)
				continue
			}
			m, msg, err := col.readPre(ctx, now, a, cat, key, filters, pre)
			if msg != "" {
				timeouts = append(timeouts, msg)
				continue
			}
			if _, fromStream := tel.pre[cat]; fromStream && m.Instances() == 0 {
				done++
				continue // the stream has nothing newer yet: window and last values stay
			}
			stepped := cat == "StorageGroup" && col.slow[key] != nil && col.slow[key].parts > 1
			if stepped && err == nil && m.Instances() == 0 {
				continue // nothing read this cycle: window and last values stay
			}
			if err != nil {
				keep(fmt.Errorf("%s %s: %w", a, cat, err))
				note(a, err)
				var se *httpx.StatusError
				if errors.As(err, &se) && se.Code >= 400 && se.Code < 500 && se.Code != http.StatusTooManyRequests {
					// Unisphere refused this array's performance data (array
					// not registered for performance, the account has no role
					// on it, array unknown): the others go on.
					refused = append(refused, fmt.Sprintf("%s %s (%d)", a, cat, se.Code))
					col.checkRegistration(ctx, a, now)
				}
				continue
			}
			// No-gap rule 4: storage groups that did not report get one re-fetch by id.
			if cat == "StorageGroup" && !stepped {
				if m.Instances() == 0 && len(col.sgIDs[a]) > 0 {
					// Not one group answered (Unisphere said "no data" with a
					// 200, or nothing at all): asking each again by id would
					// cost one call per 50 groups every cycle and answer the
					// same. Left for the next cycle's bulk call.
					msg := fmt.Sprintf("array %s StorageGroup: Unisphere answered no storage group (of %d)", a, len(col.sgIDs[a]))
					if m.Message != "" {
						msg += ": " + clipText(m.Message, 160)
						keep(errors.New(msg))
					}
					sources.Problem(config.TypeUnisphere, src.Name, "perf_empty_answer", msg+"; not re-fetched by id, asked again next cycle")
					if why := col.checkRegistration(ctx, a, now); why != "" {
						keep(errors.New(why))
					}
				} else if miss := missingIDs(col.sgIDs[a], m); len(miss) > 0 {
					more, err := col.refetch(ctx, a, cat, filters, miss)
					m.MetricInstances = append(m.MetricInstances, more...)
					note(a, err) // what came back is kept; on busy the rest of the cycle is skipped
				}
				// Always written (also 0), so a re-emitted old count never outlives the fix.
				r.State = append(r.State, metrics.NewSample("sanset_pull_missing_objects",
					float64(len(missingIDs(col.sgIDs[a], m))), now, metrics.L("source", config.TypeUnisphere), metrics.L("instance", src.Name), metrics.L("array", a)))
			}
			normFEIDs(cat, &m, col.good[a].Ports)
			normArrayIDs(cat, &m)
			samples, ts := toSamples(src.Name, a, cat, m, col.lastEnd[key])
			r.Samples = append(r.Samples, samples...)
			if cat == "StorageGroup" { // read hit, read miss time, limit and pacing delay, group write pending (deep.go)
				r.Samples = append(r.Samples, sgDeepSamples(src.Name, a, m, col.lastEnd[key])...)
			}
			if b := scanBad(cat, m); b.Values+b.Rows > 0 {
				sources.Problem(config.TypeUnisphere, src.Name, "perf_values_unreadable", "array "+a+" "+cat+": "+b.String())
			}
			if cat == "Array" { // listed by hand: the same write-pending names as the default call
				wp, _ := pickSamples(src.Name, a, "id", ArrayWPKeys, m, col.lastEnd[key])
				r.Samples = append(r.Samples, wp...)
				r.Samples = append(r.Samples, deepPick(src.Name, a, cat, m, col.lastEnd[key])...)
			}
			if cat == "RDFA" {
				lag, _ := rdfaSamples(src.Name, a, m, col.lastEnd[key])
				r.Samples = append(r.Samples, lag...)
			}
			if cat == "RDFS" { // the diagnosis reads it by rdf_group
				rt, _ := pickSamples(src.Name, a, "rdf_group", RDFSKeys, m, col.lastEnd[key])
				r.Samples = append(r.Samples, rt...)
			}
			r.Pull.Objects += m.Instances()
			ends[key] = ts
			if ts.After(newest) {
				newest = ts
			}
			done++
		}
		if src.Unisphere.DeviceMetrics {
			if busy {
				col.resume = cmp.Or(suspect, a)
				break arrays
			}
			if suspect != a {
				r.Samples = append(r.Samples, col.devices(ctx, a, now, ends, &r, func(err error) { note(a, err) })...)
			}
		}
		// FPIN notifications the array logged (10.5 REST, fpin.go): best effort.
		if !busy && suspect != a && col.c.FPINOn() {
			fs, read, err := col.fpin(ctx, a, now, ends)
			note(a, err)
			r.Samples = append(r.Samples, fs...)
			if read {
				r.State = append(r.State, metrics.NewSample("sanset_powermax_fpin_read", 1, now, labels...))
			}
		}
	}
	// Unisphere alerts: one list call per server, details for new ids only (alerts.go).
	r.State = append(r.State, col.alertCycle(ctx, now, busy)...)
	if suspect != "" && !busy {
		msg := fmt.Sprintf("array %s answered 503 (busy) while the other arrays of this Unisphere answered: its performance calls were skipped this cycle", suspect)
		keep(errors.New(msg))
		sources.Problem(config.TypeUnisphere, src.Name, "array_busy", msg)
	}
	if len(refused) > 0 {
		sources.Problem(config.TypeUnisphere, src.Name, "array_perf_refused", col.refusedLine(refused))
	}
	if len(col.stepNotes) > 0 {
		// Not a failure: the array is read in smaller steps, last values kept.
		sources.Problem(config.TypeUnisphere, src.Name, "perf_slow_array", strings.Join(slices.Compact(col.stepNotes), "; "))
		col.stepNotes = nil
	}
	if len(timeouts) > 0 {
		msg := strings.Join(timeouts, "; ")
		sources.Problem(config.TypeUnisphere, src.Name, "perf_read_timeout", msg)
		firstErr = errors.Join(firstErr, errors.New(msg))
	}
	if len(skipped) > 0 {
		msg := "cycle time used up before " + strings.Join(skipped, ", ") + " (asked next cycle)"
		sources.Problem(config.TypeUnisphere, src.Name, "perf_not_reached", msg)
		firstErr = errors.Join(firstErr, errors.New(msg))
	}
	// Done over planned: categories, device chunks asked and an unfinished inventory
	// pass when one was running. Device reads count in Objects, so they
	// count here too (Objects > 0 with progress 0 was a lie).
	steps, done = steps+col.devPlanned, done+col.devDone
	r.Pull.Progress = float64(done) / float64(max(steps, 1))
	// Arrays answered while others did not: a partial cycle. A refusal
	// (401/403) for ONE array must not count as the server refusing our
	// account and open the breaker for all its arrays.
	if firstErr != nil && (done > 0 || invProgress || answered) {
		firstErr = sched.Partial(firstErr)
	}
	if !newest.IsZero() {
		r.Pull.Lag = now.Sub(newest)
		col.noteSkew(now, newest)
	}
	r.Newest = newest
	return col.finish(r, t0, c0, firstErr)
}

// commit applies a written cycle's newest timestamps per array/category.
// A stored time is at most metrics.MaxClockAhead past now: a Unisphere clock
// that ran ahead and was then corrected would otherwise have every later
// (older-stamped) interval dropped as "already stored" until real time
// caught up with the stored future time.
func (col *Collector) commit(ends map[string]time.Time, now time.Time) {
	limit := now.Add(metrics.MaxClockAhead)
	for k, ts := range ends {
		if ts.After(limit) {
			ts = limit
		}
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

// loadGood fills the per-array last good inventory, once, from what an
// earlier run saved (a new leader must not start from nothing).
func (col *Collector) loadGood() {
	if col.good != nil {
		return
	}
	col.good = map[string]ArrayInventory{}
	if col.Dir == "" {
		return
	}
	saved, _ := LoadDir(col.Dir)
	for _, inv := range saved {
		if inv.Source != col.c.src.Name {
			continue
		}
		for _, ai := range inv.Arrays {
			col.good[ai.Array] = ai
		}
	}
}

// ucodeEvery: the array's model and code level are re-read this often (one
// small call per array), so an upgrade shows in the version history within
// hours. The same answer feeds the advisories (col.info).
const ucodeEvery = 6 * time.Hour

// arrayCode returns the array's PowerMaxOS code from
// /sloprovisioning/symmetrix/{id} ("ucode"), and keeps its model next to it,
// best effort: a failed read keeps the last one.
func (col *Collector) arrayCode(ctx context.Context, apiVersion, a string) string {
	if col.info == nil {
		col.info = map[string]ArrayInfo{}
	}
	if at := col.info[a].At; !at.IsZero() && time.Since(at) < ucodeEvery {
		return col.info[a].Ucode
	}
	var d struct {
		Model string `json:"model"`
		Ucode string `json:"ucode"`
	}
	if err := col.c.arrayDetail(ctx, apiVersion, a, &d); err != nil {
		slog.Warn("unisphere array code", "source", col.c.src.Name, "array", a, "err", err)
		return col.info[a].Ucode
	}
	prev := col.info[a]
	if d.Model == "" {
		d.Model = prev.Model
	}
	if d.Ucode == "" {
		d.Ucode = prev.Ucode
	}
	col.info[a] = ArrayInfo{Model: d.Model, Ucode: d.Ucode, At: time.Now()}
	return d.Ucode
}

// localOnly drops arrays this Unisphere sees only remotely (SRDF partners
// that another Unisphere owns): /sloprovisioning/symmetrix/{id} says
// "local": false. One call per array, once; an array whose answer has no
// "local" field, or that fails, is kept.
func (col *Collector) localOnly(ctx context.Context, apiVersion string, arrays []string) []string {
	if col.local == nil {
		col.local = map[string]bool{}
	}
	out := arrays[:0:0]
	for _, a := range arrays {
		local, ok := col.local[a]
		if !ok {
			var d struct {
				Local *bool  `json:"local"`
				Model string `json:"model"`
				Ucode string `json:"ucode"`
			}
			err := col.c.arrayDetail(ctx, apiVersion, a, &d)
			local = err != nil || d.Local == nil || *d.Local
			if err == nil {
				col.local[a] = local
				if col.info != nil && (d.Model != "" || d.Ucode != "") {
					col.info[a] = ArrayInfo{Model: d.Model, Ucode: d.Ucode, At: time.Now()}
				}
			}
		}
		if local {
			out = append(out, a)
		} else {
			slog.Info("unisphere: remote array skipped", "source", col.c.src.Name, "array", a)
		}
	}
	return out
}

// CategoryFiltered is Category with enhanced-API filters (joined by commas),
// for the collector: only the fields it stores are decoded (keepDecode).
func (c *Client) CategoryFiltered(ctx context.Context, array, category string, filters []string) (CategoryMetrics, error) {
	return c.categoryKeep(ctx, array, category, filters, keepDecode(category))
}

// ListIDs returns the id of every object of one type on an array.
func (c *Client) ListIDs(ctx context.Context, array, object string) ([]string, error) {
	q := url.Values{"select": {"id"}}
	var raw json.RawMessage
	if err := c.getList(ctx, "/univmax/rest/v1/systems/"+url.PathEscape(array)+"/"+object+"?"+q.Encode(), &raw); err != nil {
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

// CategoryKeep lists, per performance category SANset reads itself, the
// fields it stores. The category is asked with metric_type=All (for
// AllocatedCapacity), which answers every diagnostic metric of the category:
// on a real Unisphere well over a hundred per storage group, so storing all of
// them would be millions of series across 24 arrays where SANset uses a
// handful. A category not listed here (added in config) keeps every numeric field.
var CategoryKeep = map[string][]string{
	"StorageGroup": {"HostIOs", "HostReads", "HostWrites", "HostMBs", "ResponseTime", "ReadResponseTime",
		"WriteResponseTime", "AllocatedCapacity", "HostIOLimitPercentTimeExceeded",
		// Workload fingerprints (docs/fingerprints.md): read and write sizes and randomness,
		// in the same answer (metric_type=All), so no extra call; kept only when sent.
		"MBRead", "MBWritten", "PercentRandomIO"},
	// FEPort names its traffic IOs and MBs (PyU4V 10.2 performance_category_map:
	// FEPort has no HostIOs/HostMBs); stored as host_ios/host_mbs (perfName).
	// ResponseTime and its read/write forms: per-port latency where the release has it
	// (a guess for older ones: kept only when sent), shown per target port on the path.
	"FEPort":     {"PercentBusy", "HostIOs", "HostMBs", "IOs", "MBs", "MBRead", "MBWritten", "ResponseTime", "ReadResponseTime", "WriteResponseTime"},
	"FEDirector": {"PercentBusy", "QueueDepthUtilization", "HostIOs", "HostMBs"},
	"SRP":        {"ResponseTime", "HostIOs", "HostMBs"},
	// Array and RDFS: pickSamples writes their few fields under fixed names
	// (ArrayWPKeys, RDFSKeys), also when they are listed in config.
	"Array": {},
	"RDFS":  {},
}

// keepField says whether a category field is stored.
func keepField(category, field string) bool {
	keep, ok := CategoryKeep[category]
	if !ok {
		return true
	}
	for _, k := range keep {
		if strings.EqualFold(k, field) {
			return true
		}
	}
	return false
}

// toSamples turns the stored fields (CategoryKeep) of every row newer than
// after into samples at the row's own Timestamp. Returns the newest timestamp seen.
func toSamples(instance, array, category string, m CategoryMetrics, after time.Time) ([]metrics.Sample, time.Time) {
	var out []metrics.Sample
	var newest time.Time
	prefix := "sanset_powermax_" + snake(category) + "_"
	for _, inst := range m.MetricInstances {
		for _, row := range inst.Metrics {
			ts, ok := rowTime(row)
			if !ok || !ts.After(after) {
				continue
			}
			if ts.After(newest) {
				newest = ts
			}
			for k, v := range row {
				if strings.EqualFold(k, "timestamp") || !keepField(category, k) {
					continue
				}
				if deepOnly(category, k) { // stored under fixed names by sgDeepSamples
					continue
				}
				f, ok, _ := perfValue(v) // "NaN", "N/A", -1: left out (counted by scanBad)
				if !ok {
					continue
				}
				out = append(out, metrics.NewSample(prefix+snake(perfName(category, k)), f, ts,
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

// maxRefetchSplits bounds the extra calls a refused re-fetch may cost in
// one category answer: a batch refused with 4xx (one storage group in it
// deleted or renamed since the hourly inventory) is split in two, again
// for a refused half, at most this many times.
const maxRefetchSplits = 6

// refetch asks again, by id, for the storage groups that did not report
// (no-gap rule 4), 50 per call. A refused batch is split (bounded); a
// single id that is still refused is left out until the next inventory.
// A busy answer stops at once and is returned.
func (col *Collector) refetch(ctx context.Context, a, cat string, filters, miss []string) ([]metricInstance, error) {
	var out []metricInstance
	miss = slices.DeleteFunc(slices.Clone(miss), func(id string) bool { return col.noRefetch[a][id] })
	queue := chunk(miss, 50)
	splits := 0
	var refused []string
	for len(queue) > 0 {
		ids := queue[0]
		queue = queue[1:]
		cctx, cancel := perfCtx(ctx)
		kpi := col.slow[a+"/"+cat] != nil && col.slow[a+"/"+cat].kpi // as the bulk read of this key (perf3.go)
		more, err := col.c.categoryAsk(cctx, a, cat, append(append([]string{}, filters...), "id in ("+strings.Join(ids, ";")+")"), keepDecode(cat), kpi)
		timedOut := isTimeout(cctx, err)
		cancel()
		if err == nil {
			out = append(out, more.MetricInstances...)
			continue
		}
		if timedOut { // what came back is kept; the rest is asked next cycle
			slog.Warn("unisphere re-fetch timed out", "source", col.c.src.Name, "array", a, "category", cat, "err", err)
			return out, nil
		}
		if httpx.IsUnavailable(err) {
			return out, err
		}
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Code >= 400 && se.Code < 500 && len(ids) > 1 && splits < maxRefetchSplits {
			splits++
			h := len(ids) / 2
			queue = append([][]string{ids[:h], ids[h:]}, queue...)
			continue
		}
		if len(ids) == 1 {
			refused = append(refused, ids[0])
			if col.noRefetch == nil {
				col.noRefetch = map[string]map[string]bool{}
			}
			if col.noRefetch[a] == nil {
				col.noRefetch[a] = map[string]bool{}
			}
			col.noRefetch[a][ids[0]] = true
		} else {
			refused = append(refused, fmt.Sprintf("%d ids from %s", len(ids), ids[0]))
		}
	}
	if len(refused) > 0 {
		sources.Problem(config.TypeUnisphere, col.c.src.Name, "refetch_refused", fmt.Sprintf("array %s %s: re-fetch by id refused for %s (deleted or renamed since the hourly inventory?): left out", a, cat, strings.Join(refused, ", ")))
	}
	return out, nil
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

// devices reads the per-device numbers of one array (unisphere.device_metrics):
// one ranged call per chunk of devices, each chunk with its own window
// (array/Volume/<first id>) so a failed chunk is asked again on its own.
func (col *Collector) devices(ctx context.Context, a string, now time.Time, ends map[string]time.Time, r *Result, note func(error)) []metrics.Sample {
	src := col.c.src
	if off := col.devOff[a]; !off.IsZero() && now.Sub(off) < time.Hour {
		return nil
	}
	var out []metrics.Sample
	missing, asked := 0, 0
	horizon := now.Add(-time.Duration(max(col.maxHours, 1)) * time.Hour) // Unisphere keeps 5-minute numbers for days; ask back 24 h at most
	chunks := deviceChunks(col.good[a].Volumes, src.Unisphere.DeviceRange)
	// Unisphere 10.5: every chunk whose window fits the last hour is read in
	// one bulk call (bulk105.go); a refill longer than that, or a failed bulk
	// call, keeps the ranged call per chunk.
	var bulkRows []DeviceRow
	bulkOK, bulkAsked := false, false
	bulkHours, bulkCovers := col.bulkDeviceWindow(a, now, chunks)
	for _, ch := range chunks {
		key := a + "/Volume/" + ch[0].ID
		from := col.lastEnd[key]
		if from.IsZero() {
			from = now.Add(-15 * time.Minute) // first read: the last few intervals, not a whole hour
			if f := col.devFloor[a]; !f.IsZero() && f.Before(from) {
				from = f // a refill or a restart seed: the hole, in steps below
			}
		}
		if from.Before(horizon) {
			from = horizon
		}
		if col.lastEnd[key].IsZero() {
			col.lastEnd[key] = from.Add(-time.Second) // the key has its own window from now on (the floor is used once)
		}
		to, stepped := now, false
		if to.Sub(from) > MaxDeviceWindow {
			// A gap longer than one call may ask: refill the oldest hour now and
			// the rest in the next cycles (one call per chunk per cycle, so the
			// call budget does not grow; Unisphere keeps this history).
			to, stepped = from.Add(MaxDeviceWindow), true
		}
		if !from.Before(now) {
			// A Unisphere clock ahead of ours stored an interval end in our
			// future: startDate would pass endDate, the call is refused and
			// the window never moves. Re-read the last interval instead
			// (rows at or before lastEnd are dropped).
			from = now.Add(-src.Interval.Duration)
		}
		col.devPlanned++
		var rows []DeviceRow
		var err error
		if !bulkAsked && !stepped && !from.Before(bulkCovers) && col.c.BulkOn() && len(chunks) > 1 {
			bulkAsked = true
			cctx, cancel := perfCtx(ctx)
			bulkRows, err = col.c.BulkDevices(cctx, a, bulkHours)
			cancel()
			bulkOK = err == nil
			if err != nil {
				slog.Warn("unisphere bulk device read failed: ranged calls this cycle", "source", src.Name, "array", a, "err", err)
				if httpx.IsUnavailable(err) {
					note(err)
					return out
				}
			}
		}
		if bulkOK && !stepped && !from.Before(bulkCovers) {
			rows = bulkRows
		} else {
			rows, err = col.c.DeviceRangeMetrics(ctx, a, ch[0].ID, ch[len(ch)-1].ID, from, to)
		}
		if errors.Is(err, ErrNoDeviceID) {
			if col.devOff == nil {
				col.devOff = map[string]time.Time{}
			}
			col.devOff[a] = now
			sources.Problem(config.TypeUnisphere, src.Name, "device_metrics_no_id", fmt.Sprintf("array %s: %v; per-device numbers skipped for an hour (storage group numbers still read)", a, err))
			slog.Warn("unisphere device metrics: ranged answer names no device", "source", src.Name, "array", a)
			return out
		}
		if err != nil {
			note(err)
			slog.Warn("unisphere device metrics", "source", src.Name, "array", a, "range", ch[0].ID+"-"+ch[len(ch)-1].ID, "err", err)
			if httpx.IsUnavailable(err) {
				return out // busy: the rest waits for the next cycle
			}
			continue
		}
		col.devDone++
		samples, ts, miss := deviceSamples(src.Name, a, ch, rows, col.lastEnd[key])
		out = append(out, samples...)
		missing, asked = missing+miss, asked+len(ch)
		r.Pull.Objects += len(ch) - miss
		if ts.After(col.lastEnd[key]) {
			ends[key] = ts
		}
		if stepped && to.After(ends[key]) && to.After(col.lastEnd[key]) {
			ends[key] = to // an hour with no rows (no numbers kept then) must not stall the catch-up
		}
	}
	delete(col.devFloor, a)
	if asked > 0 {
		r.State = append(r.State, metrics.NewSample("sanset_powermax_device_missing", float64(missing), now,
			metrics.L("array", a), metrics.L("instance", src.Name)))
	}
	return out
}

// setDevFloor remembers the oldest time per-device reads of array a without a
// window of their own start from (never moved later).
func (col *Collector) setDevFloor(a string, t time.Time) {
	if col.devFloor == nil {
		col.devFloor = map[string]time.Time{}
	}
	if f := col.devFloor[a]; f.IsZero() || t.Before(f) {
		col.devFloor[a] = t
	}
}

// refillDevices applies a refill request (gap checker) to the per-device
// windows of array a, which are keyed by chunk (array/Volume/<first id>).
func (col *Collector) refillDevices(a string, t time.Time) {
	col.setDevFloor(a, t)
	for k, e := range col.lastEnd {
		if strings.HasPrefix(k, a+"/Volume/") && t.Before(e) {
			col.lastEnd[k] = t
		}
	}
}

// refusedLine says, per array, which performance categories Unisphere refused
// and what to do: remote array (read where it is local), not registered
// (where to register it), else both things to check.
func (col *Collector) refusedLine(refused []string) string {
	by := map[string][]string{}
	var order []string
	for _, r := range refused {
		a, rest, _ := strings.Cut(r, " ")
		if _, ok := by[a]; !ok {
			order = append(order, a)
		}
		by[a] = append(by[a], rest)
	}
	var out []string
	for _, a := range order {
		why := "check in Unisphere that the array is registered for performance (Performance > Settings > System Registrations: Diagnostic and Real Time), " +
			"and that the monitor account has the Monitor and Performance Monitor roles on it (Settings > Users and Groups > Authorized Users)"
		local, known := col.local[a]
		switch {
		case known && !local:
			why = "the array is remote on this Unisphere (seen through SRDF): its numbers are read only on the Unisphere where it is local"
		case col.notReg[a]:
			why = "the array is not registered for performance on this Unisphere: register it in Performance > Settings > System Registrations (Diagnostic), a storage-team change; SANset only reads"
		}
		out = append(out, "array "+a+": "+strings.Join(by[a], ", ")+" refused; "+why)
	}
	return strings.Join(out, ". ") + ". The other arrays go on"
}

// extraRead is one per-array read outside the configured categories.
type extraRead struct {
	cat, idLabel string
	keys         map[string][]string
	on           bool
}

// extraReads: write pending (every array), SRDF/S write time (arrays with a
// synchronous group) and where inside the array the time goes (deep.go).
func (col *Collector) extraReads(a string) []extraRead {
	src := col.c.src
	return []extraRead{
		{"Array", "id", ArrayWPKeys, true},
		{"RDFS", "rdf_group", RDFSKeys, col.rep[a].HasSync()},
		// Where inside the array the time goes (deep.go): back-end directors, drives, SRDF directors.
		{"BEDirector", "id", BEDirKeys, deepOn(src.Name, a, "BEDirector")},
		{"DiskGroup", "id", DiskGroupKeys, deepOn(src.Name, a, "DiskGroup")},
		{"RDFDirector", "id", RDFDirKeys, col.rep[a].HasSync() && deepOn(src.Name, a, "RDFDirector")},
	}
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
