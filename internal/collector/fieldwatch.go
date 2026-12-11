package collector

// Site assumptions (docs/field-checks.md): every source cycle runs with a
// probe.FieldWatch on its context. It parses only the answers of call kinds
// not checked in the last hour (no extra call) and exports each expected
// field's state as sanset_source_field_found.

import (
	"fmt"
	"sync"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
)

const fieldMetric = "sanset_source_field_found"

var (
	fieldMu     sync.Mutex
	fieldSeries = map[string]map[string]bool{} // source/instance -> exported series names
)

// fieldValue: 1 found, 0.5 the key comes but always empty, 0 missing.
func fieldValue(status string) (float64, bool) {
	switch status {
	case probe.Found:
		return 1, true
	case probe.Empty:
		return 0.5, true
	case probe.Missing:
		return 0, true
	}
	return 0, false // not asked: no series
}

// exportFields publishes sanset_source_field_found{source,instance,field,used}
// for each field checked at least once, and drops series no longer true.
func exportFields(source, instance string, states []probe.FieldState) {
	fieldMu.Lock()
	defer fieldMu.Unlock()
	k := source + "/" + instance
	now := map[string]bool{}
	for _, st := range states {
		v, ok := fieldValue(st.Status)
		if !ok {
			continue
		}
		name := fmt.Sprintf(fieldMetric+`{source=%q,instance=%q,field=%q,used=%q}`, source, instance, st.Field, st.Used)
		metrics.Gauge(name, v)
		now[name] = true
	}
	for name := range fieldSeries[k] {
		if !now[name] {
			metrics.Self.UnregisterMetric(name)
		}
	}
	fieldSeries[k] = now
}

// teeObserver hands each answer to the drift sentinel and the field watch.
type teeObserver struct {
	d  *probe.DriftSentinel
	fw *probe.FieldWatch
}

func (t *teeObserver) Observe(r httpx.Response) {
	t.d.Observe(r)
	t.fw.Observe(r)
}

// ObserveLimit: both keep at most 1 MiB of an answer.
func (t *teeObserver) ObserveLimit() int { return max(t.d.ObserveLimit(), t.fw.ObserveLimit()) }
