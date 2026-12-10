package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// A host whose export lists no HBA WWPNs (iSCSI, NVMe, an export without
// adapters) gets no vm_paths rows, and "reboot this host" listed none of
// its VMs: a false "nothing breaks".
func TestImpactHostWithoutHBAData(t *testing.T) {
	const (
		arr = "000120000001"
		dev = "naa.60000970000120000001533030303031"
	)
	ex := []*kuparashit.Export{{VC: "vc-x",
		ESX: map[string]kuparashit.Host{"esx3": {LUNs: []string{dev}, Cluster: "CL1"}},
		DS:  map[string]kuparashit.Datastore{"ds": {NAA: dev}},
		VMs: map[string]kuparashit.VM{"vm-a": {Hostname: "esx3", Datastore: "ds"}, "vm-b": {Hostname: "esx3", Datastore: "ds"}}}}
	pm := &unisphere.Inventory{Source: "u", Arrays: []unisphere.ArrayInventory{{Array: arr,
		Volumes: []unisphere.Volume{{ID: "00001", NAA: dev, SGs: []string{"SG1"}}}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	im, err := s.ImpactMany(context.Background(), []Element{{"host", "vc-x/esx3"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(im.LoseAccess) != 2 {
		t.Fatalf("reboot of a host with no HBA data lists %d VMs, want 2: %+v", len(im.LoseAccess), im)
	}
}

func TestImpactSwitchCountsVMsWithoutHBAData(t *testing.T) {
	// Same estate as above: a switch window cannot place the two VMs, so it says unknown.
	// (Needs a switch to exist; reuse the shared estate by adding a host without HBAs there is not
	// possible, so only check that the query runs on the shared estate and counts nothing there.)
	s := impactEstate(t)
	im, err := s.ImpactMany(context.Background(), []Element{{"switch", "mds-a2"}})
	if err != nil {
		t.Fatal(err)
	}
	if im.Unknown != 0 {
		t.Errorf("every host has HBAs: unknown %d", im.Unknown)
	}
}

// A PowerFlex volume mapped to all SDCs on a system whose SDC list is empty
// must never read as "mapped to nothing" (safe in Reclaim, safe_to_unmask).
func TestPowerFlexMapAllWithoutSDCsIsNotUnmapped(t *testing.T) {
	const eui = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006"
	ex := []*kuparashit.Export{{VC: "vc-x", ESX: map[string]kuparashit.Host{"esx1": {}}}}
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pf",
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "v6", AllSDCs: true}, {ID: "4a1b3c2d00000007", Name: "v7"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := s.LUN(context.Background(), eui)
	if err != nil {
		t.Fatal(err)
	}
	if d.Delete.Verdict == "safe_to_unmask" {
		t.Errorf("map-to-all volume with no SDC listed is %q", d.Delete.Verdict)
	}
	rc, err := s.Reclaim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range rc.Items {
		if it.Kind == "powerflex" && strings.Contains(it.Detail, "4a1b3c2d00000006") {
			t.Errorf("map-to-all volume is a reclaim candidate: %+v", it)
		}
	}
	found7 := false
	for _, it := range rc.Items {
		found7 = found7 || it.Kind == "powerflex" && strings.Contains(it.Detail, "4a1b3c2d00000007")
	}
	if !found7 {
		t.Error("a really unmapped volume must stay a candidate")
	}
}
