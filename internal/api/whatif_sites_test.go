package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// A new workload for a cluster is placed only on storage its vCenter
// reaches at its site, and the datastore clusters its hosts mount are
// ranked; with only a site picked, only that site's storage is offered.
func TestWhatIfPlaceSites(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 14, Hosts: 600, VMs: 3000})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	ref, _ := snaps.Acquire()
	defer ref.Release()
	ctx := context.Background()
	cl, err := ref.Snap.Clusters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var fn topology.Cluster
	for _, c := range cl {
		if c.Site == "fn" {
			fn = c
			break
		}
	}
	if fn.Name == "" {
		t.Fatalf("no cluster at fn: %+v", cl)
	}
	arrSite := ref.Snap.SiteMap(ctx, topology.SiteArray)
	code, r, body := postWhatIf(t, s, WhatIfReq{Action: "new", IOPS: 2000, SizeGB: 2048, Cluster: fn.VC + "/" + fn.Name})
	if code != 200 || len(r.Placement) == 0 || r.Scope == nil || r.Scope.Site != "fn" || r.Scope.Left == 0 {
		t.Fatalf("new at fn: %d %s", code, body)
	}
	for _, c := range r.Placement {
		if c.Platform == "powermax" && arrSite[c.System] != "fn" {
			t.Errorf("candidate %s at %q, want only fn", c.System, arrSite[c.System])
		}
	}
	t.Logf("%s | scope %+v | ds %+v", r.VerdictText, r.Scope, r.DSClusters[:min(2, len(r.DSClusters))])
	if len(r.DSClusters) == 0 || r.DSClusters[0].VC != fn.VC || r.DSClusters[0].Mounted == 0 {
		t.Errorf("datastore clusters %+v", r.DSClusters)
	}
	code, r, body = postWhatIf(t, s, WhatIfReq{Action: "new", IOPS: 2000, SizeGB: 2048, Site: "dr"})
	if code != 200 || len(r.Placement) == 0 {
		t.Fatalf("new at dr: %d %s", code, body)
	}
	for _, c := range r.Placement {
		if c.Platform == "powermax" && arrSite[c.System] != "dr" {
			t.Errorf("site dr offers %s at %q", c.System, arrSite[c.System])
		}
	}
	if code, _, _ := postWhatIf(t, s, WhatIfReq{Action: "new", IOPS: 1, Site: "nowhere"}); code != 400 {
		t.Errorf("unknown site: %d", code)
	}
}
