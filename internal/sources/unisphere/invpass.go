package unisphere

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// The hourly inventory is a pass that can span cycles (site bug 2026-12-09:
// "pmax partials every cycle; no NAA until a clean cycle"). It used to run
// inside one cycle's deadline in one go: an array read after the deadline
// got no inventory at all (so no NAA in the topology) and was not tried
// again for an hour, and the file was saved only at the very end.
//
// Now each pass has three stages per array: core (volumes and storage
// groups: the NAAs), extras (code level, masking, SRP capacity,
// replication) and ports (front-end ports; the classic fallback can be up
// to MaxPortCalls calls). All cores go first, so ports never hold up an
// NAA. Each array read has its own time limit, so one huge array cannot
// starve the others; the inventory uses at most invShare of the cycle
// when performance data is already flowing (all of it on a first start);
// an array that ran out of time, or was not reached, is read in the NEXT
// cycle, not in an hour. The file is saved after each stage that changed
// something, with the last good copy for arrays not read yet.

// invShare is the part of a cycle's time the inventory may use when
// performance data already flows (load rules: no overlap, one cycle).
const invShare = 0.6

// minArrayTimeout and minCallTimeout are the least time one array's
// inventory stage, or one performance call, gets while others wait (when
// the cycle has that much left). Variables so tests can shrink them.
var (
	minArrayTimeout = 20 * time.Second
	minCallTimeout  = 20 * time.Second
)

// maxInvTries bounds re-reads in one pass of an array whose core read
// failed (not timed out) and that has no last good copy.
const maxInvTries = 3

// invPass is an hourly inventory in progress.
type invPass struct {
	api   string
	ver   string
	list  []string // arrays of this pass, in order
	core  []string // volumes and storage groups still to read
	extra []string // code level, masking, SRP, replication still to read
	ports []string // front-end ports still to read
	tries map[string]int
}

func (p *invPass) pending() int { return len(p.core) + len(p.extra) + len(p.ports) }

// inventory runs a whole pass now, with no share limit (tests, tools).
func (col *Collector) inventory(ctx context.Context, now time.Time) error {
	if err := col.startInventory(ctx, now); err != nil {
		return err
	}
	_, err := col.runInventory(ctx, 0)
	return err
}

// startInventory begins an hourly pass: version, array list, the arrays
// to read. invAt always advances, so a pass that fails to start is tried
// again next hour (the arrays known keep their last good inventory).
func (col *Collector) startInventory(ctx context.Context, now time.Time) error {
	col.invAt = now
	name := col.c.src.Name
	ver, err := col.c.GetVersion(ctx)
	if err != nil {
		return err
	}
	metrics.SourceInfo(config.TypeUnisphere, name, ver.Version)
	// No refusal by version: a Unisphere without the enhanced API (9.2,
	// 10.0) is read through the classic one, read by read (sweep.go).
	arrays, api, err := col.c.ArraysAny(ctx, ver)
	if err != nil {
		return err
	}
	ver.APIVersion = api
	if len(col.c.src.Unisphere.Arrays) == 0 {
		arrays = col.localOnly(ctx, api, arrays)
	}
	col.loadGood()
	if known := len(col.good); !col.guard.Allow(config.TypeUnisphere, name, "arrays", known, len(arrays)) {
		arrays = arrays[:0:0]
		for a := range col.good {
			arrays = append(arrays, a)
		}
		slices.Sort(arrays)
	}
	for a := range col.good {
		if !slices.Contains(arrays, a) {
			delete(col.good, a)
		}
	}
	for a := range col.unread {
		if !slices.Contains(arrays, a) {
			delete(col.unread, a)
		}
	}
	// Arrays the last pass had not finished go first: a server whose pass
	// takes longer than an hour still reaches its last arrays.
	order := []string{}
	if old := col.pass; old != nil {
		for _, a := range slices.Concat(old.core, old.extra, old.ports) {
			if slices.Contains(arrays, a) && !slices.Contains(order, a) {
				order = append(order, a)
			}
		}
	}
	for _, a := range arrays {
		if !slices.Contains(order, a) {
			order = append(order, a)
		}
	}
	if col.invTook == nil {
		col.invTook = map[string]time.Duration{}
	}
	col.pass = &invPass{api: ver.APIVersion, ver: ver.Version, list: arrays, core: order, tries: map[string]int{}}
	col.invBusy = false
	return nil
}

