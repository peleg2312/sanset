package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

func TestOpenShiftJoinAndDeleteCheck(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const pfDev = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006"
	for _, e := range ex {
		if h, ok := e.ESX["esx-a1"]; ok {
			h.LUNs = append(h.LUNs, pfDev)
			e.ESX["esx-a1"] = h
		}
	}
	orphan := pfx + "ff" // unused LUN in the fixture: esx-a1 sees it, nothing uses it
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pf",
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "v6", SDCs: []string{"s1"}}},
		SDCs:    []powerflex.SDC{{ID: "s1", Name: "esx-a1", OS: "Esx"}}}
	cl := &ocp.Inventory{Cluster: "ocp-prod", PVs: []ocp.PV{
		{Name: "pv-a", Claim: "billing/db-data", Phase: "Bound", NAA: orphan, Pods: []string{"billing/db-0"}},
		{Name: "pv-b", Claim: "web/cache", Phase: "Bound", PFVolume: "4a1b3c2d00000006"}, // old handle: volume id only
		{Name: "pv-c", Phase: "Released", NAA: "naa.60000970000120000001533030309999"},   // device no ESXi host sees
		{Name: "pv-nfs", Claim: "web/shared", Phase: "Bound"},
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}, OpenShift: []*ocp.Inventory{cl}})
	if err != nil {
		t.Fatal(err)
	}
	if st.PVs != 4 || st.PVsMatched != 3 {
		t.Errorf("stats %+v", st)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	d, err := s.LUN(ctx, orphan)
	if err != nil {
		t.Fatal(err)
	}
	if !d.OpenShift || len(d.PVCs) != 1 || d.PVCs[0].Claim != "billing/db-data" || len(d.PVCs[0].Pods) != 1 {
		t.Fatalf("pvcs %+v", d.PVCs)
	}
	if d.Delete.Verdict != "in_use" {
		t.Errorf("LUN under a PVC: %s %s", d.Delete.Verdict, d.Delete.Reason)
	}
	for _, m := range d.Delete.Missing {
		if m == "OpenShift PVCs" {
			t.Error("OpenShift still listed as not covered")
		}
	}
	if d, _ = s.LUN(ctx, pfDev); len(d.PVCs) != 1 || d.Delete.Verdict != "in_use" {
		t.Errorf("PowerFlex device under a PVC: %+v %s", d.PVCs, d.Delete.Verdict)
	}
	// A device only OpenShift uses still gets a device page, linked to its PV.
	if d, err := s.LUN(ctx, "naa.60000970000120000001533030309999"); err != nil || d.Kind != KindOpenShift || len(d.PVCs) != 1 || d.PVCs[0].PV != "pv-c" {
		t.Errorf("OpenShift-only device: %+v %v", d, err)
	}
	hits, _ := s.Search(ctx, "db-data", 5)
	if len(hits) != 1 || hits[0].Kind != "pvc" || hits[0].Ref != orphan {
		t.Errorf("search %+v", hits)
	}
	issues, _ := s.IssueCounts(ctx)
	if issues["pv_unbound"] != 1 {
		t.Errorf("issues %v", issues)
	}
}
