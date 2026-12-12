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

func findingsOf(t *testing.T, s *Snapshot, id string) []Finding {
	t.Helper()
	fs, err := s.Findings(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestDellChecksPowerFlex(t *testing.T) {
	two := 2
	s := pfImpactEstate(t, func(pf *powerflex.Inventory) {
		pf.MDM = &powerflex.MDMCluster{State: "ClusteredDegraded", Mode: "ThreeNodes", GoodNodes: &two, Versions: []string{"R4_6.0.0"}}
		pf.SDCs[0].Version = "R3_6.700.103"
		pf.SDSs[1].Maintenance = "InMaintenance"
		pf.Devices[0].ErrorState = "MediumError"
	})
	for id, want := range map[string]string{
		"pflex_spare_below_sds":  "below the largest SDS",
		"pflex_pd_no_fault_sets": "4 SDSs",
		"pflex_mixed_versions":   "R3_6",
	} {
		fs := findingsOf(t, s, id)
		if len(fs) != 1 || !strings.Contains(fs[0].Detail, want) || !strings.Contains(strings.Join(fs[0].Refs, " "), "pflex:pflex-01") {
			t.Errorf("%s: %+v", id, fs)
		}
	}
	st, err := s.DellState(context.Background(), "pflex-01")
	if err != nil || !st.Read || len(st.MDM) != 1 || st.MDM[0].State != "ClusteredDegraded" || st.MDM[0].GoodNodes == nil || *st.MDM[0].GoodNodes != 2 {
		t.Fatalf("mdm: %+v %v", st, err)
	}
	maint := 0
	for _, x := range st.SDS {
		if powerflex.SDSInMaintenance(x.Maintenance) {
			maint++
		}
	}
	if maint != 1 || len(st.Disks) != 1 || st.Disks[0].ErrorState != "MediumError" || st.Disks[0].SDS != "sds-1" {
		t.Errorf("sds/disks: %+v", st)
	}
	// With fault sets and a bigger spare: neither finding.
	s = pfImpactEstate(t, func(pf *powerflex.Inventory) {
		pf.Pools[0].SparePct = 60
		for i := range pf.SDSs {
			pf.SDSs[i].FaultSet = "fs" + string(rune('1'+i%3))
		}
	})
	for _, id := range []string{"pflex_spare_below_sds", "pflex_pd_no_fault_sets", "pflex_mixed_versions"} {
		if fs := findingsOf(t, s, id); len(fs) != 0 {
			t.Errorf("%s: %+v", id, fs)
		}
	}
}

func TestDellChecksPowerMax(t *testing.T) {
	const arr = "000197900123"
	ex := []*kuparashit.Export{{VC: "vc-x", ESX: map[string]kuparashit.Host{
		"esx1": {Cluster: "CL1", PWWNs: []string{"10:00:00:00:00:00:00:01", "10:00:00:00:00:00:00:02"}},
		"esx2": {Cluster: "CL2", PWWNs: []string{"10:00:00:00:00:00:00:03", "10:00:00:00:00:00:00:04"}},
	}}}
	inv := &unisphere.Inventory{Source: "u1", Arrays: []unisphere.ArrayInventory{{Array: arr,
		Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: "50:00:09:73:00:00:00:01"}, {ID: "FA-1D:5", WWPN: "50:00:09:73:00:00:00:02"}, {ID: "FA-2D:4", WWPN: "50:00:09:73:00:00:00:03"}},
		Masking: &unisphere.Masking{
			Views:      []unisphere.MaskingView{{ID: "mv1", SG: "SG_A", PG: "PG_ONE", IG: "IG_MIX"}, {ID: "mv2", SG: "SG_A", PG: "PG_TWO", IG: "IG_E2"}},
			PortGroups: []unisphere.PortGroup{{ID: "PG_ONE", Ports: []string{"FA-1D:4", "FA-1D:5"}}, {ID: "PG_TWO", Ports: []string{"FA-1D:4", "FA-2D:4"}}},
			Initiators: []unisphere.InitiatorGroup{
				{ID: "IG_MIX", WWPNs: []string{"10:00:00:00:00:00:00:01", "10:00:00:00:00:00:00:03"}}, // esx1 and esx2: two clusters; each host split
				{ID: "IG_E2", WWPNs: []string{"10:00:00:00:00:00:00:04"}},
			}},
		RDF: []unisphere.SGRDFMode{{SG: "SG_A", Group: 10, Mode: "Synchronous"}, {SG: "SG_A", Group: 20, Mode: "Asynchronous"}, {SG: "SG_B", Group: 10, Mode: "Synchronous"}},
	}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{inv}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for id, want := range map[string][]string{
		"pmax_pg_one_director": {arr + " PG_ONE"},
		"pmax_ig_clusters":     {arr + " IG_MIX"},
		"pmax_host_split_igs":  {"vc-x/esx2 " + arr},
		"pmax_sg_several_pgs":  {arr + " SG_A"},
		"pmax_sg_mixed_srdf":   {arr + " SG_A"},
	} {
		fs := findingsOf(t, s, id)
		var got []string
		for _, f := range fs {
			got = append(got, f.Object)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: %v, want %v", id, got, want)
		}
	}
}

// An SDS in maintenance counts as already down in the impact of another one;
// a degraded MDM cluster makes it check first.
func TestDellImpactPowerFlex(t *testing.T) {
	ctx := context.Background()
	s := pfImpactEstate(t, func(pf *powerflex.Inventory) {
		pf.SDSs[1].Maintenance = "InMaintenance"
	})
	im, err := s.ImpactMany(ctx, []Element{{"sds", "pflex-01/sds-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if pf := im.PowerFlex; pf == nil || pf.Verdict != PFLoseAccess || !strings.Contains(strings.Join(pf.Reasons, " "), "sds-2 (in maintenance)") {
		t.Fatalf("maintenance: %+v", im.PowerFlex)
	}
	s = pfImpactEstate(t, func(pf *powerflex.Inventory) {
		pf.MDM = &powerflex.MDMCluster{State: "ClusteredDegraded"}
	})
	im, err = s.ImpactMany(ctx, []Element{{"sds", "pflex-01/sds-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if pf := im.PowerFlex; pf == nil || pf.Verdict != PFCheckFirst || !strings.Contains(strings.Join(pf.Reasons, " "), "MDM cluster is ClusteredDegraded") {
		t.Fatalf("mdm: %+v", im.PowerFlex)
	}
	// Not read: no change.
	s = pfImpactEstate(t, nil)
	if im, err = s.ImpactMany(ctx, []Element{{"sds", "pflex-01/sds-1"}}); err != nil || im.PowerFlex.Verdict != PFSurvivable {
		t.Fatalf("plain: %+v %v", im.PowerFlex, err)
	}
}
