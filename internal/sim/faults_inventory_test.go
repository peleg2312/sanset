package sim

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/topology"
)

// topology-broken-inventory: the unreadable files are left out; the good
// inventory beside them still builds.
func TestFaultTopologyBrokenInventory(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	dir := t.TempDir()
	r, err := pfCycle(t, New(Small, 1), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Inventory.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := WriteBrokenInventory(dir); err != nil {
		t.Fatal(err)
	}
	for name := range BrokenInventoryFiles {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("mode did not write %s", name)
		}
	}
	in, err := topology.LoadInputs(dir)
	if err != nil {
		t.Fatalf("broken files failed the inputs: %v", err)
	}
	if len(in.PowerFlex) != 1 || len(in.PowerMax)+len(in.OpenShift)+len(in.UCS) != 0 {
		t.Fatalf("inputs: pflex %d pmax %d ocp %d ucs %d", len(in.PowerFlex), len(in.PowerMax), len(in.OpenShift), len(in.UCS))
	}
	if _, err := topology.Build(t.Context(), filepath.Join(dir, "topology.db"), nil, in); err != nil {
		t.Fatal(err)
	}
}

// pflex-dup-volume: the fake lists one volume twice; the topology still
// builds with each volume once.
func TestFaultPFDupVolume(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	plain, err := pfCycle(t, New(Small, 1), 0)
	if err != nil {
		t.Fatal(err)
	}
	e := New(Small, 1)
	e.SetFaults(FaultPFDupVolume)
	r, err := pfCycle(t, e, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Inventory.Volumes) != len(plain.Inventory.Volumes)+1 {
		t.Fatalf("mode did not change the answer: %d volumes, %d without", len(r.Inventory.Volumes), len(plain.Inventory.Volumes))
	}
	st, err := topology.Build(t.Context(), filepath.Join(t.TempDir(), "topology.db"), nil,
		topology.Inputs{PowerFlex: []*powerflex.Inventory{r.Inventory}})
	if err != nil {
		t.Fatalf("one duplicate volume failed the build: %v", err)
	}
	if st.LUNs != len(plain.Inventory.Volumes) {
		t.Errorf("LUNs %d, want %d", st.LUNs, len(plain.Inventory.Volumes))
	}
}
