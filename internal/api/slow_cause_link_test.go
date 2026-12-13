package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestSlowCauseLinkListsItsCount: Home and the cause cards say "N VMs" for a cause (counted over every
// slow VM) and link to /vms?slow=1&cause=<key>. That list must hold all N, not only those of them among
// the slowest 200 (on a bad day "40 VMs" opened a list of 14, and a host cause of 1 VM an empty list).
func TestSlowCauseLinkListsItsCount(t *testing.T) {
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
	vm := httptest.NewServer(&demo.Metrics{E: e, Sources: []demo.Source{{Type: "aria", Name: "aria-01"}}})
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
	t.Logf("%d slow VMs, %d causes", est.SlowTotal, len(est.Causes))
	checked := 0
	for _, c := range est.Causes {
		if c.Count == 0 {
			continue
		}
		var sl slowResp
		if code := get(t, h, "/api/estate/slow?cause="+url.QueryEscape(c.Key), &sl); code != 200 {
			t.Fatalf("estate/slow?cause=%s: %d", c.Key, code)
		}
		got := sl.Matched
		if got != c.Count || len(sl.Slow) != min(c.Count, 200) {
			t.Errorf("cause %s says %d VMs; its list matched %d and lists %d", c.Key, c.Count, got, len(sl.Slow))
		}
		for _, v := range sl.Slow {
			if v.Cause != c.Key {
				t.Errorf("cause %s lists %s/%s of cause %q", c.Key, v.VC, v.Name, v.Cause)
			}
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no cause with VMs: the demo has no slow VMs")
	}
}
