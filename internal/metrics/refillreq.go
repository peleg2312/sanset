package metrics

import (
	"sync/atomic"
	"time"
)

// AskRefill records a refill request in p, keeping the EARLIEST time asked
// for until a cycle takes it. The gap checker asks every 5 minutes and marks
// each hole as asked; while a source is held (lockout, breaker) the next ask
// is for a newer hole, and a plain Store would drop the older, bigger one.
func AskRefill(p *atomic.Pointer[time.Time], t time.Time) {
	for {
		old := p.Load()
		if old != nil && !t.Before(*old) {
			return
		}
		if p.CompareAndSwap(old, &t) {
			return
		}
	}
}
