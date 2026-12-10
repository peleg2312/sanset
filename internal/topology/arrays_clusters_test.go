package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// Cluster names repeat across vCenters: an array seen by CL-PROD in vc-a and
// a CL-PROD in vc-b serves two compute clusters, not one.
func TestArrayInventoryClustersPerVCenter(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ex {
		if h, ok := e.ESX["esx-b1"]; ok {
			h.Cluster = "CL-PROD" // same name as vc-a's cluster
			e.ESX["esx-b1"] = h
		}
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001", Volumes: []unisphere.Volume{
		{ID: "00031", NAA: "naa.60000970000120000001533030303031", SizeBytes: 2 << 40, SGs: []string{"SG_ESX_PROD"}},
	}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	inv, err := s.ArrayInventory(context.Background())
	if err != nil || len(inv) != 1 {
		t.Fatalf("arrays %+v %v", inv, err)
	}
	if a := inv[0]; a.Hosts != 3 || a.Clusters != 2 {
		t.Errorf("hosts %d clusters %d, want 3 hosts in 2 clusters (vc-a/CL-PROD, vc-b/CL-PROD)", a.Hosts, a.Clusters)
	}
}

// NetApp LUNs Harvest gives no serial cannot be matched to ESXi devices: the
// cluster reports them in NoNAA so a page says "hosts not known", not "none".
func TestArrayInventoryNoNAA(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	na := &ontap.Inventory{
		Volumes: []ontap.Volume{{Cluster: "c1", SVM: "s", Name: "v", SizeBytes: 1 << 40}},
		LUNs: []ontap.LUN{
			{Cluster: "c1", SVM: "s", Volume: "v", Name: "a", SizeBytes: 1 << 30},
			{Cluster: "c1", SVM: "s", Volume: "v", Name: "b", SizeBytes: 1 << 30},
			{Cluster: "c2", SVM: "s", Volume: "v", Name: "c", SerialHex: "38304b723030303530303030", SizeBytes: 1 << 30},
		},
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{ONTAP: na}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	inv, err := s.ArrayInventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, a := range inv {
		got[a.Name] = a.NoNAA
	}
	if got["c1"] != 2 || got["c2"] != 0 {
		t.Fatalf("NoNAA by cluster %v, want c1=2 c2=0", got)
	}
}
