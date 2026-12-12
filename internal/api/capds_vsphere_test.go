package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// Datastore rows use vSphere's used and free when read, keep the array's
// number beside it, and a datastore cluster is vSphere's only when every
// member has it.
func TestDatastoreRowsVSphere(t *testing.T) {
	i64 := func(n int64) *int64 { return &n }
	alloc := int64(900 << 30)
	ds := []topology.CapDatastore{
		{VC: "vc", Name: "A", Cluster: "POD1", Size: 1 << 40, Platform: "powermax", Alloc: &alloc, Space: &topology.DSSpace{Free: i64(100 << 30), Uncommitted: i64(1 << 40)}},
		{VC: "vc", Name: "B", Cluster: "POD1", Size: 1 << 40, Space: &topology.DSSpace{Free: i64(500 << 30), Uncommitted: i64(0)}},
		{VC: "vc", Name: "C", Cluster: "POD2", Size: 1 << 40, Platform: "powermax", Alloc: &alloc},
		{VC: "vc", Name: "D", Cluster: "POD2", Size: 1 << 40, Space: &topology.DSSpace{Free: i64(1 << 30)}},
	}
	rows := datastoreRows(ds, nil)
	by := map[string]CapRow{}
	for _, r := range rows {
		by[r.Kind+"/"+r.Name] = r
	}
	a := by["datastore/A"]
	if a.UsedBy != "vsphere" || *a.Used != float64(924<<30) || *a.Free != float64(100<<30) || *a.ArrayUsed != float64(alloc) || *a.Overcommit < 1.9 {
		t.Errorf("A: %+v", a)
	}
	if c := by["datastore/C"]; c.UsedBy != "array" || c.Free != nil || c.Overcommit != nil {
		t.Errorf("C (no vSphere numbers): %+v", c)
	}
	if p := by["dscluster/POD1"]; p.UsedBy != "vsphere" || *p.Free != float64(600<<30) || p.Provisioned == nil {
		t.Errorf("POD1: %+v", p)
	}
	if p := by["dscluster/POD2"]; p.UsedBy != "array" || p.Free != nil || p.Used == nil || *p.Used != float64(alloc) {
		t.Errorf("POD2 (mixed): %+v", p)
	}
	ov := by["datastore/A"]
	if !capStatus(&ov, "overcommit", 90) || capStatus(&a, "overcommit", 90) != true {
		t.Error("A should be overcommitted")
	}
	b := by["datastore/B"]
	if capStatus(&b, "overcommit", 90) {
		t.Error("B is not overcommitted")
	}
}
