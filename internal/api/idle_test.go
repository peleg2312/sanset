package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestIdleVerdict(t *testing.T) {
	for _, c := range []struct {
		name         string
		peak         float64
		hasPeak, old bool
		want         string
	}{
		{"no series", 0, false, false, "nodata"},
		{"busy", 250, true, true, "busy"},
		{"just over the floor", idleFloor, true, true, "busy"},
		{"idle a month", 0.2, true, true, "idle"},
		{"idle but new", 0, true, false, "young"},
		{"busy and new", 40, true, false, "busy"},
	} {
		if got := idleVerdict(c.peak, c.hasPeak, c.old); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestIdleQueries(t *testing.T) {
	q := idleQueries()
	if !strings.Contains(q["pm.peak"], "max_over_time(sanset_powermax_storage_group_host_ios[30d])") {
		t.Errorf("peak: %s", q["pm.peak"])
	}
	// Age is checked on the day before the window starts.
	for _, k := range []string{"pm.old", "pf.old", "na.old", "nv.old"} {
		if !strings.Contains(q[k], "count_over_time(") || !strings.Contains(q[k], "[1d] offset 29d") {
			t.Errorf("%s: %s", k, q[k])
		}
	}
}

func TestSortIdle(t *testing.T) {
	u := func(v float64) *float64 { return &v }
	rows := []IdleItem{
		{Array: "a", Name: "b", SizeBytes: 10, VMs: 2},
		{Array: "a", Name: "a", SizeBytes: 30, UsedBytes: u(5)},
		{Array: "b", Name: "c", SizeBytes: 20, UsedBytes: u(9)},
	}
	for _, c := range []struct{ sort, want string }{
		{"", "acb"}, {"size", "bca"}, {"name", "abc"}, {"-vms", "bac"}, {"-used", "cab"}, {"used", "acb"},
	} {
		r := append([]IdleItem(nil), rows...)
		sortIdle(r, c.sort)
		got := r[0].Name + r[1].Name + r[2].Name
		if got != c.want {
			t.Errorf("sort %q: %s, want %s", c.sort, got, c.want)
		}
	}
}

// fakeVM answers instant queries with canned series, picked by a piece of the query.
type fakeVM map[string][]map[string]string // query part -> series labels (+ "value")

func (f fakeVM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.FormValue("query")
	type res struct {
		Metric map[string]string `json:"metric"`
		Values [][2]any          `json:"values"`
	}
	out := []res{}
	for part, ser := range f {
		if !strings.Contains(q, part) {
			continue
		}
		for _, s := range ser {
			l := map[string]string{}
			for k, v := range s {
				if k != "value" {
					l[k] = v
				}
			}
			out = append(out, res{l, [][2]any{{r.FormValue("end"), s["value"]}}})
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": out}})
}

// The idle list from a fixture topology and canned metrics: idle, busy,
// too new, no numbers, a cascaded child, a written-nothing group and NetApp.
func TestLoadIdle(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const arr = "000120000001"
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: arr, Volumes: []unisphere.Volume{
		{ID: "00032", NAA: "naa.60000970000120000001533030303032", SizeBytes: 512 << 30, SGs: []string{"SG_DB01", "SG_DB01_PARENT"}},
		{ID: "00040", SizeBytes: 1 << 40, SGs: []string{"SG_BUSY"}},
		{ID: "00041", SizeBytes: 1 << 40, SGs: []string{"SG_NEW"}},
		{ID: "00042", SizeBytes: 1 << 40, SGs: []string{"SG_NOMETRIC"}},
		{ID: "00043", SizeBytes: 1 << 40, SGs: []string{"SG_EMPTY"}},
	}}}}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	sg := func(id, v string) map[string]string { return map[string]string{"array": arr, "id": id, "value": v} }
	lun := func(l, v string) map[string]string {
		return map[string]string{"cluster": "na1", "svm": "svm1", "volume": "vol_" + l, "lun": l, "value": v}
	}
	vol := func(n, typ, v string) map[string]string {
		return map[string]string{"cluster": "na1", "svm": "svm1", "volume": n, "type": typ, "value": v}
	}
	vm := httptest.NewServer(fakeVM{
		"max_over_time(sanset_powermax_storage_group_host_ios":   {sg("SG_DB01", "0"), sg("SG_DB01_PARENT", "0"), sg("SG_BUSY", "800"), sg("SG_NEW", "0"), sg("SG_EMPTY", "0")},
		"count_over_time(sanset_powermax_storage_group_host_ios": {sg("SG_DB01", "288"), sg("SG_DB01_PARENT", "288"), sg("SG_BUSY", "288"), sg("SG_EMPTY", "288")},
		"last_over_time(sanset_powermax_storage_group_host_ios":  {{"array": arr, "value": "5"}}, // the array still reports
		"allocated_capacity":               {sg("SG_DB01", "100"), sg("SG_DB01_PARENT", "100"), sg("SG_EMPTY", "0")},
		"max_over_time(lun_total_ops":      {lun("old", "0.3"), lun("hot", "90")},
		"count_over_time(lun_total_ops":    {lun("old", "288"), lun("hot", "288")},
		"lun_size[":                        {lun("old", "1099511627776"), lun("hot", "1099511627776")},
		"lun_labels":                       {{"cluster": "na1", "svm": "svm1", "volume": "vol_old", "lun": "old", "serial_hex": "80ABCDEF0123456789ABCDEF", "value": "1"}},
		"max_over_time(volume_total_ops":   {vol("nas1", "", "0"), vol("dr1", "", "0"), vol("svm1_root", "", "0"), vol("vol_old", "", "0")},
		"count_over_time(volume_total_ops": {vol("nas1", "", "288"), vol("dr1", "", "288"), vol("svm1_root", "", "288"), vol("vol_old", "", "288")},
		"volume_size[":                     {vol("nas1", "", "2e12"), vol("dr1", "", "2e12"), vol("svm1_root", "", "1e9"), vol("vol_old", "", "1.2e12")},
		"volume_labels":                    {vol("nas1", "rw", "1"), vol("dr1", "dp", "1")},
		"last_over_time(lun_total_ops":     {{"cluster": "na1", "value": "2"}}, // na1 still measured (naMeasured)
		"last_over_time(volume_total_ops":  {{"cluster": "na1", "value": "4"}},
	})
	defer vm.Close()
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var r idleResp
	if code := get(t, h, "/api/reclaim/idle?limit=50", &r); code != 200 {
		t.Fatalf("code %d", code)
	}
	got := map[string]IdleItem{}
	for _, it := range r.Rows {
		got[it.Name] = it
	}
	if len(r.Rows) != 3 || r.Total != 3 {
		t.Errorf("rows %+v", r.Rows)
	}
	// The parent has the same one device: one row, the child named in it.
	db, ok := got["SG_DB01"]
	if !ok {
		db = got["SG_DB01_PARENT"]
	}
	if db.Devices != 1 || db.Ref != "naa.60000970000120000001533030303032" || db.VMs == 0 || db.UsedBytes == nil || *db.UsedBytes != 100<<30 ||
		!strings.Contains(db.Note, "Includes child group") || !strings.Contains(db.Note, "VM") {
		t.Errorf("SG_DB01 %+v", db)
	}
	if l := got["old"]; l.Platform != "netapp" || l.Ref != "naa.600a098080abcdef0123456789abcdef" || l.Where != "svm1 / vol_old" {
		t.Errorf("NetApp LUN %+v", l)
	}
	if v := got["nas1"]; v.Kind != "volume" || v.SizeBytes != 2e12 {
		t.Errorf("NetApp volume %+v", v)
	}
	if r.Young["powermax"] != 1 || r.NoData["powermax"] != 1 || r.Days != 30 || r.FloorIOPS != 1 {
		t.Errorf("young %v nodata %v", r.Young, r.NoData)
	}
	// Unisphere stopped reading this array (no number in the last 2 h): its groups are "no numbers", not idle.
	vm2 := httptest.NewServer(fakeVM{
		"max_over_time(sanset_powermax_storage_group_host_ios":   {sg("SG_DB01", "0"), sg("SG_DB01_PARENT", "0")},
		"count_over_time(sanset_powermax_storage_group_host_ios": {sg("SG_DB01", "288"), sg("SG_DB01_PARENT", "288")},
	})
	defer vm2.Close()
	var stale idleResp
	if get(t, (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm2.URL}}).Handler(), "/api/reclaim/idle?platform=powermax", &stale); stale.Total != 0 || stale.NoData["powermax"] == 0 {
		t.Errorf("array no longer read: rows %d nodata %v", stale.Total, stale.NoData)
	}
	var f idleResp
	if get(t, h, "/api/reclaim/idle?platform=netapp&q=nas", &f); f.Total != 1 || f.Rows[0].Name != "nas1" {
		t.Errorf("filtered %+v", f)
	}
	if get(t, h, "/api/reclaim/idle?offset=2&limit=5", &f); len(f.Rows) != 1 || f.Total != 3 {
		t.Errorf("page 2 %+v", f)
	}
}
