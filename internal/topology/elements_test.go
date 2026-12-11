package topology

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestElementIndex(t *testing.T) {
	s := impactEstate(t)
	e, err := s.ElementIndex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	el := e.OfVM("", "vm-pm")
	for _, want := range []string{"vm:vc-x/vm-pm", "host:vc-x/esx1", "cluster:vc-x/CL1", "port:mds-a2/fc1/1", "switch:mds-b2", "fabric:A",
		"array:000120000001", "ds:vc-x/ds-pm"} {
		if !slices.Contains(el, want) {
			t.Errorf("vm-pm lacks %s: %v", want, el)
		}
	}
	if !slices.ContainsFunc(el, func(x string) bool { return strings.HasPrefix(x, "sg:000120000001/") }) {
		t.Errorf("vm-pm has no storage group: %v", el)
	}
	if e.OfVM("vc-x", "nope") != nil || e.VMKey("", "vm-pf") != "vc-x/vm-pf" || e.HostKey("esx2") != "vc-x/esx2" {
		t.Error("lookups")
	}
	vms, hosts, _ := e.Blast([]string{"host:vc-x/esx1"})
	if len(vms) != 2 || len(hosts) != 1 {
		t.Errorf("blast of esx1: %v %v", vms, hosts)
	}
	vms, _, _ = e.Blast([]string{"array:000120000001"})
	if len(vms) != 1 || vms[0].Name != "vm-pm" {
		t.Errorf("blast of the array: %v", vms)
	}
	p := e.Path("host:vc-x/esx1")
	if !slices.Contains(p, "cluster:vc-x/CL1") || slices.Contains(p, "ds:vc-x/ds-pm") {
		t.Errorf("path of esx1: %v", p)
	}
}

// An array-side switch port (FLOGI of an FE port) carries the hosts zoned to
// that target, and of them the VMs on that array (review F3).
func TestElementIndexTargetPorts(t *testing.T) {
	s := impactEstate(t)
	e, err := s.ElementIndex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const fa = "port:mds-a1/fc9/1"
	if got := e.Target(fa); got != "PowerMax 000120000001 FA-1D:4" {
		t.Errorf("target on %s: %q", fa, got)
	}
	if e.Target("port:mds-a2/fc1/1") != "" {
		t.Error("a host port is no target")
	}
	vms, hosts, _ := e.Blast([]string{fa})
	if len(vms) != 1 || vms[0].Name != "vm-pm" || len(hosts) != 1 || hosts[0] != "vc-x/esx1" {
		t.Errorf("blast of %s: %v %v (vm-na on the same host uses NetApp, not this array)", fa, vms, hosts)
	}
	if !slices.Contains(e.OfVM("", "vm-pm"), fa) || slices.Contains(e.OfVM("", "vm-na"), fa) {
		t.Errorf("vm elements: %v / %v", e.OfVM("", "vm-pm"), e.OfVM("", "vm-na"))
	}
	if up := e.Up(fa); !slices.Contains(up, "switch:mds-a1") || !slices.Contains(up, "fabric:A") {
		t.Errorf("up of %s: %v", fa, up)
	}
}
