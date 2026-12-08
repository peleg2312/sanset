package probe

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

const fePath = "/univmax/rest/v1/systems/000197900123/performance-categories/FEPort"

// sample runs one sampled cycle with these answers.
func sample(t *testing.T, d *DriftSentinel, at time.Time, ok bool, bodies ...string) []DriftChange {
	t.Helper()
	if !d.Begin(at) {
		t.Fatalf("cycle at %v not sampled", at)
	}
	for _, b := range bodies {
		d.Observe(httpx.Response{Method: "GET", Path: fePath, Status: 200, Body: []byte(b)})
	}
	return d.End(at, ok)
}

func TestDriftSentinel(t *testing.T) {
	src := config.Source{Type: config.TypeUnisphere, Name: "unis03", Unisphere: config.UnisphereOptions{Categories: []string{"FEPort"}}}
	base := `{"metric_instances":[{"id":"FA-1D:4","metrics":[{"PercentBusy":12.5,"timestamp":1700000000000,"Other":1}]}]}`
	noBusy := `{"metric_instances":[{"id":"FA-1D:4","metrics":[{"timestamp":1700000000000,"Other":1,"PercentBusyPct":3}]}]}`
	retyped := `{"metric_instances":[{"id":"FA-1D:4","metrics":[{"PercentBusy":"12.5","timestamp":1700000000000,"Other":1}]}]}`
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	hour := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Hour) }
	find := func(cs []DriftChange, field, change string) *DriftChange {
		for i := range cs {
			if cs[i].Field == field && cs[i].Change == change {
				return &cs[i]
			}
		}
		return nil
	}
	cases := []struct {
		name   string
		bodies []string
		ok     bool
		want   [][2]string // field, change that must be open
		absent [][2]string
	}{
		{"baseline", []string{base}, true, nil, [][2]string{{"metric_instances.metrics.PercentBusy", DriftMissing}}},
		{"same again", []string{base}, true, nil, [][2]string{{"metric_instances.metrics.PercentBusy", DriftMissing}}},
		{"dropped once: not yet", []string{noBusy}, true, [][2]string{{"metric_instances.metrics.PercentBusyPct", DriftNew}}, [][2]string{{"metric_instances.metrics.PercentBusy", DriftMissing}}},
		{"failed cycle: no missing", []string{noBusy}, false, nil, [][2]string{{"metric_instances.metrics.PercentBusy", DriftMissing}}},
		{"dropped twice: raised", []string{noBusy}, true, [][2]string{{"metric_instances.metrics.PercentBusy", DriftMissing}}, nil},
	}
	d := NewDriftSentinel(src, t.TempDir())
	for i, tc := range cases {
		got := sample(t, d, hour(i), tc.ok, tc.bodies...)
		for _, w := range tc.want {
			if c := find(got, w[0], w[1]); c == nil {
				t.Errorf("%s: want %s %s open, got %+v", tc.name, w[0], w[1], got)
			}
		}
		for _, w := range tc.absent {
			if c := find(got, w[0], w[1]); c != nil {
				t.Errorf("%s: %s %s open too early", tc.name, w[0], w[1])
			}
		}
	}
	if c := find(d.Open(), "metric_instances.metrics.PercentBusy", DriftMissing); c == nil || !c.Used {
		t.Fatalf("PercentBusy must be a used field: %+v", c)
	}
	if c := find(d.Open(), "metric_instances.metrics.PercentBusyPct", DriftNew); c == nil || c.Used {
		t.Fatalf("PercentBusyPct is not used: %+v", c)
	}
	// Reloaded from its file: the state survives a restart.
	d2 := NewDriftSentinel(src, filepath.Dir(filepath.Dir(d.File)))
	if len(d2.Open()) != len(d.Open()) {
		t.Fatalf("state not kept: %d vs %d", len(d2.Open()), len(d.Open()))
	}
	// Not sampled within the hour.
	if d.Begin(hour(len(cases) - 1).Add(10 * time.Minute)) {
		t.Fatal("sampled twice within an hour")
	}
	// Type change on a fresh sentinel.
	d3 := NewDriftSentinel(src, "")
	sample(t, d3, hour(0), true, base)
	got := sample(t, d3, hour(1), true, retyped)
	if c := find(got, "metric_instances.metrics.PercentBusy", DriftType); c == nil || c.Detail != "number -> string" || !c.Used {
		t.Fatalf("type change: %+v", got)
	}
	// Old changes close after a week.
	got = sample(t, d3, hour(24*8), true, retyped)
	if c := find(got, "metric_instances.metrics.PercentBusy", DriftType); c != nil {
		t.Fatalf("not closed after a week: %+v", c)
	}
	// A cut answer never makes keys "missing".
	d4 := NewDriftSentinel(src, "")
	sample(t, d4, hour(0), true, base)
	for h := 1; h <= 3; h++ {
		if !d4.Begin(hour(h)) {
			t.Fatal("not sampled")
		}
		d4.Observe(httpx.Response{Path: fePath, Status: 200, Body: []byte(noBusy), Truncated: true})
		if c := find(d4.End(hour(h), true), "metric_instances.metrics.PercentBusy", DriftMissing); c != nil {
			t.Fatal("missing raised from a cut answer")
		}
	}
}
