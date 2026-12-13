package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestVMListMetricSortPageWithSharedNames: every VM of the second vCenter
// shares its name with one of the first. A 500-VM page of a metric sort asks
// the topology for 500 names, which match about 1000 rows; the page used to
// read only the first 500 rows and so came back short (a 36k list lost ~700).
func TestVMListMetricSortPageWithSharedNames(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 40, VMs: 1200})
	var first, second []*demo.VMInfo
	for i := range e.VMs {
		v := &e.VMs[i]
		switch v.VC {
		case e.Exports[0].VC:
			first = append(first, v)
		case e.Exports[1].VC:
			second = append(second, v)
		}
	}
	exB := e.Exports[1]
	for i, b := range second {
		if i >= len(first) {
			break
		}
		exB.VMs[first[i].Name] = exB.VMs[b.Name]
		delete(exB.VMs, b.Name)
		b.Name = first[i].Name
	}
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
	type page struct {
		Rows  []topology.VMRow
		Total int
	}
	for _, sort := range []string{"-lat", "lat", "-iops", "-mbps"} {
		seen := map[string]bool{}
		var total int
		for off := 0; ; off += 500 {
			var p page
			get(t, h, "/api/vms?sort="+sort+"&limit=500&offset="+itoa(off), &p)
			total = p.Total
			want := min(500, p.Total-off)
			if want < 0 {
				want = 0
			}
			if len(p.Rows) != want {
				t.Fatalf("sort=%s offset=%d: %d rows, want %d of %d", sort, off, len(p.Rows), want, p.Total)
			}
			for _, r := range p.Rows {
				seen[r.VC+"/"+r.Name] = true
			}
			if off+500 >= p.Total {
				break
			}
		}
		if len(seen) != total {
			t.Errorf("sort=%s: %d distinct VMs over the pages, total %d", sort, len(seen), total)
		}
	}
}
