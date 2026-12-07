package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// The idle-volume list asks who uses a storage group or volume.
func TestIdleObjectsAndUse(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001", Volumes: []unisphere.Volume{
		{ID: "00032", NAA: "naa.60000970000120000001533030303032", SizeBytes: 512 << 30, SGs: []string{"SG_DB01", "SG_PARENT"}},
		{ID: "00033", NAA: "naa.60000970000120000001533030303033", SizeBytes: 1 << 30, SGs: []string{"SG_PARENT"}},
		{ID: "000FF", NAA: "naa.6000097000012000000153303030ffff", SizeBytes: 1 << 30, SGs: []string{"SG_LONE"}}, // seen by no host
	}}}}
	pf := &powerflex.Inventory{Name: "pflex-dc1", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-dc1",
		Pools: []powerflex.Pool{{ID: "p1", Name: "SP-SSD-1"}},
		SDCs:  []powerflex.SDC{{ID: "s9", Name: "oradb01", OS: "Linux"}},
		Volumes: []powerflex.Volume{
			{ID: "4a1b3c2d00000006", Name: "oracle-data", PoolID: "p1", SizeInKb: 1 << 20, SDCs: []string{"s9"}},
		}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}, PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	gs, err := s.PmaxGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p := gs["000120000001/SG_PARENT"]
	if p == nil || len(p.Vols) != 2 || p.Bytes != 513<<30 || p.NAA != "" {
		t.Fatalf("parent group %+v", p)
	}
	if l := gs["000120000001/SG_LONE"]; l == nil || l.DevID != "000FF" || l.NAA != "naa.6000097000012000000153303030ffff" {
		t.Fatalf("one-device group %+v", l)
	}
	u, err := s.UseOf(ctx, UseRefs{PmaxVols: gs["000120000001/SG_DB01"].Vols})
	if err != nil {
		t.Fatal(err)
	}
	if u.Hosts == 0 || u.VMs == 0 || len(u.VMNames) == 0 { // db01's RDM
		t.Errorf("SG_DB01 use %+v", u)
	}
	u, err = s.UseOf(ctx, UseRefs{PmaxVols: gs["000120000001/SG_LONE"].Vols})
	if err != nil || u.Hosts != 0 || u.VMs != 0 || u.PVCount != 0 {
		t.Errorf("SG_LONE use %+v %v", u, err)
	}

	vs, err := s.PflexVols(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v := vs["pflex-dc1/oracle-data"]
	if v == nil || v.Bytes != 1<<30 || v.Pool != "SP-SSD-1" {
		t.Fatalf("pflex volume %+v", v)
	}
	if u, err = s.UseOf(ctx, UseRefs{PflexVols: []int64{v.ID}}); err != nil || u.OtherSDCs != 1 {
		t.Errorf("pflex use %+v %v", u, err)
	}
	// Nothing asked: nothing used.
	if u, err = s.UseOf(ctx, UseRefs{}); err != nil || u.Hosts != 0 {
		t.Errorf("empty use %+v %v", u, err)
	}
}
