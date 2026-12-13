package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// The array list and page from a fixture topology (one PowerMax array with
// two groups and two FE ports, one logged in to an MDS switch) and canned
// metrics, plus a NetApp cluster the metrics know and the topology does not.
func TestArrays(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const arr = "000120000001"
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: arr,
		Volumes: []unisphere.Volume{
			{ID: "00032", NAA: "naa.60000970000120000001533030303032", SizeBytes: 512 << 30, SGs: []string{"SG_DB01"}},
			{ID: "00040", SizeBytes: 1 << 40, SGs: []string{"SG_BUSY"}},
			{ID: "00041", SizeBytes: 1 << 40, SGs: []string{"SG_BUSY"}},
		},
		Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: "50:00:09:73:00:00:00:01"}, {ID: "FA-2D:4", WWPN: "50:00:09:73:00:00:00:02"}},
	}}}
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A", Logins: []mds.Login{{Port: "fc1/9", VSAN: 10, FCID: "0x010900", WWPN: "50:00:09:73:00:00:00:01"}}}}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{Fabric: fab, PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	sg := func(id, v string) map[string]string { return map[string]string{"array": arr, "id": id, "value": v} }
	na := func(vol, v string) map[string]string {
		return map[string]string{"cluster": "na1", "svm": "svm1", "volume": vol, "value": v}
	}
	vm := httptest.NewServer(fakeVM{
		"sanset_powermax_storage_group_write_response_time": {sg("SG_DB01", "1.2"), sg("SG_BUSY", "9")},
		"sanset_powermax_storage_group_host_ios":            {sg("SG_DB01", "100"), sg("SG_BUSY", "900")},
		"sanset_powermax_fe_director_percent_busy":          {sg("FA-1D", "71"), sg("FA-2D", "20")},
		"sanset_powermax_fe_director_queue_depth":           {sg("FA-1D", "35")},
		"sanset_powermax_fe_port_percent_busy":              {sg("FA-1D:4", "66")},
		"last_over_time(sanset_baseline_write_latency_ms": {
			{"kind": "sg", "system": arr, "id": "SG_DB01", "value": "1"},
			{"kind": "sg", "system": arr, "id": "SG_BUSY", "value": "2"},
		},
		"lun_avg_write_latency":      {na("vol_a", "0.8")}, // the fake does not apply the query's µs-to-ms scale
		"lun_total_ops":              {na("vol_a", "50")},
		"sanset_powermax_array_info": {{"array": arr, "model": "PowerMax_8000", "ucode": "5978.711.711", "value": "1"}},
	})
	defer vm.Close()
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	var list arraysResp
	if code := get(t, h, "/api/arrays", &list); code != 200 {
		t.Fatalf("list: %d", code)
	}
	if list.Total != 2 || list.Counts["powermax"] != 1 || list.Counts["ontap"] != 1 {
		t.Fatalf("list %+v", list)
	}
	// Worst first: the array with a slow group.
	a := list.Arrays[0]
	for _, c := range []struct {
		what      string
		got, want any
	}{
		{"platform", a.Platform, "powermax"},
		{"name", a.Name, arr},
		{"groups", a.Groups, 2},
		{"volumes", a.Volumes, 3},
		{"LUNs", a.LUNs, 1},
		{"ports", a.Ports, 2},
		{"slow", a.Slow, 1},
		{"worst", a.Worst, "SG_BUSY"},
		{"ratio", a.WorstRatio, 4.5},
		{"IOPS", deref(a.IOPS), 1000.0},
		{"busy", deref(a.Busy), 71.0},
		{"queue", deref(a.Queue), 35.0},
		{"hosts", a.Hosts > 0, true},
		{"model", a.Model, "PowerMax 8000"},
		{"code", a.Code, "5978.711.711"},
	} {
		if c.got != c.want {
			t.Errorf("%s: %v, want %v", c.what, c.got, c.want)
		}
	}
	if n := list.Arrays[1]; n.Platform != "ontap" || n.Name != "na1" || n.Groups != 1 || n.WorstNow == nil || *n.WorstNow != 0.8 {
		t.Errorf("NetApp row %+v", n)
	}
	var f arraysResp
	if get(t, h, "/api/arrays?platform=ontap", &f); len(f.Arrays) != 1 || f.Total != 2 {
		t.Errorf("filtered %+v", f)
	}

	var pg ArrayPage
	if code := get(t, h, "/api/arrays/"+arr, &pg); code != 200 {
		t.Fatalf("page: %d", code)
	}
	if len(pg.Units) != 2 || pg.Units[0].ID != "SG_BUSY" || !pg.Units[0].Slow || pg.Units[0].Volumes != 2 || pg.Units[1].Slow {
		t.Errorf("units %+v", pg.Units)
	}
	if len(pg.Directors) != 2 || pg.Directors[0].ID != "FA-1D" || pg.Directors[0].Ports != 1 {
		t.Errorf("directors %+v", pg.Directors)
	}
	// The busy port first, with the switch port it logs in to; the other has no login.
	if len(pg.FEPorts) != 2 || pg.FEPorts[0].Port != "FA-1D:4" || pg.FEPorts[0].Switch != "mds-a1" || pg.FEPorts[0].SwPort != "fc1/9" ||
		pg.FEPorts[0].Fabric != "A" || deref(pg.FEPorts[0].Busy) != 66 || pg.FEPorts[1].Switch != "" {
		t.Errorf("ports %+v", pg.FEPorts)
	}
	if pg.HostsTotal == 0 || len(pg.Clusters) == 0 || pg.Hosts[0].LUNs != 1 {
		t.Errorf("hosts %+v clusters %+v", pg.Hosts, pg.Clusters)
	}
	var np ArrayPage
	if code := get(t, h, "/api/arrays/na1", &np); code != 200 || len(np.Units) != 1 || np.Units[0].ID != "svm1/vol_a" {
		t.Errorf("NetApp page %d %+v", code, np.Units)
	}
	if code := get(t, h, "/api/arrays/nope", nil); code != 404 {
		t.Errorf("unknown array: %d", code)
	}
}

