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

func TestFindNeighbours(t *testing.T) {
	k := func(a, b string) string { return a + "\x00" + b }
	d := neighbourData{
		// On array A: RAC grew 3x, ORA and SQL slowed, WEB is fine.
		sgIO:     map[string]float64{k("A", "RAC"): 30000, k("A", "ORA"): 2000, k("A", "SQL"): 1500, k("A", "WEB"): 800, k("B", "X"): 500},
		sgIONorm: map[string]float64{k("A", "RAC"): 10000, k("A", "ORA"): 2100, k("A", "SQL"): 1400, k("A", "WEB"): 900, k("B", "X"): 500},
		sgLat:    map[string]float64{k("A", "RAC"): 9, k("A", "ORA"): 9, k("A", "SQL"): 6, k("A", "WEB"): 1, k("B", "X"): 0.5},
		sgNorm:   map[string]float64{k("A", "RAC"): 1, k("A", "ORA"): 1, k("A", "SQL"): 1, k("A", "WEB"): 1, k("B", "X"): 0.5},
		ports: map[topology.GroupKey][]string{
			{Array: "A", Group: "RAC"}: {"FA-1D:4", "FA-2D:4"},
			{Array: "A", Group: "ORA"}: {"FA-1D:4", "FA-2D:4"},
			{Array: "A", Group: "SQL"}: {"FA-1D:4", "FA-2D:4"},
			{Array: "A", Group: "WEB"}: {"FA-3D:1"},
			{Array: "B", Group: "X"}:   {"FA-1D:1"},
		},
		dirBusy: map[string]float64{k("A", "FA-1D"): 92, k("A", "FA-2D"): 88, k("A", "FA-3D"): 20, k("B", "FA-1D"): 65},
		feBusy:  map[string]float64{k("A", "FA-1D:4"): 75, k("B", "FA-1D:1"): 30},
		srp:     map[string]float64{"A": 1, "B": 0.5}, srpNorm: map[string]float64{"A": 0.8, "B": 0.5},
		// PowerFlex pool P rebuilds; v1 is slow.
		pfIO: map[string]float64{k("S", "v1"): 100, k("S", "v2"): 50}, pfIONorm: map[string]float64{k("S", "v1"): 100, k("S", "v2"): 50},
		pfLat: map[string]float64{k("S", "v1"): 8, k("S", "v2"): 1}, pfNorm: map[string]float64{k("S", "v1"): 1, k("S", "v2"): 1},
		pfPool:  map[string]string{k("S", "v1"): "P", k("S", "v2"): "P"},
		rebuild: map[string]float64{k("S", "P"): 100 << 20},
	}
	out := findNeighbours(d, 5, 2, 1.8, 60, 80, 50, 70)
	if len(out.Resources) != 2 {
		for _, r := range out.Resources {
			t.Logf("%s %s %s: %s", r.Kind, r.System, r.ID, r.Verdict)
		}
		t.Fatalf("want the two directors as one entry and the rebuilding pool, got %d", len(out.Resources))
	}
	r := out.Resources[0]
	if r.Kind != "director" || r.ID != "FA-1D, FA-2D" || len(r.Greedy) != 1 || r.Greedy[0].ID != "RAC" || r.VictimsTotal != 2 {
		t.Fatalf("director entry %+v", r)
	}
	if r.Victims[0].ID != "ORA" { // 9x normal before 6x
		t.Errorf("worst victim first: %+v", r.Victims)
	}
	if !strings.Contains(r.Verdict, "RAC runs ×3.0 its normal IOPS (+20.0k) on directors FA-1D, FA-2D (92% busy); 2 storage groups") {
		t.Errorf("verdict %q", r.Verdict)
	}
	p := out.Resources[1]
	if p.Kind != "pool" || p.VictimsTotal != 1 || !strings.Contains(p.Verdict, "rebuilding at 100 MB/s") || p.Stress == nil || !p.Stress.Bad {
		t.Errorf("pool entry %+v", p)
	}
	if out.Groups != 5 || out.Arrays != 2 || out.Pools != 1 || out.Unmapped != 0 {
		t.Errorf("counts %+v", out)
	}
}

