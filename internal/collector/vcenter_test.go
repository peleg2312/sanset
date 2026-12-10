package collector

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

func TestVCCover(t *testing.T) {
	now := time.Now()
	vmS := func(name, vc, vm string) metrics.Sample {
		return metrics.NewSample(name, 1, now, metrics.L("vc", vc), metrics.L("vm", vm))
	}
	var c vcCover
	c.note([]metrics.Sample{vmS("sanset_vm_read_latency_ms", "vc01.corp.local", "App01"), vmS("sanset_esx_cpu_usage_pct", "vc01", "x")}, now)
	for _, tc := range []struct {
		name string
		s    metrics.Sample
		at   time.Time
		kept bool
	}{
		{"covered: same VM, short vc name", vmS("sanset_vm_read_latency_ms", "VC01", "app01"), now, false},
		{"another metric Aria alone has", vmS("sanset_vm_guest_used_pct", "vc01", "app01"), now, true},
		{"another VM", vmS("sanset_vm_read_latency_ms", "vc01", "app02"), now, true},
		{"another vCenter", vmS("sanset_vm_read_latency_ms", "vc02", "app01"), now, true},
		{"vCenter numbers too old: Aria again", vmS("sanset_vm_read_latency_ms", "vc01", "app01"), now.Add(vcCoverTTL + time.Minute), true},
	} {
		got := c.filter([]metrics.Sample{tc.s}, tc.at)
		if (len(got) == 1) != tc.kept {
			t.Errorf("%s: kept %v, want %v", tc.name, len(got) == 1, tc.kept)
		}
	}
	if eq := equalFoldVC("vc01.corp.local", "VC01"); !eq {
		t.Error("vc01.corp.local and VC01 are one vCenter")
	}
}
