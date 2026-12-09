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
	"strconv"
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

	arrays    []string
	invAt     time.Time
	sgIDs     map[string][]string       // array -> storage group ids (hourly)
	counts    map[string][2]int         // array -> volumes, storage groups
	srps      map[string][]SRPCapacity  // array -> pool capacity (hourly)
	rep       map[string]Replication    // array -> SRDF and snapshot state (hourly)
	lastEnd   map[string]time.Time      // array/category -> newest stored source timestamp
	maxHours  int                       // refill reach, default 24 (the largest time_range Unisphere accepts)
	good      map[string]ArrayInventory // array -> last good inventory
	local     map[string]bool           // array -> local to this Unisphere (asked once)
	info      map[string]ArrayInfo      // array -> model and ucode (every ucodeEvery; versions, advisories)
	dr        map[string][]SGReduction  // array -> data reduction per storage group (hourly, ransomware signal)
	guard     sources.Guard
	refill    atomic.Pointer[time.Time]
	delays    []delaySample                   // now minus newest source timestamp, last 24h (noteSkew)
	masks     maskCache                       // classic-API masking details between hours (masking.go)
	resume    string                          // array the last cycle stopped at (Unisphere busy); the next starts there
	invBusy   bool                            // the last inventory stopped: two arrays in a row answered 503
	noRefetch map[string]map[string]bool      // array -> storage group ids a re-fetch refused alone (until the next inventory)
	served    atomic.Pointer[map[string]bool] // arrays of the last inventory (Serves; read from other goroutines)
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
func (col *Collector) RefillFrom(t time.Time) { col.refill.Store(&t) }