func TestNeighboursAggrAndISL(t *testing.T) {
	k := func(a, b string) string { return a + "\x00" + b }
	d := neighbourData{
		// aggr1 is on two clusters; only c1's is hot. batch grew, db and web slowed.
		naIO:     map[string]float64{k("c1", "svm/batch"): 12000, k("c1", "svm/db"): 1500, k("c1", "svm/web"): 800, k("c2", "svm/db"): 1500},
		naIONorm: map[string]float64{k("c1", "svm/batch"): 3000, k("c1", "svm/db"): 1500, k("c1", "svm/web"): 900, k("c2", "svm/db"): 1500},
		naLat:    map[string]float64{k("c1", "svm/batch"): 9, k("c1", "svm/db"): 12, k("c1", "svm/web"): 7, k("c2", "svm/db"): 0.5},
		naNorm:   map[string]float64{k("c1", "svm/batch"): 0.5, k("c1", "svm/db"): 0.6, k("c1", "svm/web"): 0.5, k("c2", "svm/db"): 0.5},
		naAggr:   map[string][]string{k("c1", "svm/batch"): {"aggr1"}, k("c1", "svm/db"): {"aggr1"}, k("c1", "svm/web"): {"aggr1"}, k("c2", "svm/db"): {"aggr1"}},
		aggrHead: map[string]float64{k("c1", "aggr1"): 112, k("c2", "aggr1"): 40},
		// sw1's port-channel1 is 92% busy; esx-a grew 4x, esx-b's VMs slowed.
		islPorts:     map[string]string{k("sw1", "port-channel1"): "A", k("sw1", "port-channel2"): "A", k("sw2", "port-channel1"): "A"},
		portUtil:     map[string]float64{k("sw1", "port-channel1"): 92, k("sw1", "port-channel2"): 30, k("sw2", "port-channel1"): 20, k("sw1", "fc1/1"): 80, k("sw1", "fc1/2"): 10},
		portUtilNorm: map[string]float64{k("sw1", "fc1/1"): 20, k("sw1", "fc1/2"): 10},
		crossing: []topology.ISLHost{
			{Fabric: "A", Switch: "sw1", Port: "fc1/1", VC: "vc1", Host: "esx-a"},
			{Fabric: "A", Switch: "sw1", Port: "fc1/2", VC: "vc1", Host: "esx-b"},
		},
		hostLat:  map[string]float64{k("vc1", "esx-a"): 2, k("vc1", "esx-b"): 11},
		hostNorm: map[string]float64{k("vc1", "esx-a"): 1, k("vc1", "esx-b"): 1},
	}
	out := findNeighbours(d, 5, 2, 1.8, 60, 80, 50, 70)
	if len(out.Resources) != 2 {
		for _, r := range out.Resources {
			t.Logf("%s %s %s: %s", r.Kind, r.System, r.ID, r.Verdict)
		}
		t.Fatalf("want the hot aggregate and the busy ISL, got %d", len(out.Resources))
	}
	got := map[string]Resource{}
	for _, r := range out.Resources {
		got[r.Kind] = r
	}
	a := got["aggr"]
	if a.System != "c1" || a.ID != "aggr1" || len(a.Greedy) != 1 || a.Greedy[0].ID != "svm/batch" || a.VictimsTotal != 2 || a.Victims[0].ID != "svm/db" {
		t.Errorf("aggregate %+v", a)
	}
	if !strings.Contains(a.Verdict, "svm/batch runs ×4.0 its normal IOPS (+9.0k) on aggregate aggr1 (112% of its optimal point); 2 volumes") {
		t.Errorf("aggregate verdict %q", a.Verdict)
	}
	i := got["isl"]
	if i.System != "sw1" || i.ID != "port-channel1" || i.Fabric != "A" || len(i.Greedy) != 1 || i.Greedy[0].ID != "esx-a" || i.VictimsTotal != 1 || i.Victims[0].ID != "esx-b" {
		t.Errorf("ISL %+v", i)
	}
	if !strings.Contains(i.Verdict, "esx-a's switch port runs at 80% (normal 20%), ×4.0, and its traffic crosses ISL port-channel1 of sw1") {
		t.Errorf("ISL verdict %q", i.Verdict)
	}
	if out.Aggrs != 2 || out.ISLs != 3 {
		t.Errorf("counts %d aggregates, %d ISLs", out.Aggrs, out.ISLs)
	}
}

