package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// Fine writes the 20 s store (docs/vcenter.md "20 s for 30 days"): its own
// VictoriaMetrics pair, 30-day retention, that keeps vCenter's 20 s VM
// samples the main store keeps only as 5-minute averages and peaks. Every
// copy gets every batch, in the background: a slow or down copy never holds
// up a cycle or the main store. A copy that stays down loses its oldest
// batches (the other copy keeps them; the API reads both).
type Fine struct{ outs []*fineOut }

type fineOut struct {
	w *Writer
	q chan []Sample
}

// fineDepth is how many cycles' batches wait per copy (one vCenter's 5
// minutes is ~300k samples at full scale).
const fineDepth = 4

// NewFine starts one writer per import URL. No URL: nil (off).
func NewFine(urls []string) *Fine {
	if len(urls) == 0 {
		return nil
	}
	f := &Fine{}
	for _, u := range urls {
		o := &fineOut{w: &Writer{URL: u, Hint: "the 20 s store (vmfine)"}, q: make(chan []Sample, fineDepth)}
		go o.run()
		f.outs = append(f.outs, o)
	}
	return f
}

// Write queues s for every copy and returns at once.
func (f *Fine) Write(s []Sample) {
	if f == nil || len(s) == 0 {
		return
	}
	for _, o := range f.outs {
		for pushed := false; !pushed; {
			select {
			case o.q <- s:
				pushed = true
			default:
				select { // full: drop the oldest batch
				case <-o.q:
					Self.GetOrCreateCounter(fmt.Sprintf(`sanset_fine_write_dropped_total{target=%q}`, o.w.URL)).Inc()
				default:
				}
			}
		}
	}
}

func (o *fineOut) run() {
	var lastLog time.Time
	for b := range o.q {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := o.w.Write(ctx, b)
		cancel()
		if err != nil {
			Self.GetOrCreateCounter(fmt.Sprintf(`sanset_fine_write_errors_total{target=%q}`, o.w.URL)).Inc()
			if time.Since(lastLog) >= time.Minute {
				slog.Warn("20 s store write failed (the 5-minute numbers are not affected)", "target", o.w.URL, "samples", len(b), "err", err)
				lastLog = time.Now()
			}
			continue
		}
		Gauge(fmt.Sprintf(`sanset_fine_write_last_success_timestamp{target=%q}`, o.w.URL), float64(time.Now().Unix()))
	}
}
