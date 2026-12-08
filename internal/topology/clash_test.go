package topology

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// The same PowerFlex volume name, and the same bare volume id, on two
// systems: the LUN filter, search and OpenShift links keep them apart.
func TestPowerFlexNameClash(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const sysA, sysB = "7b2f7c3a00000003", "7b2f7c3a00000004"
	const vol = "4a1b000000000001" // the same id on both systems
	euiA, euiB := "eui."+sysA+vol, "eui."+sysB+vol
	for _, e := range ex {
		if h, ok := e.ESX["esx-a1"]; ok {
			h.LUNs = append(h.LUNs, euiA, euiB)
			e.ESX["esx-a1"] = h
		}
	}
	pf := []*powerflex.Inventory{
		{Name: "pf-3", System: "pflex-03", SystemID: sysA, Volumes: []powerflex.Volume{{ID: vol, Name: "app-shared-01", SizeInKb: 1 << 20}}},
		{Name: "pf-4", System: "pflex-04", SystemID: sysB, Volumes: []powerflex.Volume{{ID: vol, Name: "app-shared-01", SizeInKb: 2 << 20}}},
	}
	pvs := &ocp.Inventory{Cluster: "ocp-1", Collected: time.Now(), PVs: []ocp.PV{
		{Name: "pv-qualified", PFSystem: sysB, PFVolume: vol, Phase: "Bound"},
		{Name: "pv-bare", PFVolume: vol, Phase: "Bound"}, // which system? not known: no link
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerFlex: pf, OpenShift: []*ocp.Inventory{pvs}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	for _, c := range []struct {
		filter, want string
		n            int
	}{
		{"pflex-03/app-shared-01", euiA, 1},
		{"pflex-04/app-shared-01", euiB, 1},
		{"app-shared-01", "", 0},
		{"pflex-05/app-shared-01", "", 0},
	} {
		rows, n, err := s.ListLUNs(ctx, LUNFilter{PFVolume: c.filter}, Page{Limit: 10})
		if err != nil || n != c.n || n == 1 && rows[0].NAA != c.want {
			t.Errorf("%s: %d rows %+v %v, want %s", c.filter, n, rows, err, c.want)
		}
	}

	hits, err := s.Search(ctx, euiA, 5)
	if err != nil || len(hits) != 1 || hits[0].System != "PowerFlex pflex-03" {
		t.Errorf("search %+v %v", hits, err)
	}

	rows, _, err := s.ListPVs(ctx, PVFilter{}, Page{Limit: 10, Sort: "name"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.PV] = r.PFSystem
	}
	if got["pv-qualified"] != "pflex-04" || got["pv-bare"] != "" {
		t.Errorf("PV links %v: the qualified one on pflex-04, the bare id on none", got)
	}
}
