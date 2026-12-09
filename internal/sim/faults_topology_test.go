package sim

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// topology-split-vc: two files name one vCenter; the topology still builds
// with every host of it.
func TestFaultTopologySplitVC(t *testing.T) {
	e := New(Small, 1)
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	before, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	hosts := 0
	for _, x := range before {
		hosts += len(x.ESX)
	}
	second, err := SplitExport(dir)
	if err != nil {
		t.Fatal(err)
	}
	after, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before)+1 {
		t.Fatalf("%d exports, want %d", len(after), len(before)+1)
	}
	var a, b *kuparashit.Export
	for _, x := range after {
		if x.File == second {
			b = x
		}
	}
	for _, x := range after {
		if b != nil && x != b && x.VC == b.VC {
			a = x
		}
	}
	if a == nil || b == nil || len(b.ESX) == 0 || len(a.ESX) == 0 {
		t.Fatal("the split files do not name the same vCenter")
	}
	st, err := topology.Build(context.Background(), filepath.Join(t.TempDir(), "topology.db"), after, topology.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	if st.Hosts != hosts || st.VCenters != len(before) {
		t.Fatalf("hosts %d vcenters %d, want %d %d", st.Hosts, st.VCenters, hosts, len(before))
	}
}
