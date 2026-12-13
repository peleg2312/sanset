package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// One PowerFlex device named both ways on one host and one VM: kuparashit's
// bare hex (read as naa.<hex>) and a direct vCenter's eui.<hex>, joined by
// MergeDirect. v1.1.2 failed the whole build here (vm_rdms UNIQUE, 1555).
func TestPowerFlexDeviceTwoSpellings(t *testing.T) {
	const eui, bare = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006", "naa.7b2f7c3a3fa1e00f4a1b3c2d00000006"
	ex := []*kuparashit.Export{{VC: "vc-x",
		ESX: map[string]kuparashit.Host{"esx1": {LUNs: []string{bare, eui}, PWWNs: []string{"20:00:00:25:b5:00:00:01"}, Cluster: "CL1"}},
		DS:  map[string]kuparashit.Datastore{"ds-pf": {NAA: bare, Extents: []string{bare, eui}}},
		VMs: map[string]kuparashit.VM{"vm-pf": {Hostname: "esx1", Datastore: "ds-pf", NAAs: []string{bare, eui}}}}}
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-01",
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "v6", SDCs: []string{"s1"}}},
		SDCs:    []powerflex.SDC{{ID: "s1", Name: "esx1", OS: "Esx"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM vm_rdms`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("vm_rdms rows %d (%v), want 1", n, err)
	}
}
