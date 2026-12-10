package sim

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/aria"
)

// TestClashes: about 1% of the VMs share a name with a VM in another
// vCenter, one slow and one healthy, and the estate stays deterministic.
func TestClashes(t *testing.T) {
	e := New(Small, 1)
	slow, healthy := 0, 0
	for _, s := range e.Clash {
		if s {
			slow++
		} else {
			healthy++
		}
	}
	if slow != Small.VMs/100 || healthy != slow {
		t.Fatalf("%d slow and %d healthy clash VMs, want %d each", slow, healthy, Small.VMs/100)
	}
	seen := map[string]bool{}
	for _, v := range e.VMs {
		k := v.VC + "/" + v.Name
		if seen[k] {
			t.Fatalf("%s twice in one vCenter", k)
		}
		seen[k] = true
	}
	again := New(Small, 1)
	for i, v := range e.VMs {
		if w := again.VMs[i]; w.VC != v.VC || w.Name != v.Name {
			t.Fatalf("VM %d: %s/%s, then %s/%s", i, v.VC, v.Name, w.VC, w.Name)
		}
	}
}

// TestAriaVCenters runs the real Aria collector against the fake: every VM
// sample carries its kuparashit vCenter (VCURL https://vcNN.corp.local/sdk ->
// vcNN), and the two VMs of a clash keep their own numbers.
func TestAriaVCenters(t *testing.T) {
	e := New(Small, 1)
	srv := httptest.NewServer(e.Aria(0))
	defer srv.Close()
	t.Setenv("SIM_PW", "x")
	src := config.Source{Name: "aria-sim", Type: config.TypeAria, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
	src.Interval.Duration = 5 * time.Minute
	src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	src.Aria = config.AriaOptions{BatchSize: 200, PageSize: 150, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys}
	c, err := aria.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := aria.NewCollector(c)
	col.VCNames = func() []string { return []string{"vc01", "vc02"} }
	res, err := col.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lat := map[string]float64{}
	for _, s := range res.Samples {
		l := map[string]string{}
		for _, x := range s.Labels {
			l[x.Name] = x.Value
		}
		if l["vc"] == "" {
			t.Fatalf("sample without vc: %v", s.Labels)
		}
		if s.Name == "sanset_vm_write_latency_ms" {
			lat[l["vc"]+"/"+l["vm"]] = s.Value
		}
	}
	if len(lat) != Small.VMs+Small.ExtraVMs() {
		t.Errorf("write latency for %d VMs, want %d", len(lat), Small.VMs+Small.ExtraVMs())
	}
	for k, slow := range e.Clash {
		if v, ok := lat[k]; !ok || slow != (v > 5) {
			t.Errorf("%s: %v ms (have %v), slow side %v", k, v, ok, slow)
		}
	}
}
