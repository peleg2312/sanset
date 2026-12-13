package api

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
	_ "modernc.org/sqlite"
)

// Names repeat on site: a NetApp volume in several clusters and SVMs, a
// PowerFlex volume on several systems, a host cluster in several vCenters.
// Picking one must simulate that one only.
func TestWhatIfNamesRepeat(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 40, VMs: 200})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	var vcA, vcB int64
	var vcAName, vcBName, cl string
	if err := raw.QueryRow(`SELECT h.vc_id, c.name, h.cluster FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE COALESCE(h.cluster,'') != '' ORDER BY h.id LIMIT 1`).Scan(&vcA, &vcAName, &cl); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`SELECT id, name FROM vcenters WHERE id != ? LIMIT 1`, vcA).Scan(&vcB, &vcBName); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO ontap_volumes(cluster, svm, name, aggr, size_bytes) VALUES ('na-1','svm_a','vol_rep','aggr1',100),('na-1','svm_b','vol_rep','aggr1',200),('na-2','svm_a','vol_rep','aggr1',400)`,
		`INSERT INTO pflex_volumes(source, system, system_id, vol_id, name, pool, size_bytes, snapshot, sdc_count) VALUES
		 ('pf','pf-1','1','v1','pfv_rep','p',10,0,0),('pf','pf-2','2','v2','pfv_rep','p',20,0,0)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO hosts(vc_id, name, cluster) VALUES (?, 'esx-dup-1', ?), (?, 'esx-dup-2', ?)`, vcB, cl, vcB, cl); err != nil {
		t.Fatal(err)
	}
	var vmVC, vmName string
	if err := raw.QueryRow(`SELECT c.name, v.name FROM vms v JOIN vcenters c ON c.id = v.vc_id JOIN vm_paths p ON p.vm_id = v.id
	  JOIN luns l ON l.id = p.lun_id WHERE COALESCE(l.pm_group,'') != '' ORDER BY v.id LIMIT 1`).Scan(&vmVC, &vmName); err != nil {
		t.Fatal(err)
	}
	other := vcAName
	if other == vmVC {
		other = vcBName
	}
	raw.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	s := &Server{Snaps: snaps}
	ref, err := snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	ctx := context.Background()

	objs := func(names ...string) []string {
		out, err := s.wiResolve(ctx, ref.Snap, WhatIfReq{Objects: names}, &WhatIfResp{})
		if err != nil {
			t.Fatalf("%v: %v", names, err)
		}
		var got []string
		for _, o := range out {
			got = append(got, o.System+"/"+o.SVM+"/"+o.Name)
		}
		slices.Sort(got)
		return got
	}
	for _, c := range []struct {
		in   []string
		want []string
	}{
		{[]string{"navol:na-1/svm_b/vol_rep"}, []string{"na-1/svm_b/vol_rep"}},
		{[]string{"navol:na-2/vol_rep"}, []string{"na-2/svm_a/vol_rep"}},
		{[]string{"navol:vol_rep"}, []string{"na-1/svm_a/vol_rep", "na-1/svm_b/vol_rep", "na-2/svm_a/vol_rep"}}, // bare name: every one, none lost
		{[]string{"pfvol:pf-2/pfv_rep"}, []string{"pf-2//pfv_rep"}},
		{[]string{"pfvol:pfv_rep"}, []string{"pf-1//pfv_rep", "pf-2//pfv_rep"}},
	} {
		if got := objs(c.in...); !slices.Equal(got, c.want) {
			t.Errorf("%v: got %v, want %v", c.in, got, c.want)
		}
	}

	// A VM named with its vCenter: found there, not in another vCenter.
	if got := objs("vm:" + vmVC + "/" + vmName); len(got) == 0 {
		t.Errorf("vm %s/%s: nothing", vmVC, vmName)
	}
	if _, err := s.wiResolve(ctx, ref.Snap, WhatIfReq{Objects: []string{"vm:" + other + "/" + vmName}}, &WhatIfResp{}); err == nil {
		t.Errorf("vm %s/%s found in the wrong vCenter", other, vmName)
	}

	// The picker names each volume's cluster/svm and each host cluster's vCenter, and that value resolves.
	opts, err := ref.Snap.WIOptions(ctx, "rep", 50)
	if err != nil {
		t.Fatal(err)
	}
	var na []string
	for _, o := range opts {
		if o.Kind == "navol" {
			na = append(na, o.System)
		}
	}
	if !slices.Equal(na, []string{"na-1/svm_a", "na-1/svm_b", "na-2/svm_a"}) {
		t.Errorf("navol options: %v", na)
	}
	all, err := ref.Snap.WIClusterHosts(ctx, cl)
	if err != nil {
		t.Fatal(err)
	}
	onlyB, err := ref.Snap.WIClusterHosts(ctx, vcBName+"/"+cl)
	if err != nil {
		t.Fatal(err)
	}
	onlyA, err := ref.Snap.WIClusterHosts(ctx, vcAName+"/"+cl)
	if err != nil {
		t.Fatal(err)
	}
	if len(onlyB) != 2 || len(onlyA) == 0 || len(onlyA)+len(onlyB) != len(all) {
		t.Errorf("cluster %q: all %d, %s %d, %s %d", cl, len(all), vcAName, len(onlyA), vcBName, len(onlyB))
	}
	opts, err = ref.Snap.WIOptions(ctx, cl, 50)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, o := range opts {
		if o.Kind == "cluster" && o.Name == cl && (o.System == vcAName || o.System == vcBName) {
			n++
		}
	}
	if n != 2 {
		t.Errorf("cluster options for %q: %+v", cl, opts)
	}
}
