package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

func TestPowerFlexJoinAndDeleteCheck(t *testing.T) {
	for _, esx := range []string{"Esx", "ESXi"} {
		t.Run(esx, func(t *testing.T) { powerFlexJoinAndDeleteCheck(t, esx) })
	}
}

func powerFlexJoinAndDeleteCheck(t *testing.T, esx string) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	// esx-a1 sees two PowerFlex devices: one mapped only to ESXi SDCs, one also to a Linux SDC.
	const shared, esxOnly = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006", "eui.4a1b3c2d000000057b2f7c3a3fa1e00f"
	for _, e := range ex {
		if h, ok := e.ESX["esx-a1"]; ok {
			h.LUNs = append(h.LUNs, shared, esxOnly)
			e.ESX["esx-a1"] = h
		}
	}
	pf := &powerflex.Inventory{Name: "pflex-dc1", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-dc1",
		Pools: []powerflex.Pool{{ID: "p1", Name: "SP-SSD-1"}},
		SDCs:  []powerflex.SDC{{ID: "s1", Name: "esx-a1", OS: esx}, {ID: "s9", Name: "oradb01", OS: "Linux"}},
		Volumes: []powerflex.Volume{
			{ID: "4a1b3c2d00000005", Name: "vmfs-pflex-01", PoolID: "p1", SizeInKb: 1024, SDCs: []string{"s1"}},
			{ID: "4a1b3c2d00000006", Name: "oracle-data", PoolID: "p1", SDCs: []string{"s1", "s9"}},
			{ID: "4a1b3c2d00000007", Name: "orphan", PoolID: "p1"},
		}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}})
	if err != nil {
		t.Fatal(err)
	}
	if st.PFVolumes != 3 || st.PFMatched != 2 { // both id orders match
		t.Errorf("stats %+v", st)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	d, err := s.LUN(ctx, shared)
	if err != nil {
		t.Fatal(err)
	}
	if d.PowerFlex == nil || d.PowerFlex.Name != "oracle-data" || d.PowerFlex.Pool != "SP-SSD-1" || len(d.PowerFlex.SDCs) != 2 {
		t.Fatalf("powerflex %+v", d.PowerFlex)
	}
	if d.Delete.Verdict != "in_use" {
		t.Errorf("volume mapped to a Linux SDC: verdict %s (%s)", d.Delete.Verdict, d.Delete.Reason)
	}
	d, _ = s.LUN(ctx, esxOnly)
	if d.Delete.Verdict != "unmask_first" || d.PowerFlex.Name != "vmfs-pflex-01" {
		t.Errorf("ESXi-only volume: %s %s", d.Delete.Verdict, d.Delete.Reason)
	}
	issues, _ := s.IssueCounts(ctx)
	if issues["powerflex_volume_unmapped"] != 1 {
		t.Errorf("issues %v", issues)
	}

	rc, err := s.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ReclaimItem{}
	for _, it := range rc.Items {
		got[it.Kind+":"+it.Name] = it
	}
	if it, ok := got["powerflex:orphan"]; !ok || it.Safe || it.Where != "pflex-dc1" {
		t.Errorf("orphan volume: %+v (no OpenShift data, so never safe)", it)
	}
	if it, ok := got["lun:"+esxOnly]; !ok || it.SizeBytes != 1024*1024 || it.Safe {
		t.Errorf("ESXi-only unused volume: %+v", it)
	}
	if _, ok := got["lun:"+shared]; ok {
		t.Error("a volume mapped to a Linux SDC is in use, not a candidate")
	}
	if rc.Totals["powerflex"].Count != 1 || rc.FabricRead {
		t.Errorf("totals %+v fabric %v", rc.Totals, rc.FabricRead)
	}
	if again, _ := s.Reclaim(ctx); again != rc {
		t.Error("reclaim not cached per snapshot")
	}
}
