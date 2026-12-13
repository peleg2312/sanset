package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestSlowVMsOutsideTopology: Aria reports VMs of a vCenter whose export is
// unread (or VMs named otherwise in the exports). They cannot be listed or
// opened, so they are counted apart, never in "N VMs slow now" beside a list
// that shows fewer.
func TestSlowVMsOutsideTopology(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 4, Hosts: 120, VMs: 1500})
	db := filepath.Join(t.TempDir(), "topology.db")
	// The first vCenter's export is unread: its VMs are not in the topology.
	gone := e.Exports[0].VC
	if _, err := topology.Build(context.Background(), db, e.Exports[1:], e.Inputs); err != nil {
		t.Fatal(err)
	}
	src := config.Source{Name: "aria-01", Type: "aria"}
	src.Interval.Duration = 5 * time.Minute
	vm := httptest.NewServer(&demo.Metrics{E: e, Sources: []demo.Source{{Type: "aria", Name: "aria-01"}}})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList([]config.Source{src})}).Handler()
	var sl slowResp
	if code := get(t, h, "/api/estate/slow", &sl); code != 200 {
		t.Fatalf("estate/slow %d", code)
	}
	if sl.SlowOutside == 0 {
		t.Fatalf("no slow VM counted outside the topology (%d slow)", sl.SlowTotal)
	}
	if sl.SlowTotal < len(sl.Slow) || (sl.SlowTotal <= 200 && sl.SlowTotal != len(sl.Slow)) {
		t.Errorf("SlowTotal %d but %d listed", sl.SlowTotal, len(sl.Slow))
	}
	for _, v := range sl.Slow {
		if v.VC == gone {
			t.Errorf("%s/%s listed from the unread vCenter", v.VC, v.Name)
		}
	}
	var est Estate
	if code := get(t, h, "/api/estate", &est); code != 200 {
		t.Fatalf("estate %d", code)
	}
	if est.SlowTotal != sl.SlowTotal || est.SlowOutside != sl.SlowOutside {
		t.Errorf("estate %d+%d, slow list %d+%d", est.SlowTotal, est.SlowOutside, sl.SlowTotal, sl.SlowOutside)
	}
	// The VM list's "N VMs slow now" tile reads the slow list: it must say
	// "500+" when the estate's count is a floor, as the sidebar does.
	if est.SlowCapped != sl.SlowCapped {
		t.Errorf("estate capped %v, slow list capped %v", est.SlowCapped, sl.SlowCapped)
	}
	t.Logf("%d slow, capped %v", sl.SlowTotal, sl.SlowCapped)
}
