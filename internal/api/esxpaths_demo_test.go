package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The host page's Aria paths and the esx_paths_inactive check against the
// demo estate's fake VictoriaMetrics.
func TestDemoESXPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 200, VMs: 1000})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e, NoBaselines: true})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var ch checksResp
	if code := get(t, h, "/api/checks", &ch); code != 200 {
		t.Fatalf("checks: %d", code)
	}
	open := -1
	for _, c := range ch.Checks {
		if c.ID == esxPathsCheckID {
			open = c.Open
		}
	}
	if open <= 0 {
		t.Fatalf("esx_paths_inactive open %d, want some", open)
	}
	var f struct {
		Rows  []findingRow
		Total int
	}
	get(t, h, "/api/checks/"+esxPathsCheckID, &f)
	if f.Total != open || len(f.Rows) == 0 {
		t.Fatalf("findings %d, want %d", f.Total, open)
	}
	vc, host, _ := strings.Cut(f.Rows[0].Object, "/")
	var p ESXPaths
	if code := get(t, h, "/api/hosts/"+url.PathEscape(vc)+"/"+url.PathEscape(host)+"/aria-paths", &p); code != 200 {
		t.Fatalf("aria-paths: %d", code)
	}
	if !p.Read || p.Paths == nil || p.Active == nil || *p.Active >= *p.Paths || p.Policy != "VMW_PSP_RR" {
		t.Errorf("paths %+v", p)
	}
	if len(p.HBAs) < 2 || p.HBAs[0].HBA != "vmhba2" || p.HBAs[0].WWPN == "" || p.HBAs[0].Fabric == "" || p.HBAs[0].ReadMs == nil {
		t.Errorf("HBAs %+v", p.HBAs)
	}
	if len(p.LUNs) == 0 || p.LUNs[0].DeviceMs == nil {
		t.Errorf("LUNs %+v", p.LUNs)
	}
}