// runInventory reads what the pass still has, within share (0: until ctx
// ends). progress says whether any array stage finished.
func (col *Collector) runInventory(ctx context.Context, share time.Duration) (progress bool, _ error) {
	p := col.pass
	if p == nil {
		return false, nil
	}
	name := col.c.src.Name
	var stop time.Time
	if share > 0 {
		stop = time.Now().Add(share)
	}
	if dl, ok := ctx.Deadline(); ok && (stop.IsZero() || dl.Before(stop)) {
		stop = dl
	}
	var errs []error
	var later []string // arrays not reached: share used
	col.invBusy = false
	suspect := ""
	var busyErr error

	// Stage 1: volumes and storage groups (the NAAs).
	core := p.core
	p.core = nil
	changed := false
	for i, a := range core {
		if busyErr != nil || ctx.Err() != nil || !stop.IsZero() && time.Until(stop) <= 0 {
			p.core = append(p.core, core[i:]...)
			if busyErr == nil {
				later = append(later, core[i:]...)
			}
			break
		}
		actx, cancel := col.arrayCtx(ctx, stop, a, len(core)-i)
		t0 := time.Now()
		ai, sgs, err := col.readCore(actx, a)
		timedOut := err != nil && isTimeout(actx, err)
		cancel()
		prev, hasPrev := col.good[a]
		if httpx.IsUnavailable(err) {
			if suspect != "" {
				busyErr, col.invBusy = err, true
			} else {
				suspect = a
			}
		}
		switch {
		case err == nil && hasPrev && !col.guard.Allow(config.TypeUnisphere, name, a+"/volumes", len(prev.Volumes), len(ai.Volumes)):
			p.extra = append(p.extra, a) // 0 or far fewer volumes: last good kept
		case err == nil:
			col.invTook[a] = time.Since(t0)
			// Expected each cycle: the groups with devices (an empty group never reports).
			col.sgIDs[a], _ = sgsWithVolumes(sgs, ai.Volumes)
			delete(col.noRefetch, a) // a new id list: every missing group gets its re-fetch again
			col.counts[a] = [2]int{len(ai.Volumes), len(sgs)}
			if hasPrev { // not read yet this pass: last hour's
				ai.Ports, ai.Masking, ai.Ucode = prev.Ports, prev.Masking, prev.Ucode
			}
			if ai.Ucode == "" {
				ai.Ucode = col.info[a].Ucode
			}
			col.good[a] = ai
			delete(col.unread, a)
			p.extra = append(p.extra, a)
			changed, progress = true, true
		default:
			retry := timedOut || httpx.IsUnavailable(err) || !hasPrev && p.tries[a] < maxInvTries-1
			if !timedOut {
				p.tries[a]++
			}
			what := fmt.Sprintf("array %s: %v", a, err)
			if timedOut {
				what = fmt.Sprintf("array %s: device list read timed out after %s", a, time.Since(t0).Round(time.Second))
			}
			switch {
			case hasPrev && retry:
				what += "; last good inventory kept, read again next cycle"
			case hasPrev:
				what += "; last good inventory kept"
			case retry:
				what += "; no devices (no NAA) for it until it is read, read again next cycle"
			default:
				what += "; no devices (no NAA) for it, read again next hour"
			}
			errs = append(errs, errors.New(what))
			if hasPrev {
				sources.Problem(config.TypeUnisphere, name, "array_inventory_kept", what)
				changed = true // the last good copy goes in the file
			} else {
				sources.Problem(config.TypeUnisphere, name, "array_inventory_missing", what)
				col.noteUnread(a, err, timedOut)
				changed = true // the unread list goes in the file
			}
			if retry {
				p.core = append(p.core, a) // next cycle; a timed-out array goes last
			}
		}
	}
	if changed || col.served.Load() == nil {
		errs = append(errs, col.saveInventory())
	}

	// Stage 2 and 3: best-effort details, never before every core is in.
	if busyErr == nil {
		changed = false
		for _, st := range []struct {
			list *[]string
			next *[]string
			read func(context.Context, string) error
		}{
			{&p.extra, &p.ports, func(c context.Context, a string) error { return col.readExtras(c, p.api, a) }},
			{&p.ports, nil, func(c context.Context, a string) error { return col.readPorts(c, p.api, a) }},
		} {
			todo := *st.list
			*st.list = nil
			for i, a := range todo {
				if ctx.Err() != nil || !stop.IsZero() && time.Until(stop) <= 0 {
					*st.list = append(*st.list, todo[i:]...)
					later = append(later, todo[i:]...)
					break
				}
				actx, cancel := col.arrayCtx(ctx, stop, "", len(todo)-i)
				rerr := st.read(actx, a)
				cut := actx.Err() != nil
				if !cut && rerr != nil {
					// Half-working: said in the cycle's error (Settings >
					// Sources, probe), not only in the log.
					errs = append(errs, rerr)
				}
				cancel()
				if cut {
					*st.list = append(*st.list, a) // cut by its time: resumes next cycle (ports from the cache)
					continue
				}
				changed, progress = true, true
				if st.next != nil {
					*st.next = append(*st.next, a)
				}
			}
		}
		if changed {
			errs = append(errs, col.saveInventory())
		}
	} else {
		errs = append(errs, fmt.Errorf("busy, inventory of %s continues next cycle: %w", strings.Join(p.core, " "), busyErr))
	}
	if len(later) > 0 {
		slices.Sort(later)
		later = slices.Compact(later)
		msg := fmt.Sprintf("inventory of array %s continues next cycle (the inventory's share of this cycle was used)", strings.Join(later, ", "))
		slog.Info("unisphere "+msg, "source", name)
		sources.Problem(config.TypeUnisphere, name, "inventory_continues", msg)
	}
	if p.pending() == 0 {
		col.pass = nil
	}
	return progress, errors.Join(errs...)
}

