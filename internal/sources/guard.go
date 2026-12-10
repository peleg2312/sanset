// Package sources holds small helpers shared by the source packages.
//
// The shrink guard: a source that suddenly reports far fewer objects than
// last time (a switchover, a half-written export, an array that answers [])
// must not wipe good inventory. The collector keeps the last good read,
// records a problem, and accepts the smaller read only when it repeats
// ConfirmReads times in a row (a real decommission).
package sources

import (
	"fmt"
	"log/slog"
	"sync"

	"github.com/peleg2312/sanset/internal/metrics"
)

// ConfirmReads is how many shrunk reads in a row are believed.
const ConfirmReads = 3

// Shrunk reports a read that dropped to 0 or lost more than half of prev.
// prev 0 (nothing known yet) is never a shrink.
func Shrunk(prev, cur int) bool {
	if prev <= 0 {
		return false
	}
	return cur <= 0 || cur*2 < prev
}

// Guard counts shrunk reads per key (source/instance/object).
type Guard struct {
	mu   sync.Mutex
	seen map[string]int
}

// Allow says whether cur may replace prev for key. A shrunk read is refused
// (and a problem recorded) until it has been seen ConfirmReads times in a row.
// source and instance label the problem metric.
func (g *Guard) Allow(source, instance, key string, prev, cur int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.seen == nil {
		g.seen = map[string]int{}
	}
	if !Shrunk(prev, cur) {
		delete(g.seen, key)
		setKept(source, instance, key, false)
		return true
	}
	g.seen[key]++
	n := g.seen[key]
	if n >= ConfirmReads {
		delete(g.seen, key)
		Problem(source, instance, "shrink_accepted", fmt.Sprintf("%s: %d -> %d, seen %d reads in a row", key, prev, cur, n))
		setKept(source, instance, key, false)
		return true
	}
	Problem(source, instance, "shrink_kept_last_good", fmt.Sprintf("%s: %d -> %d (read %d of %d)", key, prev, cur, n, ConfirmReads))
	setKept(source, instance, key, true)
	return false
}

// Problem logs a data problem of a source and counts it in
// sanset_source_problems_total{source,instance,kind}.
func Problem(source, instance, kind, detail string) {
	slog.Warn("source data problem", "source", source, "instance", instance, "kind", kind, "detail", detail)
	metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_source_problems_total{source=%q,instance=%q,kind=%q}`, source, instance, kind)).Inc()
	metrics.ProblemDetail(source, instance, kind, detail)
}

// setKept sets sanset_inventory_kept{source,instance,object} to 1 while the
// last good inventory is served instead of a shrunk read.
func setKept(source, instance, key string, kept bool) {
	v := 0.0
	if kept {
		v = 1
	}
	metrics.Gauge(fmt.Sprintf(`sanset_inventory_kept{source=%q,instance=%q,object=%q}`, source, instance, key), v)
}

// Absent decides what a cycle with fewer objects than the inventory listed
// means. Objects are removed all the time (a volume or LUN deleted, a PVC
// gone, a port-channel removed) and the inventory is read only hourly, so
// fewer objects is "partly working" (an error wrapping incomplete) only on
// real evidence: the read itself failed, or nothing answered at all. Else a
// note (kind objects_absent) and nil: the source stays working.
func Absent(source, instance string, readFailed bool, got, want int, what, why string, incomplete error) error {
	if got >= want {
		return nil
	}
	if readFailed || got == 0 {
		return fmt.Errorf("%d of %d %s missing: %w", want-got, want, what, incomplete)
	}
	Problem(source, instance, "objects_absent", fmt.Sprintf("%d of %d %s gave nothing this cycle (%s): left out, not an error", want-got, want, what, why))
	return nil
}
