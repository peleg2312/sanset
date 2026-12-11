package demo

import (
	"strings"
	"testing"
)

// Every combined case finds a VM of its own at site scale, with its truth set.
func TestComboCases(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the full estate")
	}
	e := Build(Full)
	n := 0
	for _, sc := range e.Scenarios {
		if !sc.Combo || !strings.HasPrefix(sc.Key, "combo-") {
			continue
		}
		n++
		if sc.Cause == "" || len(sc.Also)+len(sc.SideEffects)+len(sc.Decoys) == 0 {
			t.Errorf("%s: cause %q, no also, side effects or decoys", sc.VM, sc.Cause)
		}
		t.Logf("%s: cause %s also %v side %v decoys %v", sc.VM, sc.Cause, sc.Also, sc.SideEffects, sc.Decoys)
	}
	if n < 12 {
		t.Errorf("%d combined cases, want 12", n)
	}
}

// The off-path decoy has a busy front-end port on its array that its own paths do not reach.
func TestComboDecoyPort(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the full estate")
	}
	e := Build(Full)
	vc, vm := e.ScenarioVM("combo-decoy-offpath")
	for _, v := range e.VMs {
		if v.VC != vc || v.Name != vm {
			continue
		}
		for _, f := range e.FE {
			if f.Array == v.Array && f.Hot > 0 {
				return
			}
		}
		t.Fatalf("no busy front-end port on %s", v.Array)
	}
	t.Fatal("no combo-decoy-offpath VM")
}
