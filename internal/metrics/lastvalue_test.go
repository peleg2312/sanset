package metrics

import (
	"fmt"
	"runtime"
	"sort"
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

// State values stop 15 minutes after their last observation (a dead source
// does not look current), unless observed with a longer TTL; performance
// values keep their timestamp until maxAge.
func TestReemitStateTTL(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		after time.Duration
		want  []string
	}{
		{"10m: all", 10 * time.Minute, []string{"baseline", "cap", "perf"}},
		{"20m: default state gone", 20 * time.Minute, []string{"baseline", "perf"}},
		{"8h: only perf (maxAge 24h)", 8 * time.Hour, []string{"perf"}},
		{"25h: nothing", 25 * time.Hour, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lv := NewLastValues(24 * time.Hour)
			lv.Observe([]Sample{NewSample("perf", 1, t0)}, false)
			lv.Observe([]Sample{NewSample("cap", 2, t0)}, true)
			lv.ObserveStateFor([]Sample{NewSample("baseline", 3, t0)}, 7*time.Hour)
			var got []string
			for _, s := range lv.Reemit(t0.Add(tc.after), 5*time.Minute) {
				got = append(got, s.Name)
			}
			sort.Strings(got)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("re-emitted %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDropInstanceAndReset(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	lv := NewLastValues(time.Hour)
	lv.Observe([]Sample{
		NewSample("a", 1, t0, L("instance", "u4p-1")),
		NewSample("a", 1, t0, L("array", "x"), L("instance", "u4p-1")),
		NewSample("a", 1, t0, L("instance", "u4p-10")),
		NewSample("a", 1, t0, L("xinstance", "u4p-1")),
	}, false)
	if n := lv.DropInstance("u4p-1"); n != 2 || lv.Len() != 2 {
		t.Fatalf("dropped %d, left %d; want 2, 2", n, lv.Len())
	}
	lv.Reset()
	if lv.Len() != 0 || len(lv.Reemit(t0, time.Minute)) != 0 {
		t.Fatal("reset kept series")
	}
}

// TestReemitEachBatches: the re-emit in batches sends every series once,
// in batches no larger than asked, the same as Reemit.
func TestReemitEachBatches(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	lv := NewLastValues(time.Hour)
	lv.Observe(lvSamples(1003, t0), false)
	seen := map[string]bool{}
	calls := 0
	n, err := lv.ReemitEach(t0.Add(time.Minute), 5*time.Minute, 100, func(s []Sample) error {
		calls++
		if len(s) > 100 {
			t.Fatalf("batch of %d", len(s))
		}
		for _, x := range s {
			if seen[x.Key()] {
				t.Fatalf("%s twice", x.Key())
			}
			seen[x.Key()] = true
		}
		return nil
	})
	if err != nil || n != 1003 || len(seen) != 1003 || calls != 11 {
		t.Fatalf("n=%d seen=%d calls=%d err=%v", n, len(seen), calls, err)
	}
	if got := len(lv.Reemit(t0.Add(time.Minute), 5*time.Minute)); got != 1003 {
		t.Fatalf("Reemit %d", got)
	}
	stop := fmt.Errorf("stop")
	n, err = lv.ReemitEach(t0.Add(time.Minute), 5*time.Minute, 100, func([]Sample) error { return stop })
	if err != stop || n != 100 {
		t.Fatalf("on error: n=%d err=%v", n, err)
	}
}
