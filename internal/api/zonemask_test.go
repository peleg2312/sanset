package api

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestDemoZoneMask: the demo estate's planted zoned-vs-masked cases come out
// of the health checks, one finding each, and ?area= and ?ref= filter them.
func TestDemoZoneMask(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 64, VMs: 300})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps}).Handler()

	var sum checksResp
	if code := get(t, h, "/api/checks?area=zoning", &sum); code != 200 {
		t.Fatalf("checks: %d", code)
	}
	open := map[string]int{}
	for _, c := range sum.Checks {
		if c.Area != "zoning" {
			t.Errorf("area=zoning gave %s (%s)", c.ID, c.Area)
		}
		open[c.ID] = c.Open
	}
	for _, id := range []string{"masked_not_zoned", "masked_one_fabric", "zoned_not_masked"} {
		planted := e.ZoneMask[id]
		if planted == "" {
			t.Fatalf("%s: nothing planted (%v)", id, e.ZoneMask)
		}
		if open[id] != 1 {
			t.Errorf("%s: %d open findings, want 1", id, open[id])
		}
		host := strings.Fields(planted)[0]
		var page listResp[findingRow]
		if code := get(t, h, "/api/checks/"+id+"?ref="+url.QueryEscape("host:"+host), &page); code != 200 || page.Total != 1 {
			t.Fatalf("%s ref=host:%s: %d, %d rows", id, host, code, page.Total)
		}
		f := page.Rows[0]
		if !strings.HasPrefix(f.Object, planted) {
			t.Errorf("%s: object %q, planted %q", id, f.Object, planted)
		}
		if f.Detail == "" || f.FirstSeen == "" {
			t.Errorf("%s: %+v", id, f.Finding)
		}
		if get(t, h, "/api/checks/"+id+"?ref=host:nobody/none", &page); page.Total != 0 {
			t.Errorf("%s: ref filter kept %d rows", id, page.Total)
		}
	}
}
