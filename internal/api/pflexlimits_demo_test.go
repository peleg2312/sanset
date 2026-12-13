package api

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
	"net/http/httptest"
)

// The demo shows the PowerFlex limits: the pf-volume-limit case's host near
// its limit, the pf-disk case's with room.
func TestDemoPflexLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 14, Hosts: 400, VMs: 4000})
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
	want := map[string]bool{} // VM name -> near limit
	for _, cv := range e.PFCaseVols {
		if n, ok := map[string]bool{"pf-volume-limit": true, "pf-disk": false}[cv.Case]; ok {
			want[strings.TrimPrefix(cv.Name, "vol_")] = n
		}
	}
	if len(want) != 2 {
		t.Fatalf("demo cases: %v", want)
	}
	for _, v := range e.VMs {
		near, ok := want[v.Name]
		if !ok {
			continue
		}
		delete(want, v.Name)
		var got PFLimits
		if code := get(t, h, "/api/vms/"+url.PathEscape(v.VC)+"/"+url.PathEscape(v.Name)+"/pflexlimits", &got); code != 200 {
			t.Fatalf("%s: %d", v.Name, code)
		}
		if len(got.Disks) != 1 {
			t.Fatalf("%s: %+v", v.Name, got)
		}
		d := got.Disks[0]
		if d.LimitIOPS == nil || *d.LimitIOPS <= 0 || d.PeakIOPS == nil || !d.Exact || d.Near != near || !strings.HasPrefix(d.Volume, "vol_") {
			t.Errorf("%s: %+v", v.Name, d)
		}
		t.Logf("%s: limit %d IOPS %d MB/s, peak %.0f IOPS %.1f MB/s near %v", v.Name, *d.LimitIOPS, *d.LimitMBps, *d.PeakIOPS, *d.PeakMBps, d.Near)
	}
	if len(want) > 0 {
		t.Fatalf("demo VMs not found: %v", want)
	}
}
