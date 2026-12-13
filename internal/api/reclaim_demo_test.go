package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// The demo's reclaim cases (internal/demo/reclaim.go) end to end: nothing is
// called safe, a device in a suspended SRDF group says so, a device in no
// storage group has a page, and the headline leads with allocated space.
func TestDemoReclaim(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	vm := httptest.NewServer(dm)
	defer vm.Close()
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()

	var rc reclaimResp
	if code := get(t, h, "/api/reclaim?limit=5000", &rc); code != 200 {
		t.Fatalf("reclaim: %d", code)
	}
	var srdf, noSG, snap, sharedEmpty int
	for _, it := range rc.Rows {
		if it.Safe && (it.Kind != "powerflex" || strings.Contains(it.Name, "snap")) { // plain unmapped PowerFlex volumes may be safe
			t.Errorf("%s %s marked safe: %s", it.Kind, it.Name, it.Reason)
		}
		switch {
		case strings.Contains(it.Reason, "In SRDF: storage group SG_EXCH_02"):
			srdf++
		case it.Detail == "in no storage group, no host":
			noSG++
		case it.Name == "vol_old_migration_snap1" && strings.Contains(it.Reason, "snapshot"):
			snap++
		case it.Kind == "datastore" && it.Name == "DS_SHARED_EMPTY, DS_SHARED_EMPTY":
			sharedEmpty++
			if it.SizeBytes != 2<<40 || it.AllocBytes == nil {
				t.Errorf("shared empty datastore %+v", it)
			}
		}
	}
	if srdf == 0 || noSG != 2 || snap != 1 || sharedEmpty != 1 {
		t.Errorf("cases: srdf %d, no storage group %d, snapshot %d, shared empty %d", srdf, noSG, snap, sharedEmpty)
	}
	var all topology.ReclaimTotal
	for _, t := range rc.Totals {
		all.AllocBytes += t.AllocBytes
		all.Bytes += t.Bytes
	}
	if all.AllocBytes == 0 || all.AllocBytes >= all.Bytes {
		t.Errorf("allocated %d of %d provisioned", all.AllocBytes, all.Bytes)
	}

	// The LUN page of an SRDF orphan says replicated.
	for _, it := range rc.Rows {
		if strings.Contains(it.Reason, "SG_EXCH_02") && it.Kind == "lun" {
			var d topology.LUNDetail
			if code := get(t, h, "/api/luns/"+it.Ref, &d); code != 200 || d.Delete.Verdict != "replicated" {
				t.Errorf("SRDF orphan page: %d %+v", code, d.Delete)
			}
			break
		}
	}
	var unused struct{ Rows []topology.LUNRow }
	get(t, h, "/api/luns?kind=unused&limit=500", &unused)
	for _, r := range unused.Rows {
		var d topology.LUNDetail
		get(t, h, "/api/luns/"+r.NAA, &d)
		if len(d.PVCs) > 0 {
			t.Errorf("unused LUN %s has OpenShift PVs", r.NAA)
		}
	}
}

// A vCenter whose export could not be read may use any LUN: nothing in
// Reclaim is safe, and the LUN page says check first.
func TestReclaimUnreadVCenter(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	ex := append(e.Exports, &kuparashit.Export{VC: "vc-broken", File: "vc-broken.json", Unread: true, Problems: []string{"vc-broken.json did not parse"}})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, ex, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var rc reclaimResp
	if code := get(t, h, "/api/reclaim?limit=5000", &rc); code != 200 || len(rc.Rows) == 0 {
		t.Fatalf("reclaim: %d rows %d", code, len(rc.Rows))
	}
	noted := 0
	for _, it := range rc.Rows {
		if it.Safe {
			t.Fatalf("%s %s safe while vc-broken is unread", it.Kind, it.Name)
		}
		if strings.Contains(it.Reason, "vc-broken could not be read") {
			noted++
		}
	}
	if noted == 0 {
		t.Error("no row says why")
	}
	var lun struct{ Delete topology.DeleteCheck }
	if code := get(t, h, "/api/luns/"+rc.Rows[0].Ref, &lun); code == 200 && lun.Delete.Verdict == "safe_to_unmask" {
		t.Errorf("LUN page says safe: %+v", lun.Delete)
	}
}