// Cluster names repeat across vCenters: the Hosts tab keeps them apart.
func TestArrayPageClustersByVCenter(t *testing.T) {
	set := &arraySet{pools: map[string][]Pool{}, repl: map[string][]ReplItem{}, health: map[string]*HealthScore{}}
	det := &topology.ArrayDetail{Hosts: []topology.ArrayHost{
		{VC: "vc-a", Host: "esx1", Cluster: "CL-1", LUNs: 3},
		{VC: "vc-a", Host: "esx2", Cluster: "CL-1", LUNs: 2},
		{VC: "vc-b", Host: "esx1", Cluster: "CL-1", LUNs: 5},
	}}
	p := arrayPage(set, ArrayRow{ArrayInv: topology.ArrayInv{Platform: topology.PlatPowerMax, Name: "000120000001"}}, det)
	want := []ArrayCluster{{VC: "vc-a", Cluster: "CL-1", Hosts: 2, LUNs: 3}, {VC: "vc-b", Cluster: "CL-1", Hosts: 1, LUNs: 5}}
	if !slices.Equal(p.Clusters, want) {
		t.Errorf("clusters %+v, want %+v", p.Clusters, want)
	}
}

// A NetApp cluster and a PowerFlex system both called "dc1-01": the bare name
// opens one of them and lists the other, ?platform= (any spelling) picks.
func TestArrayPageSameNameTwoPlatforms(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pf := []*powerflex.Inventory{{Name: "pf-1", System: "dc1-01", SystemID: "7b2f7c3a00000001", Volumes: []powerflex.Volume{{ID: "4a1b000200000001", Name: "vol-pf", SizeInKb: 1 << 20}}}}
	na := &ontap.Inventory{Volumes: []ontap.Volume{{Cluster: "dc1-01", SVM: "svm1", Name: "vol-na", SizeBytes: 1 << 30}}}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{PowerFlex: pf, ONTAP: na}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps}).Handler()
	for _, c := range []struct{ q, plat string }{{"?platform=ontap", "ontap"}, {"?platform=NetApp", "ontap"}, {"?platform=powerflex", "powerflex"}, {"", ""}} {
		var pg struct {
			Platform, Name string
			Same           []ArrayRef
		}
		if code := get(t, h, "/api/arrays/dc1-01"+c.q, &pg); code != 200 {
			t.Fatalf("%q: HTTP %d", c.q, code)
		}
		if c.plat != "" && pg.Platform != c.plat {
			t.Errorf("%q opened %s, want %s", c.q, pg.Platform, c.plat)
		}
		if len(pg.Same) != 2 {
			t.Errorf("%q: Same %+v, want both systems", c.q, pg.Same)
		}
	}
	if code := get(t, h, "/api/arrays/dc1-01?platform=powermax", new(struct{})); code != 404 {
		t.Errorf("no PowerMax of that name: HTTP %d, want 404", code)
	}
}