// NewCollector wraps a client.
func NewCollector(c *Client) *Collector {
	return &Collector{c: c, sgIDs: map[string][]string{}, counts: map[string][2]int{}, srps: map[string][]SRPCapacity{}, rep: map[string]Replication{}, info: map[string]ArrayInfo{}, dr: map[string][]SGReduction{}, lastEnd: map[string]time.Time{}, maxHours: 24}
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

	if col.arrays == nil || now.Sub(col.invAt) >= time.Hour {
		err := col.inventory(ctx, now)
		keep(err)
		if col.invBusy {
			note("", err)
		}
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
	var refused []string // array/category answers refused with a 4xx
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
		r.State = append(r.State, arrayInfoSample(src.Name, a, col.info[a], now)...)
		r.State = append(r.State, reductionSamples(src.Name, a, col.dr[a], now)...)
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
			} else if m, err := col.c.CategoryFiltered(ctx, a, "RDFA", col.window(key, now)); err != nil {
				note(a, err)
				slog.Warn("unisphere rdfa", "source", src.Name, "array", a, "err", err)
			} else {
				samples, ts := rdfaSamples(src.Name, a, m, col.lastEnd[key])
				r.Samples = append(r.Samples, samples...)
				ends[key] = ts
			}
		}

		// Write pending (every array) and SRDF/S write time (arrays with a
		// synchronous group): one call each, best effort, only the fields used.
		for _, x := range []struct {
			cat, idLabel string
			keys         map[string][]string
			on           bool
		}{
			{"Array", "id", ArrayWPKeys, true},
			{"RDFS", "rdf_group", RDFSKeys, col.rep[a].HasSync()},
		} {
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
			if m, err := col.c.CategoryFiltered(ctx, a, x.cat, col.window(key, now)); err != nil {
				note(a, err)
				slog.Warn("unisphere "+x.cat, "source", src.Name, "array", a, "err", err)
			} else {
				samples, ts := pickSamples(src.Name, a, x.idLabel, x.keys, m, col.lastEnd[key])
				r.Samples = append(r.Samples, samples...)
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
			m, err := col.c.CategoryFiltered(ctx, a, cat, filters)
			if err != nil {
				keep(fmt.Errorf("%s %s: %w", a, cat, err))
				note(a, err)
				var se *httpx.StatusError
				if errors.As(err, &se) && se.Code >= 400 && se.Code < 500 && se.Code != http.StatusTooManyRequests {
					// Unisphere refused this array's performance data (array
					// not registered for performance, the account has no role
					// on it, array unknown): the others go on.
					refused = append(refused, fmt.Sprintf("%s %s (%d)", a, cat, se.Code))
				}
				continue
			}
			// No-gap rule 4: storage groups that did not report get one re-fetch by id.
			if cat == "StorageGroup" {
				if miss := missingIDs(col.sgIDs[a], m); len(miss) > 0 {
					more, err := col.refetch(ctx, a, cat, filters, miss)
					m.MetricInstances = append(m.MetricInstances, more...)
					note(a, err) // what came back is kept; on busy the rest of the cycle is skipped
				}
				// Always written (also 0), so a re-emitted old count never outlives the fix.
				r.State = append(r.State, metrics.NewSample("sanset_pull_missing_objects",
					float64(len(missingIDs(col.sgIDs[a], m))), now, metrics.L("source", config.TypeUnisphere), metrics.L("instance", src.Name), metrics.L("array", a)))
			}
			samples, ts := toSamples(src.Name, a, cat, m, col.lastEnd[key])
			r.Samples = append(r.Samples, samples...)
			if b := scanBad(cat, m); b.Values+b.Rows > 0 {
				sources.Problem(config.TypeUnisphere, src.Name, "perf_values_unreadable", "array "+a+" "+cat+": "+b.String())
			}
			if cat == "Array" { // listed by hand: the same write-pending names as the default call
				wp, _ := pickSamples(src.Name, a, "id", ArrayWPKeys, m, col.lastEnd[key])
				r.Samples = append(r.Samples, wp...)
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
	}
	if suspect != "" && !busy {
		msg := fmt.Sprintf("array %s answered 503 (busy) while the other arrays of this Unisphere answered: its performance calls were skipped this cycle", suspect)
		keep(errors.New(msg))
		sources.Problem(config.TypeUnisphere, src.Name, "array_busy", msg)
	}
	if len(refused) > 0 {
		sources.Problem(config.TypeUnisphere, src.Name, "array_perf_refused", "Unisphere refused performance data for "+strings.Join(refused, ", ")+
			" (array not registered for performance, or the account has no role on it?); the other arrays go on")
	}
	r.Pull.Progress = float64(done) / float64(max(steps, 1))
	// Arrays answered while others did not: a partial cycle. A refusal
	// (401/403) for ONE array must not count as the server refusing our
	// account and open the breaker for all its arrays.
	if firstErr != nil && done > 0 {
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
// Each array stands alone: one that fails, or answers far fewer volumes
// than last time, keeps its last good inventory, and the others go on. invAt
// always advances, so a broken array is tried again next hour, not every cycle.
func (col *Collector) inventory(ctx context.Context, now time.Time) error {
	col.invAt = now
	name := col.c.src.Name
	ver, err := col.c.GetVersion(ctx)
	if err != nil {
		return err
	}
	metrics.SourceInfo(config.TypeUnisphere, name, ver.Version)
	if !ver.Enhanced() {
		return fmt.Errorf("unisphere %s has no enhanced API; SANset needs 10.1 or later", ver.Version)
	}
	arrays, err := col.c.Arrays(ctx, ver.APIVersion)
	if err != nil {
		return err
	}
	if len(col.c.src.Unisphere.Arrays) == 0 {
		arrays = col.localOnly(ctx, ver.APIVersion, arrays)
	}
	col.loadGood()
	if known := len(col.good); !col.guard.Allow(config.TypeUnisphere, name, "arrays", known, len(arrays)) {
		arrays = arrays[:0:0]
		for a := range col.good {
			arrays = append(arrays, a)
		}
		slices.Sort(arrays)
	}
	inv := &Inventory{Source: name, Version: ver.Version, Collected: time.Now().UTC()}
	var errs []error
	var have []string
	present := map[string]bool{}
	// Unisphere said it is busy: the other arrays keep their last good
	// inventory. One array answering 503 may be that array alone (offline,
	// degraded): busy only when the next array read also answers 503, so
	// such an array never freezes the inventory of the arrays after it.
	var busyErr error
	col.invBusy = false
	suspect := ""
	for _, a := range arrays {
		present[a] = true
		var ai ArrayInventory
		var sgs []string
		err := busyErr
		if err == nil {
			ai, sgs, err = col.readArray(ctx, ver.APIVersion, a)
			if httpx.IsUnavailable(err) {
				if suspect != "" {
					busyErr, col.invBusy = err, true
				} else {
					suspect = a
				}
			}
		}
		prev, hasPrev := col.good[a]
		switch {
		case err == nil && hasPrev && !col.guard.Allow(config.TypeUnisphere, name, a+"/volumes", len(prev.Volumes), len(ai.Volumes)):
			ai = prev // 0 or far fewer volumes: last good kept
		case err == nil:
			col.sgIDs[a] = sgs
			delete(col.noRefetch, a) // a new id list: every missing group gets its re-fetch again
			col.counts[a] = [2]int{len(ai.Volumes), len(sgs)}
		default:
			errs = append(errs, fmt.Errorf("array %s: %w", a, err))
			if !hasPrev {
				continue // no inventory: no performance pull for it either
			}
			sources.Problem(config.TypeUnisphere, name, "array_inventory_kept", fmt.Sprintf("array %s: %v; last good inventory kept", a, err))
			ai = prev
		}
		col.good[a] = ai
		if _, ok := col.counts[a]; !ok { // kept from a saved file after a restart
			col.counts[a] = [2]int{len(ai.Volumes), 0}
		}
		inv.Arrays = append(inv.Arrays, ai)
		have = append(have, a)
	}
	for a := range col.good {
		if !present[a] {
			delete(col.good, a)
		}
	}
	if len(have) > 0 {
		col.arrays = have
		m := make(map[string]bool, len(have))
		for _, a := range have {
			m[a] = true
		}
		col.served.Store(&m)
	}
	// Saved on every (hourly) read, not only on change: a lost or broken
	// file comes back within the hour. The build key ignores collected.
	if col.Dir != "" && len(inv.Arrays) > 0 {
		if err := inv.Save(col.Dir); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// readArray reads one array's volumes, ports and storage group ids, and
// refreshes its capacity and replication state (best effort).
func (col *Collector) readArray(ctx context.Context, apiVersion, a string) (ArrayInventory, []string, error) {
	name := col.c.src.Name
	vols, err := col.c.Volumes(ctx, a)
	if err != nil {
		return ArrayInventory{}, nil, err
	}
	// Storage group ids, with each group's data reduction in the same call.
	sgs, dr, err := col.c.StorageGroups(ctx, a)
	if err != nil {
		return ArrayInventory{}, nil, err
	}
	if dr != nil {
		col.dr[a] = dr
	}
	ai := ArrayInventory{Array: a, Volumes: vols, Ucode: col.arrayCode(ctx, apiVersion, a)}
	// Ports are best effort: without them the VM diagnosis has no FE port row.
	if ports, info, err := col.c.FEPorts(ctx, apiVersion, a); err != nil || len(ports) == 0 {
		slog.Warn("unisphere ports", "source", name, "array", a, "info", info, "err", err)
		if prev, ok := col.good[a]; ok && len(prev.Ports) > 0 {
			ai.Ports = prev.Ports // keep last hour's
		}
	} else {
		ai.Ports = ports
	}
	// Masking (views, port groups, initiator groups) is best effort: a failed
	// read keeps last hour's; without any, impact judges lanes by zoning alone.
	if col.masks == nil {
		col.masks = maskCache{}
	}
	if m, err := col.c.Masking(ctx, apiVersion, a, col.masks); err != nil {
		slog.Warn("unisphere masking views", "source", name, "array", a, "err", err)
		if prev, ok := col.good[a]; ok {
			ai.Masking = prev.Masking
		}
	} else {
		ai.Masking = &m
	}
	// Capacity is best effort: a failed read keeps last hour's numbers
	// and never blocks the performance pull.
	if srps, err := col.c.SRPs(ctx, apiVersion, a); err != nil {
		slog.Warn("unisphere srp capacity", "source", name, "array", a, "err", err)
		if len(srps) > 0 {
			col.srps[a] = mergeSRPs(srps, col.srps[a])
		}
	} else {
		col.srps[a] = srps
	}
	// Replication is best effort as well; a failed read keeps last hour's state.
	if rep, err := col.c.Replication(ctx, apiVersion, a, col.rep[a], MaxRepSGs); err != nil {
		slog.Warn("unisphere replication", "source", name, "array", a, "err", err)
		if len(rep.Groups) > 0 && len(col.rep[a].Groups) == 0 {
			col.rep[a] = rep
		}
	} else {
		if rep.Failed > 0 {
			slog.Warn("unisphere replication: storage groups not read", "source", name, "array", a, "failed", rep.Failed)
		}
		col.rep[a] = rep
	}
	return ai, sgs, nil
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
	if err := col.c.http.GetJSON(ctx, "/univmax/restapi/"+apiVersion+"/sloprovisioning/symmetrix/"+url.PathEscape(a), &d); err != nil {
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
			err := col.c.http.GetJSON(ctx, "/univmax/restapi/"+apiVersion+"/sloprovisioning/symmetrix/"+url.PathEscape(a), &d)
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

// window picks time_range (hours) to cover the gap since the last stored
// interval. Unisphere accepts 1, 2, 4, 8, 12 or 24. Without a gap, no filter
// returns just the latest interval.
func (col *Collector) window(key string, now time.Time) []string {
	last, ok := col.lastEnd[key]
	// Measure on the source's clock: a Unisphere 10 minutes behind ours is
	// not a gap and must not ask for an hour every cycle.
	// No filter returns only the newest interval, so it is enough only when
	// at most one interval closed since the last stored one. Two (one cycle
	// skipped by the breaker, or Unisphere closed an interval late and the
	// last cycle got nothing new) need a time_range, or the older one is
	// lost until the gap checker asks for a whole hour again.
	srcNow := now.Add(-col.sourceDelay())
	if iv := col.c.src.Interval.Duration; !ok || srcNow.Sub(last) <= iv+iv/2 {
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

// CategoryFiltered is Category with enhanced-API filters (joined by commas),
// for the collector: only the fields it stores are decoded (keepDecode).
func (c *Client) CategoryFiltered(ctx context.Context, array, category string, filters []string) (CategoryMetrics, error) {
	return c.categoryKeep(ctx, array, category, filters, keepDecode(category))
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

// CategoryKeep lists, per performance category SANset reads itself, the
// fields it stores. The category is asked with metric_type=All (for
// AllocatedCapacity), which answers every diagnostic metric of the category:
// on a real Unisphere well over a hundred per storage group, so storing all of
// them would be millions of series across 24 arrays where SANset uses a
// handful. A category not listed here (added in config) keeps every numeric field.
var CategoryKeep = map[string][]string{
	"StorageGroup": {"HostIOs", "HostReads", "HostWrites", "HostMBs", "ResponseTime", "ReadResponseTime",
		"WriteResponseTime", "AllocatedCapacity", "HostIOLimitPercentTimeExceeded"},
	"FEPort":     {"PercentBusy", "HostIOs", "HostMBs"},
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
				f, ok, _ := perfValue(v) // "NaN", "N/A", -1: left out (counted by scanBad)
				if !ok {
					continue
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
		more, err := col.c.CategoryFiltered(ctx, a, cat, append(append([]string{}, filters...), "id in ("+strings.Join(ids, ";")+")"))
		if err == nil {
			out = append(out, more.MetricInstances...)
			continue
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
