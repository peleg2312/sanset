package api

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

const sgArr = "000120000001"

// sgServer: SG_DB01 holds db01's RDM LUN (…032), SG_ALL the shared
// datastore LUN (…031) and SG_DB01's LUN; esx-a1 is zoned to FA-1D:4.
func sgServer(t *testing.T) (*Server, *topology.Elements) {
	t.Helper()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pm := &unisphere.Inventory{Source: "u1", Arrays: []unisphere.ArrayInventory{{Array: sgArr,
		Volumes: []unisphere.Volume{
			{ID: "00031", NAA: "naa.60000970000120000001533030303031", SizeBytes: 1 << 40, SGs: []string{"SG_ALL"}},
			{ID: "00032", NAA: "naa.60000970000120000001533030303032", SizeBytes: 512 << 30, SGs: []string{"SG_DB01", "SG_ALL"}},
		},
		Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: zFA1}},
	}}}
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A", ZonesRead: true,
		Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, FCID: "0x010100", WWPN: zHBA1}, {Port: "fc1/9", VSAN: 10, FCID: "0x010900", WWPN: zFA1}},
		Zones:  []mds.Zone{{VSAN: 10, Zoneset: "ZS_A", Name: "z", Members: []string{zHBA1, zFA1}}},
	}}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{Fabric: fab, PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	snap, err := snaps.Get()
	if err != nil {
		t.Fatal(err)
	}
	idx, err := snap.ElementIndex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return &Server{Snaps: snaps}, idx
}

// TestVMListGroupFilter: /api/vms?group= and ?director= list the VMs an
// incident on those storage groups or that director counts.
func TestVMListGroupFilter(t *testing.T) {
	s, idx := sgServer(t)
	h := s.Handler()
	cases := []struct {
		q     string
		elems []string
	}{
		{"group=" + sgArr + "/SG_DB01", []string{"sg:" + sgArr + "/SG_DB01"}},
		{"group=" + sgArr + "/SG_ALL", []string{"sg:" + sgArr + "/SG_ALL"}},
		{"group=" + sgArr + "/SG_DB01," + sgArr + "/SG_ALL", []string{"sg:" + sgArr + "/SG_DB01", "sg:" + sgArr + "/SG_ALL"}},
		{"group=" + sgArr + "/NOPE", nil},
		{"director=" + sgArr + "/FA-1D", []string{"director:" + sgArr + "/FA-1D"}},
		{"director=" + sgArr + "/FA-9D", nil},
	}
	for _, c := range cases {
		var resp struct {
			Total int
			Rows  []topology.VMRow
		}
		if code := get(t, h, "/api/vms?limit=100&"+c.q, &resp); code != 200 {
			t.Fatalf("%s: %d", c.q, code)
		}
		want, _, _ := idx.Blast(c.elems)
		var got, wantKeys []string
		for _, r := range resp.Rows {
			got = append(got, r.VC+"/"+r.Name)
		}
		for _, v := range want {
			wantKeys = append(wantKeys, v.VC+"/"+v.Name)
		}
		slices.Sort(got)
		if resp.Total != len(want) || !slices.Equal(got, wantKeys) {
			t.Errorf("%s: got %d %v, want the blast %v", c.q, resp.Total, got, wantKeys)
		}
	}
	var one struct{ Total int }
	get(t, h, "/api/vms?group="+sgArr+"/SG_DB01", &one)
	var all struct{ Total int }
	get(t, h, "/api/vms", &all)
	if one.Total == 0 || one.Total >= all.Total {
		t.Errorf("SG_DB01 should narrow the list: %d of %d", one.Total, all.Total)
	}
	if code := get(t, h, "/api/vms?group=SG_DB01", nil); code != 400 {
		t.Errorf("group without its array: %d, want 400", code)
	}
}

// TestBlastOfSRDF: an RDF group is not in the element index; its blast is
// its slow storage groups, not every VM on the array.
func TestBlastOfSRDF(t *testing.T) {
	_, idx := sgServer(t)
	sg, arr := "sg:"+sgArr+"/SG_DB01", "array:"+sgArr
	e := &Estate{Causes: []Cause{{Kind: "srdf", Key: "srdf:" + sgArr + "/7", Array: sgArr, Group: "7", Members: []string{"SG_DB01"}}}}
	sigs := causeSignals(e, &pathCache{idx: idx, m: map[string][]string{}})
	if len(sigs) != 1 || !slices.Contains(sigs[0].Subjects, sg) {
		t.Fatalf("srdf signal should name its storage groups: %+v", sigs)
	}
	in := &incidents.Incident{Element: sigs[0].Element, Members: sigs}
	got := blastOf(in, idx)
	if slices.Contains(got, arr) || !slices.Contains(got, sg) {
		t.Errorf("srdf blast over %v, want the storage group, not %s", got, arr)
	}
	sgVMs, _, _ := idx.Blast(got)
	allVMs, _, _ := idx.Blast([]string{arr})
	if len(sgVMs) == 0 || len(sgVMs) >= len(allVMs) {
		t.Errorf("srdf blast %d VMs, array %d: want fewer", len(sgVMs), len(allVMs))
	}
	// Without named groups it still counts the array (better than nothing).
	e.Causes[0].Members = nil
	sigs = causeSignals(e, &pathCache{idx: idx, m: map[string][]string{}})
	if got := blastOf(&incidents.Incident{Element: sigs[0].Element, Members: sigs}, idx); !slices.Contains(got, arr) {
		t.Errorf("srdf with no groups: blast over %v, want the array", got)
	}
}
