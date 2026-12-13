package collector

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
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

// Two vCenters named by IP, or by one label in two domains, are two vCenters:
// vCenter numbers of one must not hide Aria's numbers of the other.
func TestVCCoverDistinctVCenters(t *testing.T) {
	now := time.Now()
	vmS := func(vc string) metrics.Sample {
		return metrics.NewSample("sanset_vm_read_latency_ms", 1, now, metrics.L("vc", vc), metrics.L("vm", "app01"))
	}
	var c vcCover
	c.note([]metrics.Sample{vmS("10.1.1.5")}, now)
	if got := c.filter([]metrics.Sample{vmS("10.2.2.6")}, now); len(got) != 1 {
		t.Error("vCenter 10.2.2.6 lost its Aria numbers to vCenter 10.1.1.5")
	}
	if got := c.filter([]metrics.Sample{vmS("10.1.1.5")}, now); len(got) != 0 {
		t.Error("the covered vCenter's own Aria numbers were kept")
	}
	if equalFoldVC("10.1.1.5", "10.2.2.6") {
		t.Error("two IP-named vCenters read as one")
	}
}

// Two files naming one vCenter in different case are one vCenter in the
// topology, under the first file's spelling; Aria's mapping and the vcenter
// source must get that spelling only.
func TestVCNamesSameCase(t *testing.T) {
	ex := []*kuparashit.Export{
		{VC: "vc-a", File: "/x/b.json", VMs: map[string]kuparashit.VM{"app": {}}},
		{VC: "VC-A", File: "/x/a.json", VMs: map[string]kuparashit.VM{"app": {}}},
	}
	ex = sameCaseVC(ex)
	if n := exportVCs(ex); len(n) != 1 || n[0] != "VC-A" {
		t.Errorf("names %v, want [VC-A]", n)
	}
	if v := exportVMVCs(ex)["app"]; len(v) != 1 || v[0] != "VC-A" {
		t.Errorf("vm vcs %v", v)
	}
}

func TestAriaVCNamesIncludeDirectOnly(t *testing.T) {
	c := &Collector{cfg: &config.Config{}}
	c.vcNames = []string{"vc01.corp.local"}
	c.vcLive.set("a", newVCWith("vc01.corp.local"))
	c.vcLive.set("b", newVCWith("VC07.corp.local"))
	got := c.ariaVCNames()
	if len(got) != 2 || got[1] != "VC07.corp.local" {
		t.Errorf("names %v", got)
	}
}

func newVCWith(vc string) *vcenter.Collector {
	col := &vcenter.Collector{}
	col.SetVC(vc)
	return col
}