// arrayCtx gives one array stage its time: all that is left when it is the
// last one waiting, else a third of it (at least minArrayTimeout, and at
// least 1.5 times what the array's last device read took).
func (col *Collector) arrayCtx(ctx context.Context, stop time.Time, a string, waiting int) (context.Context, context.CancelFunc) {
	if stop.IsZero() {
		return context.WithCancel(ctx)
	}
	left := time.Until(stop)
	d := left
	if waiting > 1 {
		d = max(left/3, minArrayTimeout, col.invTook[a]*3/2)
	}
	return context.WithTimeout(ctx, min(d, left))
}

// saveInventory writes the file from the last good copy of every array of
// the pass (read this pass or kept), and sets the arrays the performance
// pull reads.
func (col *Collector) saveInventory() error {
	p := col.pass
	inv := &Inventory{Source: col.c.src.Name, Version: p.ver, Collected: time.Now().UTC()}
	var have []string
	for _, a := range p.list {
		ai, ok := col.good[a]
		if !ok {
			// Listed by the server, no devices: said in the file, so the
			// topology shows the array as unread, not as absent.
			u, ok := col.unread[a]
			if !ok {
				u = UnreadArray{Array: a, State: UnreadPending, Reason: "listed by Unisphere, not read yet (read continues next cycle)"}
			}
			inv.Unread = append(inv.Unread, u)
			continue
		}
		if _, ok := col.counts[a]; !ok { // kept from a saved file after a restart
			col.counts[a] = [2]int{len(ai.Volumes), 0}
		}
		inv.Arrays = append(inv.Arrays, ai)
		have = append(have, a)
	}
	if len(have) > 0 {
		col.arrays = have
		m := make(map[string]bool, len(have))
		for _, a := range have {
			m[a] = true
		}
		col.served.Store(&m)
	}
	// Saved on every change, not only when the content differs: a lost or
	// broken file comes back within the hour. The build key ignores collected.
	if col.Dir != "" && len(inv.Arrays)+len(inv.Unread) > 0 {
		return inv.Save(col.Dir)
	}
	return nil
}

// readCore reads one array's volumes (with their NAAs) and storage group ids.
func (col *Collector) readCore(ctx context.Context, a string) (ArrayInventory, []string, error) {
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
	// Host I/O limit values, best effort: a failed read keeps last hour's.
	// Service levels come in the same call.
	if d, err := col.c.SGDetails(ctx, a); err == nil {
		if d.Limits != nil {
			if col.ioLim == nil {
				col.ioLim = map[string][]SGIOLimit{}
			}
			col.ioLim[a] = d.Limits
		}
		if d.Levels != nil {
			if col.slo == nil {
				col.slo = map[string][]SGLevel{}
			}
			col.slo[a] = d.Levels
		}
	}
	return ArrayInventory{Array: a, Volumes: vols}, sgs, nil
}

