package topology

import (
	"testing"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// TestSamePFSystemTwoSources: one PowerFlex system (same system id) read
// through two gateways is one system: the second source only adds volumes
// and SDCs the first lacks, nothing is counted twice and no name@site split.
func TestSamePFSystemTwoSources(t *testing.T) {
	a := &powerflex.Inventory{Name: "a", SystemID: "7B2F7C3A00000001", System: "pf1",
		Volumes: []powerflex.Volume{{ID: "v1"}}, SDCs: []powerflex.SDC{{ID: "s1"}}}
	b := &powerflex.Inventory{Name: "b", SystemID: "7b2f7c3a00000001", System: "pf1",
		Volumes: []powerflex.Volume{{ID: "v1"}, {ID: "v2"}}, SDCs: []powerflex.SDC{{ID: "s1"}, {ID: "s2"}}}
	c := &powerflex.Inventory{Name: "c", SystemID: "7b2f7c3a00000002", System: "pf2", Volumes: []powerflex.Volume{{ID: "v1"}}}
	out, shared := qualifyPFSystems(Inputs{PowerFlex: []*powerflex.Inventory{b, a, c}})
	if len(out.PowerFlex) != 2 || len(shared) != 0 {
		t.Fatalf("%d systems, shared %v", len(out.PowerFlex), shared)
	}
	m := out.PowerFlex[0]
	if m.Name != "a" || m.System != "pf1" || len(m.Volumes) != 2 || len(m.SDCs) != 2 {
		t.Errorf("merged %+v", m)
	}
	if len(a.Volumes) != 1 {
		t.Error("input changed")
	}
}
