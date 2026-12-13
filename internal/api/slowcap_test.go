package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestSlowListCapped: with no stored VM normals (an install's first days)
// only the 500 worst VMs are checked, so the count is a floor. The slow list
// (the VM list's "VMs slow now" tile and its "N slow VMs" line) must say so,
// as /api/estate does for the sidebar's "500+": seen live as "500" beside "500+".
func TestSlowListCapped(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 4, Hosts: 300, VMs: 6000})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	src := config.Source{Name: "aria-01", Type: "aria"}
	src.Interval.Duration = 5 * time.Minute
	dm := &demo.Metrics{E: e, Sources: []demo.Source{{Type: "aria", Name: "aria-01"}}}
	// No stored normals yet (the collector writes them after days of history).
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.FormValue("query"), BaselineMetric) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
			return
		}
		dm.ServeHTTP(w, r)
	}))
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList([]config.Source{src})}).Handler()
	var est Estate
	if code := get(t, h, "/api/estate", &est); code != 200 {
		t.Fatalf("estate %d", code)
	}
	if !est.SlowCapped {
		t.Fatalf("estate not capped (%d slow): the demo needs more slow VMs for this test", est.SlowTotal)
	}
	var sl slowResp
	if code := get(t, h, "/api/estate/slow", &sl); code != 200 {
		t.Fatalf("estate/slow %d", code)
	}
	if !sl.SlowCapped || sl.SlowTotal != est.SlowTotal {
		t.Errorf("slow list %d capped %v, estate %d capped %v", sl.SlowTotal, sl.SlowCapped, est.SlowTotal, est.SlowCapped)
	}
}
