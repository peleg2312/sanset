package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// A PowerFlex snapshot seen by ESXi is not a LUN: the array row, the array
// page, the LUN list, its facets and the estate summary all count 1 LUN and
// say "1 snapshot" apart.
func TestPowerFlexSnapshotsAreNotLUNs(t *testing.T) {
	const vol, snap = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006", "eui.7b2f7c3a3fa1e00f4a1b3c2d00000007"
	ex := []*kuparashit.Export{{VC: "vc-x",
		ESX: map[string]kuparashit.Host{"esx1": {LUNs: []string{vol, snap}, Cluster: "CL1"}},
		DS:  map[string]kuparashit.Datastore{"ds-pf": {NAA: vol}},
		VMs: map[string]kuparashit.VM{"vm-pf": {Hostname: "esx1", Datastore: "ds-pf"}}}}
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-01",
		Pools: []powerflex.Pool{{ID: "p1", Name: "SP1"}},
		Volumes: []powerflex.Volume{
			{ID: "4a1b3c2d00000006", Name: "v6", PoolID: "p1", SizeInKb: 1 << 20, SDCs: []string{"s1"}},
			{ID: "4a1b3c2d00000007", Name: "v6-snap", PoolID: "p1", SizeInKb: 1 << 20, Ancestor: "4a1b3c2d00000006", SDCs: []string{"s1"}},
		},
		SDCs: []powerflex.SDC{{ID: "s1", Name: "esx1", OS: "Esx"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	ctx := context.Background()
	if _, err := Build(ctx, path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	inv, err := s.ArrayInventory(ctx)
	if err != nil || len(inv) != 1 {
		t.Fatalf("arrays %+v %v", inv, err)
	}
	if a := inv[0]; a.Volumes != 1 || a.LUNs != 1 || a.Snapshots != 1 || a.Bytes != 1<<30 {
		t.Errorf("array: volumes %d LUNs %d snapshots %d bytes %d, want 1, 1, 1, 1 GiB", a.Volumes, a.LUNs, a.Snapshots, a.Bytes)
	}
	pg, err := s.ArrayPage(ctx, inv[0])
	if err != nil || len(pg.Units) != 1 || len(pg.Hosts) != 1 || pg.Hosts[0].LUNs != 1 {
		t.Errorf("array page: units %d hosts %+v %v, want 1 volume and 1 LUN per host", len(pg.Units), pg.Hosts, err)
	}
	sm, err := s.Summary(ctx)
	if err != nil || sm.LUNs != 1 || sm.Snapshots != 1 {
		t.Errorf("summary: LUNs %d snapshots %d %v, want 1 and 1", sm.LUNs, sm.Snapshots, err)
	}
	total := 0
	for _, n := range sm.LUNsByKind {
		total += n
	}
	if total != 1 {
		t.Errorf("LUNs by kind add up to %d, want 1: %v", total, sm.LUNsByKind)
	}
	for _, f := range []LUNFilter{{}, {Array: "pflex-01"}, {Q: "pf"}} {
		if _, n, err := s.ListLUNs(ctx, f, Page{Limit: 50}); err != nil || n > 1 {
			t.Errorf("LUN list %+v: total %d %v, want at most the one LUN", f, n, err)
		}
	}
	if _, n, err := s.ListLUNs(ctx, LUNFilter{Array: "pflex-01"}, Page{Limit: 50}); err != nil || n != 1 {
		t.Errorf("LUN list of the system: total %d %v, want 1", n, err)
	}
	if keys, err := s.LUNKeys(ctx, LUNFilter{}); err != nil || len(keys) != 1 {
		t.Errorf("LUN keys %d %v, want 1", len(keys), err)
	}
	ft, err := s.FacetTable(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range ft.Filter(FacetFilter{}).Arrays {
		if a.Name == "pflex-01" && a.LUNs != 1 {
			t.Errorf("facet LUNs of pflex-01 %d, want 1", a.LUNs)
		}
	}
}
