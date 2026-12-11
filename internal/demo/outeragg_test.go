package demo

import "testing"

// A query wrapped whole in sum(...) or max(...) is answered as one series,
// as VictoriaMetrics answers it; anything else keeps its series.
func TestOuterAgg(t *testing.T) {
	for q, want := range map[string]string{
		`sum(max by (svm, vserver, volume) (volume_total_ops{cluster="c"}))`: "sum",
		`max(volume_avg_latency{cluster="c",volume=~"a|b"})`:                 "max",
		`max(x{a=")"})`:                    "max",
		`sum(a) / sum(b)`:                  "",
		`(sum(a * b) / sum(b)) / 1000`:     "",
		`max(volume_avg_latency{}) / 1000`: "",
		`max by (volume) (x)`:              "",
		`min(x)`:                           "",
	} {
		if got := outerAgg(q); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
	e := Build(Scale{VCenters: 1, Hosts: 20, VMs: 100})
	m := &Metrics{E: e}
	raw := m.queryRaw(`sanset_vm_write_iops`, 1_800_000_000-3600, 1_800_000_000, 60e9)
	sum := m.query(`sum(sanset_vm_write_iops)`, 1_800_000_000-3600, 1_800_000_000, 60e9)
	if len(raw) < 2 || len(sum) != 1 || len(sum[0].Points) != len(raw[0].Points) {
		t.Fatalf("%d raw series, sum %d series", len(raw), len(sum))
	}
	var want float64
	for _, x := range raw {
		want += x.Points[0][1]
	}
	if got := sum[0].Points[0][1]; got < want*0.999 || got > want*1.001 {
		t.Fatalf("sum %v, raw series add to %v", got, want)
	}
}
