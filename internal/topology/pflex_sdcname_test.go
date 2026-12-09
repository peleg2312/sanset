package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// Two SDCs of one system with the same name (an ESXi one and a Linux one):
// both mappings stay, so the Linux user still blocks the delete check.
func TestPowerFlexDuplicateSDCNames(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const dev = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006"
	for _, e := range ex {
		if h, ok := e.ESX["esx-a1"]; ok {
			h.LUNs = append(h.LUNs, dev)
			e.ESX["esx-a1"] = h
		}
	}
	pf := &powerflex.Inventory{Name: "pflex-dc1", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-dc1",
		Pools: []powerflex.Pool{{ID: "p1", Name: "SP-SSD-1"}},
		SDCs:  []powerflex.SDC{{ID: "s1", Name: "host07", OS: "Esx"}, {ID: "s2", Name: "host07", OS: "Linux"}, {ID: "s3", OS: "Linux"}},
		Volumes: []powerflex.Volume{
			{ID: "4a1b3c2d00000006", Name: "data", PoolID: "p1", SDCs: []string{"s1", "s2"}},
		}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := s.LUN(context.Background(), dev)
	if err != nil {
		t.Fatal(err)
	}
	if d.PowerFlex == nil || len(d.PowerFlex.SDCs) != 2 {
		t.Fatalf("powerflex %+v", d.PowerFlex)
	}
	if d.PowerFlex.SDCs[0].SDC != "host07 (s1)" || d.PowerFlex.SDCs[1].SDC != "host07 (s2)" {
		t.Errorf("sdcs %+v", d.PowerFlex.SDCs)
	}
	if d.Delete.Verdict != "in_use" {
		t.Errorf("verdict %s (%s)", d.Delete.Verdict, d.Delete.Reason)
	}
	if n := pfSDCNames(pf.SDCs); n["s3"] != "s3" {
		t.Errorf("unnamed SDC: %q", n["s3"])
	}
}