// readExtras refreshes one array's code level, masking, capacity and
// replication state, best effort: a failed read keeps last hour's.
func (col *Collector) readExtras(ctx context.Context, apiVersion, a string) error {
	name := col.c.src.Name
	var errs []error
	ai, ok := col.good[a]
	ucode := col.arrayCode(ctx, apiVersion, a)
	// Masking (views, port groups, initiator groups) is best effort: a failed
	// read keeps last hour's; without any, impact judges lanes by zoning alone.
	if col.masks == nil {
		col.masks = maskCache{}
	}
	if m, err := col.c.Masking(ctx, apiVersion, a, col.masks); err != nil {
		slog.Warn("unisphere masking views", "source", name, "array", a, "err", err)
		errs = append(errs, fmt.Errorf("array %s: masking views not read (%v); %s", a, err, keptOr(ai.Masking != nil, "impact judges lanes by zoning alone")))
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
		col.noteRep(a, err, time.Now())
		if len(rep.Groups) > 0 && len(col.rep[a].Groups) == 0 {
			col.rep[a] = rep
		}
	} else {
		if rep.Failed > 0 {
			slog.Warn("unisphere replication: storage groups not read", "source", name, "array", a, "failed", rep.Failed)
		}
		col.noteRep(a, nil, time.Now())
		col.rep[a] = rep
	}
	if ok {
		if ucode != "" {
			ai.Ucode = ucode
		}
		ai.RDF = rdfModes(col.rep[a])
		ai.Metro = metroPairs(col.rep[a]) // SRDF/Metro bias and witness (metro.go)
		col.good[a] = ai
	}
	return errors.Join(errs...)
}

// keptOr says what a failed best-effort read leaves.
func keptOr(kept bool, without string) string {
	if kept {
		return "last hour's kept"
	}
	return "none yet: " + without
}

// readPorts reads one array's front-end ports, best effort: without them
// the VM diagnosis has no FE port row, so a failed read keeps last hour's.
func (col *Collector) readPorts(ctx context.Context, apiVersion, a string) error {
	ports, info, err := col.c.FEPorts(ctx, apiVersion, a)
	if err != nil || len(ports) == 0 {
		slog.Warn("unisphere ports", "source", col.c.src.Name, "array", a, "info", info, "err", err)
		why := info
		if err != nil {
			why = err.Error()
		}
		if why == "" {
			why = "no front-end port with a WWPN in the answer"
		}
		ai := col.good[a]
		return fmt.Errorf("array %s: front-end ports not read (%s); %s", a, why, keptOr(len(ai.Ports) > 0, "no FE port rows or FEPort metrics links for it"))
	}
	if ai, ok := col.good[a]; ok {
		ai.Ports = ports
		col.good[a] = ai
	}
	return nil
}

// isTimeout says whether a read failed because it ran out of time: its own
// context ended, or the client gave up waiting (headers, a stalled body).
func isTimeout(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, httpx.ErrStalled) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// noteUnread records why an array the server lists has no devices: a
// refusal (401/403/404 on its volumes) is "not registered", else "failed".
// Since stays the first failure of the run.
func (col *Collector) noteUnread(a string, err error, timedOut bool) {
	if col.unread == nil {
		col.unread = map[string]UnreadArray{}
	}
	u := UnreadArray{Array: a, State: UnreadFailed, Since: time.Now().UTC()}
	var se *httpx.StatusError
	if errors.As(err, &se) && (se.Code == 401 || se.Code == 403 || se.Code == 404) {
		u.State = UnreadNotRegistered
	}
	switch {
	case timedOut:
		u.Reason = "device list read timed out"
	case httpx.Why(err) != "":
		u.Reason = httpx.Why(err)
	default:
		u.Reason = err.Error()
	}
	if old, ok := col.unread[a]; ok && !old.Since.IsZero() {
		u.Since = old.Since
	}
	col.unread[a] = u
}