// Two PowerFlex systems both called "pflex-01", at two sites: the topology
// keys them "pflex-01@<site>", a bare name opens one and lists the other, and
// the metrics reader joins their series by instance (TestPFSameNameQuery).
func TestArrayPageSameNameTwoSites(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	vol := func(id string) []powerflex.Volume {
		return []powerflex.Volume{{ID: id, Name: "vol-" + id, SizeInKb: 1 << 20}}
	}
	pf := []*powerflex.Inventory{
		{Name: "pf-maof", System: "pflex-01", SystemID: "7b2f7c3a00000001", Volumes: vol("4a1b000200000001")},
		{Name: "pf-fn", System: "pflex-01", SystemID: "7b2f7c3a00000002", Volumes: vol("4a1b000200000002")},
		{Name: "pf-solo", System: "pflex-09", SystemID: "7b2f7c3a00000009", Volumes: vol("4a1b000200000009")},
	}
	rules := config.SiteRules{Sites: []config.Site{{Name: "maof"}, {Name: "fn"}}, Sources: map[string]string{"pf-maof": "maof", "pf-fn": "fn", "pf-solo": "fn"}}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{PowerFlex: pf, Sites: rules}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	defer metrics.SetPFShared(nil)
	h := (&Server{Snaps: snaps}).Handler()
	var list struct{ Arrays []ArrayRow }
	get(t, h, "/api/arrays?platform=powerflex", &list)
	var names []string
	for _, a := range list.Arrays {
		names = append(names, a.Name+"|"+a.Site)
	}
	slices.Sort(names)
	if want := []string{"pflex-01@fn|fn", "pflex-01@maof|maof", "pflex-09|fn"}; !slices.Equal(names, want) {
		t.Fatalf("arrays %v, want %v", names, want)
	}
	for _, c := range []struct{ path, name string }{
		{"/api/arrays/pflex-01@fn", "pflex-01@fn"}, {"/api/arrays/pflex-01@maof?platform=powerflex", "pflex-01@maof"},
		{"/api/arrays/pflex-01?site=fn", "pflex-01@fn"}, {"/api/arrays/pflex-01", ""}, {"/api/arrays/pflex-09", "pflex-09"},
	} {
		var pg struct {
			Name string
			Same []ArrayRef
		}
		if code := get(t, h, c.path, &pg); code != 200 {
			t.Fatalf("%s: HTTP %d", c.path, code)
		}
		if c.name != "" && pg.Name != c.name {
			t.Errorf("%s opened %s, want %s", c.path, pg.Name, c.name)
		}
		if strings.HasPrefix(pg.Name, "pflex-01") && len(pg.Same) != 2 {
			t.Errorf("%s: Same %+v, want both systems", c.path, pg.Same)
		}
	}
	if code := get(t, h, "/api/arrays/pflex-01?site=nowhere", new(struct{})); code != 404 && code != 400 {
		t.Errorf("unknown site: HTTP %d", code)
	}
}
