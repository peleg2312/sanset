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
