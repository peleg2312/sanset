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

// The VM list's "VMs slow now" with a site picked counts that site's slow
// VMs only. It counted every site (the site filter cut only the list): a
// site with no vCenter at all showed "205 VMs slow now" over "No VMs match".
func TestSlowListPerSite(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 40, VMs: 1200})
	cfg := &config.Config{Sites: []config.Site{{Name: "one", Match: []string{"vcsa-prod-01"}}, {Name: "two", Match: []string{"vcsa-prod-02"}}, {Name: "empty", Match: []string{"vc-nowhere"}}}}
	e.Inputs.Sites = cfg.SiteRules()
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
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
	var all slowResp
	if code := get(t, h, "/api/estate/slow", &all); code != 200 || all.SlowTotal == 0 {
		t.Fatalf("estate/slow %d, %d slow: the demo needs slow VMs", code, all.SlowTotal)
	}
	sum := 0
	for _, site := range []string{"one", "two", "empty"} {
		var sl slowResp
		var est Estate
		if code := get(t, h, "/api/estate/slow?site="+site, &sl); code != 200 {
			t.Fatalf("%s: %d", site, code)
		}
		get(t, h, "/api/estate?site="+site, &est)
		if sl.SlowTotal != est.SlowTotal {
			t.Errorf("%s: slow list says %d, estate %d", site, sl.SlowTotal, est.SlowTotal)
		}
		if sl.SlowTotal < len(sl.Slow) || (sl.SlowTotal > 0 && len(sl.Slow) == 0) {
			t.Errorf("%s: %d slow but %d listed", site, sl.SlowTotal, len(sl.Slow))
		}
		sum += sl.SlowTotal
	}
	if sum != all.SlowTotal-all.SlowOutside && sum != all.SlowTotal {
		t.Errorf("sites add up to %d, all sites %d", sum, all.SlowTotal)
	}
	var empty slowResp
	get(t, h, "/api/estate/slow?site=empty", &empty)
	if empty.SlowTotal != 0 {
		t.Errorf("a site with no vCenter: %d slow", empty.SlowTotal)
	}
}