func TestDemoNeighbours(t *testing.T) {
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
	var out neighboursResp
	if code := get(t, h, "/api/neighbours", &out); code != 200 {
		t.Fatalf("neighbours: %d", code)
	}
	if len(out.Errors) > 0 {
		t.Errorf("errors: %v", out.Errors)
	}
	var aggr, isl *Resource
	for i, r := range out.Resources {
		t.Logf("%s %s %s %s: %s", r.Kind, r.System, r.Fabric, r.ID, r.Verdict)
		switch {
		case r.Kind == "aggr" && r.ID == "aggr2_04":
			aggr = &out.Resources[i]
		case r.Kind == "isl" && r.System == e.ISLCase[0]:
			isl = &out.Resources[i]
		}
	}
	if aggr == nil || aggr.System != "ntap-01" || len(aggr.Greedy) == 0 || aggr.Greedy[0].ID != "svm_esx/vol_etl_01" || aggr.VictimsTotal < 2 {
		t.Errorf("hot aggregate: %+v", aggr)
	}
	if isl == nil || len(isl.Greedy) == 0 || isl.Greedy[0].ID != e.ISLCase[1] || isl.VictimsTotal == 0 {
		t.Fatalf("busy ISL on %s: %+v", e.ISLCase[0], isl)
	}
	found := false
	for _, v := range isl.Victims {
		found = found || v.ID == e.ISLCase[2]
	}
	if !found || isl.Greedy[0].VMs == 0 {
		t.Errorf("ISL victims %+v", isl.Victims)
	}
}

// A FlexGroup's volume_labels aggr label lists every aggregate ("aggr2,aggr3"):
// the volume counts on each of them, so a hot aggr3 names it as hurt.
func TestNeighboursFlexGroupAggrs(t *testing.T) {
	k := func(a, b string) string { return a + "\x00" + b }
	d := neighbourData{
		naIO:     map[string]float64{k("c1", "svm/batch"): 12000, k("c1", "svm/fg"): 1500},
		naIONorm: map[string]float64{k("c1", "svm/batch"): 3000, k("c1", "svm/fg"): 1500},
		naLat:    map[string]float64{k("c1", "svm/batch"): 9, k("c1", "svm/fg"): 12},
		naNorm:   map[string]float64{k("c1", "svm/batch"): 0.5, k("c1", "svm/fg"): 0.6},
		naAggr:   map[string][]string{k("c1", "svm/batch"): {"aggr3"}, k("c1", "svm/fg"): topology.SplitAggrs("aggr2, aggr3")},
		aggrHead: map[string]float64{k("c1", "aggr3"): 112},
	}
	out := findNeighbours(d, 5, 2, 1.8, 60, 80, 50, 70)
	var a *Resource
	for i, r := range out.Resources {
		if r.Kind == "aggr" && r.ID == "aggr3" {
			a = &out.Resources[i]
		}
	}
	if a == nil || a.VictimsTotal != 1 || a.Victims[0].ID != "svm/fg" {
		t.Fatalf("aggr3 should name the FlexGroup as hurt: %+v", out.Resources)
	}
	if out.Aggrs != 2 {
		t.Errorf("aggregates looked at %d, want 2", out.Aggrs)
	}
}

// The default order is worst first: most slowed, then most stressed.
func TestSortNeighbours(t *testing.T) {
	rs := []Resource{
		{System: "calm", score: 50},
		{System: "warn", Stress: &Stress{Warn: true, Now: 2, Normal: 1}},
		{System: "bad-x2", Stress: &Stress{Bad: true, Now: 2, Normal: 1}},
		{System: "bad-x4", Stress: &Stress{Bad: true, Now: 4, Normal: 1}},
		{System: "slowed", VictimsTotal: 3},
	}
	sortNeighbours(rs)
	var got []string
	for _, r := range rs {
		got = append(got, r.System)
	}
	if strings.Join(got, " ") != "slowed bad-x4 bad-x2 warn calm" {
		t.Fatalf("order %v", got)
	}
}
