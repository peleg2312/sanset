package metrics

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// lvSamples builds n samples shaped like a VM latency series.
func lvSamples(n int, t time.Time) []Sample {
	out := make([]Sample, n)
	for i := range out {
		out[i] = NewSample("sanset_vm_write_latency_ms", float64(i), t,
			L("source", "aria-01"), L("vc", fmt.Sprintf("vcsa-prod-%02d", i%14)), L("vm", fmt.Sprintf("app-%06d", i)),
			L("cluster", fmt.Sprintf("CL%03d", i%159)), L("host", fmt.Sprintf("esx-r%02d-%02d", i%40, i%64)))
	}
	return out
}

// BenchmarkLastValues1M is one 5-minute cycle at 1M series: observe every
// series again, then re-emit. It reports the store's heap.
func BenchmarkLastValues1M(b *testing.B) {
	const n = 1_000_000
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	lv := NewLastValues(time.Hour)
	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	lv.Observe(lvSamples(n, t0), false)
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	next := lvSamples(n, t0.Add(5*time.Minute))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lv.Observe(next, false)
		if got := len(lv.Reemit(t0.Add(6*time.Minute), 5*time.Minute)); got != n {
			b.Fatal(got)
		}
	}
	b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc)/1e6, "MB-heap")
}

// TestLastValuesDropKeepsOthers drops stale series from the middle of the
// store and keeps every live one findable and updatable.
func TestLastValuesDropKeepsOthers(t *testing.T) {
	lv := NewLastValues(time.Hour)
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 10; i++ {
		ts := t0
		if i%3 == 0 {
			ts = t0.Add(-2 * time.Hour) // stale at reemit
		}
		lv.Observe([]Sample{NewSample("m", float64(i), ts, L("i", fmt.Sprint(i)))}, false)
	}
	if n := len(lv.Reemit(t0, 5*time.Minute)); n != 6 || lv.Len() != 6 {
		t.Fatalf("live %d, len %d, want 6", n, lv.Len())
	}
	for i := 0; i < 10; i++ {
		lv.Observe([]Sample{NewSample("m", float64(100+i), t0.Add(time.Minute), L("i", fmt.Sprint(i)))}, false)
	}
	got := map[string]float64{}
	var b strings.Builder
	for _, s := range lv.Reemit(t0.Add(time.Minute), 5*time.Minute) {
		got[s.Key()] = s.Value
		s.AppendText(&b)
	}
	if len(got) != 10 || got[`m{i="4"}`] != 104 || got[`m{i="3"}`] != 103 {
		t.Fatalf("after re-add: %v", got)
	}
	if !strings.Contains(b.String(), `m{i="4"} 104 `) {
		t.Fatalf("text: %s", b.String())
	}
}
