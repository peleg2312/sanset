package metrics

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// TestForgetInstance: a removed source (or a replica that stopped leading)
// leaves no frozen per-source values on /metrics; other sources keep theirs.
func TestForgetInstance(t *testing.T) {
	RecordPull(PullResult{Source: "mds", Instance: "mds-x1", OK: true, Duration: time.Second})
	RecordPull(PullResult{Source: "mds", Instance: "mds-x1", OK: false})
	RecordPull(PullResult{Source: "mds", Instance: "mds-x10", OK: true})
	Gauge(`sanset_gap_coverage_ratio{source="mds",instance="mds-x1"}`, 0.5)
	Gauge(`sanset_inventory_kept{source="mds",instance="mds-x1",object="ports"}`, 1)
	Gauge(`sanset_odd{id="instance=\"mds-x1\",x",instance="other"}`, 1) // the name inside a value is not the label
	SourceInfo("mds", "mds-x1", "9.4(2)")

	ForgetInstance("mds-x1")
	var b bytes.Buffer
	WritePrometheus(&b)
	out := b.String()
	if strings.Contains(out, `instance="mds-x1"}`) || strings.Contains(out, `instance="mds-x1",`) {
		t.Errorf("mds-x1 still on /metrics:\n%s", grep(out, "mds-x1"))
	}
	for _, want := range []string{`sanset_pull_duration_seconds{source="mds",instance="mds-x10"}`, `sanset_odd{`} {
		if !strings.Contains(out, want) {
			t.Errorf("%s dropped", want)
		}
	}
	// It comes back when the source pulls again.
	SourceInfo("mds", "mds-x1", "9.4(2)")
	RecordPull(PullResult{Source: "mds", Instance: "mds-x1", OK: true})
	b.Reset()
	WritePrometheus(&b)
	if !strings.Contains(b.String(), `sanset_source_info{source="mds",instance="mds-x1",version="9.4(2)"} 1`) ||
		!strings.Contains(b.String(), `sanset_source_last_success_timestamp{source="mds",instance="mds-x1"}`) {
		t.Errorf("not back after a new pull:\n%s", grep(b.String(), "mds-x1"))
	}
}

func grep(s, sub string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

type chanSink chan []Sample

func (c chanSink) Write(_ context.Context, s []Sample) error { c <- s; return nil }

// TestSelfSamplesToExtra: an external VictoriaMetrics set on the Settings
// screen gets the pull metrics too (vmagent's scrape only reaches the built-in).
func TestSelfSamplesToExtra(t *testing.T) {
	RecordPull(PullResult{Source: "aria", Instance: "aria-x9", OK: true, Duration: 2 * time.Second, Interval: time.Hour})
	now := time.Unix(1796746800, 0)
	var tee Tee
	tee.Primary = chanSink(make(chan []Sample, 1))
	tee.WriteExtra(SelfSamples(now)) // no extra target: nothing, no panic
	got := make(chanSink, 4)
	tee.SetExtra(got, "ext")
	defer tee.SetExtra(nil, "")
	tee.WriteExtra(SelfSamples(now))
	select {
	case s := <-got:
		want := map[string]float64{
			`sanset_pull_duration_seconds{instance="aria-x9",source="aria"}`: 2,
			`sanset_pull_interval_seconds{instance="aria-x9",source="aria"}`: 3600,
		}
		for _, x := range s {
			if v, ok := want[x.Key()]; ok {
				if x.Value != v || !x.Time.Equal(now) {
					t.Errorf("%s = %v at %v", x.Key(), x.Value, x.Time)
				}
				delete(want, x.Key())
			}
		}
		if len(want) > 0 {
			t.Errorf("missing %v", want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nothing reached the extra target")
	}
	if len(tee.Primary.(chanSink)) != 0 {
		t.Error("self samples went to the primary: vmagent already scrapes them")
	}
}

// A removed source gives its problem keys back (the cap is 512 keys).
func TestForgetInstanceFreesProblemKeys(t *testing.T) {
	ProblemDetail("unisphere", "dc1/pmax", "x", "d")
	ProblemDetail("unisphere", "dc1/pmax-2", "x", "d")
	ForgetInstance("dc1/pmax")
	probMu.Lock()
	defer probMu.Unlock()
	if _, ok := probNames["unisphere/dc1/pmax/x"]; ok {
		t.Error("key of the removed source kept")
	}
	if _, ok := probNames["unisphere/dc1/pmax-2/x"]; !ok {
		t.Error("key of another source dropped")
	}
}
