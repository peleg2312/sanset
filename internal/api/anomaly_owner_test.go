package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestOffByOwner(t *testing.T) {
	off := []OffNormal{
		{Kind: "sg", System: "A", ID: "SG_ORA_1", Ratio: 2, NowMs: 4, Seasonal: true},
		{Kind: "sg", System: "A", ID: "SG_ORA_2", Ratio: 5, NowMs: 6},
		{Kind: "pflex", System: "P", ID: "v1", Ratio: 3, NowMs: 3, Seasonal: true},
		{Kind: "ontap", System: "c1", ID: "svm1/vol1", Ratio: 9, NowMs: 12},
		{Kind: "sg", System: "A", ID: "SG_WEB", NoNormal: true, NowMs: 8},
	}
	owners := map[string]string{"A\x00SG_ORA_1": "ORA", "A\x00SG_ORA_2": "ORA", "P\x00v1": "ORA", "A\x00SG_WEB": "WEB"}
	owner := func(o OffNormal) (string, string) {
		if o.Kind == "ontap" {
			return o.System + " / svm1", "svm"
		}
		return owners[o.System+"\x00"+o.ID], "name"
	}
	got, total := offByOwner(off, owner)
	if total != 3 || len(got) != 3 {
		t.Fatalf("%d owners: %+v", total, got)
	}
	for i, tc := range []struct {
		owner         string
		off, seasonal int
		worst         string
	}{
		{"ORA", 3, 2, "SG_ORA_2"},
		{"c1 / svm1", 1, 0, "svm1/vol1"}, // same count as WEB: the higher ratio first
		{"WEB", 1, 0, "SG_WEB"},
	} {
		g := got[i]
		if g.Owner != tc.owner || g.Off != tc.off || g.Seasonal != tc.seasonal || g.Worst.ID != tc.worst {
			t.Errorf("row %d: got %s off %d seasonal %d worst %s, want %+v", i, g.Owner, g.Off, g.Seasonal, g.Worst.ID, tc)
		}
	}
	if got[0].Kinds["sg"] != 2 || got[0].Kinds["pflex"] != 1 {
		t.Errorf("kinds %v", got[0].Kinds)
	}
}

func TestDeviceLatObj(t *testing.T) {
	for _, tc := range []struct {
		name     string
		d        topology.LUNDetail
		kind, id string
		has      []string
	}{
		{"powermax", topology.LUNDetail{PowerMax: &topology.PMVolume{Array: "000197900001", StorageGroups: []string{"SG_A", "SG_P"}}},
			"sg", "SG_A", []string{`storage_group_write_response_time{array="000197900001",id="SG_A"}`}},
		{"powermax no group", topology.LUNDetail{PowerMax: &topology.PMVolume{Array: "000197900001"}}, "", "", nil},
		{"powerflex", topology.LUNDetail{PowerFlex: &topology.PFVolume{System: "pf1", Name: "vol-9"}},
			"pflex", "vol-9", []string{`volume_write_latency_ms{system="pf1",volume="vol-9"}`}},
		{"netapp", topology.LUNDetail{NetApp: &topology.NALUN{Cluster: "c1", SVM: "s1", Volume: "v1", LUN: "l1"}},
			"ontaplun", "s1/v1/l1", []string{`lun_average_write_latency{cluster="c1",svm="s1",volume="v1",lun="l1" or cluster="c1",vserver="s1",volume="v1",lun="l1"}) * 0.001`}},
		{"netapp no lun name", topology.LUNDetail{NetApp: &topology.NALUN{Cluster: "c1", SVM: "s1", Volume: "v1"}},
			"ontap", "s1/v1", []string{`lun_average_write_latency{cluster="c1",svm="s1",volume="v1" or cluster="c1",vserver="s1",volume="v1"}) * 0.001`}},
		{"other", topology.LUNDetail{}, "", "", nil},
	} {
		o, ok := deviceLatObj(&tc.d)
		if ok != (tc.kind != "") || o.Kind != tc.kind || o.ID != tc.id {
			t.Errorf("%s: %+v %v", tc.name, o, ok)
		}
		for _, s := range tc.has {
			if !strings.Contains(o.write, s) {
				t.Errorf("%s: write query %q lacks %q", tc.name, o.write, s)
			}
		}
	}
}

// TestDemoObjLatency: the device page's chart has the normal band in the
// demo, and Insights counts off-normal objects per owner.
func TestDemoObjLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	var ins insightsResp
	if code := get(t, h, "/api/insights", &ins); code != 200 {
		t.Fatalf("insights: %d", code)
	}
	if len(ins.OffNormal) > 0 && (len(ins.ByOwner) == 0 || ins.ByOwner[0].Off == 0) {
		t.Fatalf("no owners for %d off normal", len(ins.OffNormal))
	}

	var luns listResp[topology.LUNRow]
	if code := get(t, h, "/api/luns?sort=-lat&offset=0&limit=60", &luns); code != 200 {
		t.Fatalf("luns: %d", code)
	}
	band, kinds := map[string]int{}, map[string]int{}
	for _, l := range luns.Rows {
		var lat struct {
			Kind   string
			Series map[string][]Series
		}
		if code := get(t, h, "/api/luns/"+l.NAA+"/latency?range=6h", &lat); code != 200 {
			t.Fatalf("%s latency: %d", l.NAA, code)
		}
		kinds[lat.Kind]++
		if lat.Kind != "" && len(lat.Series["write"]) == 0 {
			t.Errorf("%s %s: no write series", l.NAA, lat.Kind)
		}
		if len(lat.Series["normal"]) == 1 && len(lat.Series["band_high"]) == 1 {
			band[lat.Kind]++
		}
	}
	// PowerMax devices chart their own numbers (the per-device pull, no
	// stored band); a storage group chart has its band.
	if band["sg"] == 0 && kinds["pmdev"] == 0 {
		t.Fatalf("no storage group device with a normal band and no device chart: %v %v", band, kinds)
	}
	t.Logf("devices with a band: %v; owners off normal: %d", band, ins.ByOwnerTotal)
}
