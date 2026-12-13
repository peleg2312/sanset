package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestVMDevices(t *testing.T) {
	d := &topology.VMDetail{Datastore: "ds1", DatastoreNAA: "naa.1",
		Datastores: []topology.VMDatastore{{Name: "ds1", NAAs: []string{"naa.1", "naa.2"}}, {Name: "nfs", NotSAN: "x"}, {Name: "ds3", NAAs: []string{"naa.3"}}},
		RDMs:       []string{"naa.4", "naa.2"}}
	got := vmDevices(d, 3)
	want := [][2]string{{"naa.1", "ds1"}, {"naa.2", "ds1"}, {"naa.3", "ds3"}}
	if !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got := vmDevices(d, 10); len(got) != 4 || got[3] != [2]string{"naa.4", "RDM"} {
		t.Errorf("RDMs: %v", got)
	}
}

func TestHasPeaks(t *testing.T) {
	if hasPeaks(map[string][]Series{"sanset_vm_write_latency_ms": {{}}}) {
		t.Error("averages only read as peaks")
	}
	if !hasPeaks(map[string][]Series{"sanset_vm_latency_peak_ms": {{}}}) {
		t.Error("combined peak not seen")
	}
}

// The demo VM page: peak series in the latency answer, and the array view
// at the source's own resolution (NetApp every minute) for a 1 h range.
func TestDemoArrayView(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 224, VMs: 3000}) // 14 clusters: every workload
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
	// VMs on each platform: the NetApp and PowerFlex clusters' (demo
	// workloads na-sql-, pf-app-) and PowerMax ones.
	var rows []topology.VMRow
	for _, q := range []string{"na-sql-", "pf-app-", "ora-prod-db"} {
		var vms listResp[topology.VMRow]
		if code := get(t, h, "/api/vms?limit=5&q="+q, &vms); code != 200 {
			t.Fatalf("vms: %d", code)
		}
		rows = append(rows, vms.Rows...)
	}
	kinds, oneMin := map[string]int{}, 0
	for i, r := range rows {
		base := "/api/vms/" + url.PathEscape(r.VC) + "/" + url.PathEscape(r.Name)
		if i < 3 {
			var lat struct {
				Peaks  bool
				Series map[string][]Series
			}
			if code := get(t, h, base+"/latency?range=6h", &lat); code != 200 {
				t.Fatalf("latency: %d", code)
			}
			if !lat.Peaks || len(lat.Series["sanset_vm_read_latency_peak_ms"]) == 0 || len(lat.Series["sanset_vm_write_iops_peak"]) == 0 {
				t.Errorf("%s: no peak series (Peaks %v)", r.Name, lat.Peaks)
			}
		}
		var av struct{ Disks []ArrayDisk }
		if code := get(t, h, base+"/arrayview?range=1h", &av); code != 200 {
			t.Fatalf("arrayview: %d", code)
		}
		if len(av.Disks) > arrayViewShown {
			t.Fatalf("%d disks, cap %d", len(av.Disks), arrayViewShown)
		}
		for _, d := range av.Disks {
			kinds[d.Kind]++
			if len(d.Fabric) > 0 {
				kinds["fabric"]++
			}
			if d.Every == "1m" && len(d.Write) > 0 && len(d.Write[0].Points) > 1 {
				if p := d.Write[0].Points; p[1][0]-p[0][0] == 60 {
					oneMin++
				}
			}
		}
	}
	t.Logf("array view kinds %v", kinds)
	if len(kinds) < 2 {
		t.Errorf("array view kinds %v: want several platforms", kinds)
	}
	if kinds["ontaplun"]+kinds["ontap"] > 0 && oneMin == 0 {
		t.Error("no NetApp disk at 1-minute points")
	}
}
