package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// A NetApp LUN Harvest reports without a serial still shows in the LUN list
// (kind no_naa, keyed by cluster/svm/volume/lun), with its cluster and
// volume, a LUN page naming it, and a remove check that says to check first.
func TestONTAPLUNWithoutSerial(t *testing.T) {
	inv := &ontap.Inventory{
		Volumes: []ontap.Volume{{Cluster: "ntap-01", SVM: "svm_san", Name: "vol_a"}, {Cluster: "ntap-02", SVM: "svm_san", Name: "vol_a"}},
		LUNs: []ontap.LUN{
			{Cluster: "ntap-01", SVM: "svm_san", Volume: "vol_a", Name: "lun_0", SizeBytes: 1 << 30},
			{Cluster: "ntap-02", SVM: "svm_san", Volume: "vol_a", Name: "lun_0"}, // same names, other cluster
		},
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, nil, Inputs{ONTAP: inv})
	if err != nil {
		t.Fatal(err)
	}
	if st.ONTAPNoNAA != 2 {
		t.Errorf("no-serial LUNs %d, want 2", st.ONTAPNoNAA)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	rows, total, err := s.ListLUNs(ctx, LUNFilter{Kind: KindNoNAA}, Page{Limit: 50})
	if err != nil || total != 2 {
		t.Fatalf("list: %d rows, %v", total, err)
	}
	key := ONTAPKey("ntap-01", "svm_san", "vol_a", "lun_0")
	var r LUNRow
	for _, x := range rows {
		if x.NAA == key {
			r = x
		}
	}
	if r.System != "ntap-01" || r.Volume != "svm_san/vol_a/lun_0" {
		t.Fatalf("row %+v", r)
	}
	// The default list (no filter) has them too.
	if _, total, _ := s.ListLUNs(ctx, LUNFilter{}, Page{Limit: 5}); total != 2 {
		t.Errorf("all LUNs %d, want 2", total)
	}
	d, err := s.LUN(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if d.NetApp == nil || d.NetApp.Cluster != "ntap-01" || d.NetApp.LUN != "lun_0" {
		t.Errorf("NetApp %+v", d.NetApp)
	}
	if d.Delete.Verdict != "check_first" {
		t.Errorf("verdict %q, want check_first", d.Delete.Verdict)
	}
	ks, err := s.LUNStatKeys(ctx, []string{key})
	if k := ks[key]; err != nil || k.Platform != "netapp" || k.Cluster != "ntap-01" || k.LUN != "lun_0" {
		t.Errorf("stat key %+v %v", k, err)
	}
}
