package api

import (
	"net/url"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestCapFindRows(t *testing.T) {
	d := func(v float64) *float64 { return &v }
	pools := []Pool{
		{Platform: "powermax", Array: "000120000560", Name: "SRP_1", Used: 80, Total: 100, GrowthPerDay: 1, DaysLeft: d(20)},
		{Platform: "powermax", Array: "000120000560", Name: "SRP_2", Used: 10, Total: 100},
		{Platform: "ontap", Array: "na-01", Name: "aggr1", Used: 95, Total: 100, GrowthPerDay: -2},
	}
	b := &breakdown{
		groups: []GroupCap{{Platform: "powermax", Array: "000120000560", Group: "SG_ORA_PROD", Devices: 4, Bytes: 40, Used: d(30), Growth: d(2 << 30), Owner: "ORA_PROD", OwnerBy: "name"}},
		owners: []OwnerCap{{Owner: "ORA_PROD", By: "name", Bytes: 40, Used: d(30), UsedOf: 40, Groups: 1, Devices: 4}},
	}
	a1, a2 := int64(5), int64(7)
	ds := []topology.CapDatastore{
		{VC: "vc01", Name: "ds-ora-01", Cluster: "DSC_ORA", Size: 10, NAA: "naa.60000970x", VMs: 3, Platform: "powermax", Array: "000120000560", Alloc: &a1},
		{VC: "vc01", Name: "ds-ora-02", Cluster: "DSC_ORA", Size: 10, VMs: 2, Platform: "powermax", Array: "000120000560", Alloc: &a2},
		{VC: "vc02", Name: "ds-na-01", Size: 20, Platform: "netapp", Array: "na-01", SVM: "svm1", Volume: "v1", LUN: "l1"},
	}
	ix := &capIndex{}
	ix.rows = append(ix.rows, poolRows(pools)...)
	ix.rows = append(ix.rows, groupRows(b)...)
	ix.rows = append(ix.rows, datastoreRows(ds, map[string]float64{"na-01\x00svm1\x00v1\x00l1": 15})...)

	find := func(q string) capFindResp {
		v, _ := url.ParseQuery(q)
		return findCap(ix, v, page0(v.Get("sort")))
	}
	byName := func(r capFindResp, name string) *CapRow {
		for i := range r.Rows {
			if r.Rows[i].Name == name {
				return &r.Rows[i]
			}
		}
		return nil
	}

	all := find("")
	if all.Total != 2+2+1+1+3+1 || all.Kinds["pool"] != 3 { // 3 pools (aggr1 only as its array na-01: its one pool), 2 arrays, 1 group, 1 owner, 3 datastores, 1 ds cluster
		t.Fatalf("total %d, kinds %v", all.Total, all.Kinds)
	}
	// Default order: soonest full first.
	if all.Rows[0].DaysLeft == nil || *all.Rows[0].DaysLeft != 20 {
		t.Fatalf("first row %+v", all.Rows[0])
	}
	arr := byName(all, "000120000560")
	if arr == nil || arr.Kind != "array" || arr.Size != 200 || *arr.Used != 90 || *arr.Free != 110 || arr.Count != 2 || *arr.DaysLeft != 20 || arr.FirstPool != "SRP_1" {
		t.Fatalf("array row %+v", arr)
	}
	if na := byName(all, "ds-na-01"); na == nil || na.Used == nil || *na.Used != 15 || na.Platform != "ontap" {
		t.Fatalf("NetApp datastore %+v", na)
	}
	if c := byName(all, "DSC_ORA"); c == nil || c.Kind != "dscluster" || c.Size != 20 || *c.Used != 12 || c.Count != 2 || c.VMs != 5 || c.Array != "000120000560" {
		t.Fatalf("ds cluster %+v", c)
	}

	// Words match across name, array, vCenter and parent; kind counts ignore the kind filter.
	r := find("q=ora+0560&kind=datastore")
	if r.Total != 2 || r.Kinds["group"] != 1 || r.Kinds["dscluster"] != 1 {
		t.Fatalf("search: total %d kinds %v", r.Total, r.Kinds)
	}
	if r := find("status=soon&warn=30"); r.Total != 2 { // SRP_1 and its array
		t.Fatalf("soon: %d", r.Total)
	}
	if r := find("status=full"); r.Total != 1 || r.Rows[0].Name != "na-01" {
		t.Fatalf("full: %+v", r.Rows) // aggr1 is na-01's only pool: listed once, as the array
	}
	if r := find("status=full&kind=pool"); r.Total != 1 || r.Rows[0].Name != "aggr1" {
		t.Fatalf("full pools: %+v", r.Rows)
	}
	if r := find("q=aggr1"); r.Total != 1 || r.Rows[0].Name != "aggr1" {
		t.Fatalf("a search that finds only the pool keeps it: %+v", r.Rows)
	}
	if r := find("parent=DSC_ORA&sort=-vms"); r.Total != 2 || r.Rows[0].Name != "ds-ora-01" {
		t.Fatalf("parent: %+v", r.Rows)
	}
	if r := find("sort=-growth&kind=pool,group"); r.Rows[0].Name != "SG_ORA_PROD" {
		t.Fatalf("growth sort: %+v", r.Rows[0])
	}

	// A plain search ranks the best name match first.
	if r := find("q=dsc_ora"); r.Rows[0].Name != "DSC_ORA" || r.Total != 3 {
		t.Fatalf("relevance: %+v", r.Rows)
	}

	o := capOverviewOf(ix, 90, capScope{})
	if o.Pools != 3 || o.Arrays != 2 || o.Total != 300 || o.Used != 185 || len(o.Soon) != 1 || o.Full != 1 || o.Shrinkers != 0 || len(o.Growers) != 1 || o.Datastores != 3 {
		t.Fatalf("overview %+v", o)
	}
}

func page0(sort string) topology.Page { return topology.Page{Limit: 500, Sort: sort} }

// Pools with no runway (too new, old numbers) are counted, so the overview
// does not read "0 pools full within 90 days at the current trend" on day one.
func TestCapOverviewNoTrend(t *testing.T) {
	d := 10.0
	ix := &capIndex{rows: []CapRow{
		{Kind: "pool", Name: "a", Size: 100, Trend: "new"},
		{Kind: "pool", Name: "b", Size: 100, Trend: "stale"},
		{Kind: "pool", Name: "c", Size: 100, DaysLeft: &d},
		{Kind: "array", Name: "x", Trend: "new"},
	}}
	if o := capOverviewOf(ix, 90, capScope{}); o.Pools != 3 || o.NoTrend != 2 || len(o.Soon) != 1 {
		t.Fatalf("overview %+v", o)
	}
}

// The overview tiles follow the list's platform, array and vCenter filters,
// and "full soon" counts every pool, not the 8 the list shows.
func TestCapOverviewFollowsFilters(t *testing.T) {
	d := 10.0
	u, f := 50.0, 20.0
	rows := []CapRow{{Kind: "array", Platform: "ontap", Array: "na1"}, {Kind: "array", Platform: "powermax", Array: "0001"}}
	for i := 0; i < 10; i++ {
		rows = append(rows, CapRow{Kind: "pool", Platform: "powermax", Array: "0001", Name: "p", Size: 100, Used: &u, Free: &f, DaysLeft: &d})
	}
	rows = append(rows, CapRow{Kind: "pool", Platform: "ontap", Array: "na1", Name: "aggr1", Size: 200, Used: &u, Free: &f},
		CapRow{Kind: "datastore", Platform: "powermax", Array: "0001", VC: "vc1", Size: 7}, CapRow{Kind: "datastore", Platform: "ontap", Array: "na1", VC: "vc2", Size: 9})
	ix := &capIndex{rows: rows}
	cases := []struct {
		name                             string
		sc                               capScope
		pools, arrays, soon, soonN, dses int
		total                            float64
	}{
		{"all", capScope{}, 11, 2, 8, 10, 2, 1200},
		{"powermax", capScope{Platform: "powermax"}, 10, 1, 8, 10, 1, 1000},
		{"ontap", capScope{Platform: "ontap"}, 1, 1, 0, 0, 1, 200},
		{"array", capScope{Array: "na1"}, 1, 1, 0, 0, 1, 200},
		{"vcenter", capScope{VC: "vc1"}, 0, 0, 0, 0, 1, 0},
	}
	for _, c := range cases {
		o := capOverviewOf(ix, 90, c.sc)
		if o.Pools != c.pools || o.Arrays != c.arrays || len(o.Soon) != c.soon || o.SoonN != c.soonN || o.Datastores != c.dses || o.Total != c.total {
			t.Errorf("%s: pools %d arrays %d soon %d/%d datastores %d total %v", c.name, o.Pools, o.Arrays, len(o.Soon), o.SoonN, o.Datastores, o.Total)
		}
	}
}
