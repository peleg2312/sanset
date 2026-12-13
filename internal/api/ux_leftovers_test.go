package api

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// UX audit leftovers (2026-12-11), round 4.

// F110: Reclaim names the storage groups masked to no host with the same set
// and numbers as Capacity › Owners' "Not in use".
func TestReclaimNoHostMatchesOwners(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 24, VMs: 200})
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
	var sum capSummary
	if code := get(t, h, "/api/capacity/summary", &sum); code != 200 {
		t.Fatalf("capacity summary: %d", code)
	}
	if sum.NotInUse.Devices == 0 {
		t.Fatal("the demo has no storage group that no host uses")
	}
	var rc reclaimResp
	if code := get(t, h, "/api/reclaim", &rc); code != 200 {
		t.Fatalf("reclaim: %d", code)
	}
	if rc.NoHost == nil {
		t.Fatal("reclaim has no masked-to-no-host line")
	}
	if rc.NoHost.Devices != sum.NotInUse.Devices || rc.NoHost.Bytes != sum.NotInUse.Bytes || rc.NoHost.Groups != sum.NotInUse.Groups {
		t.Errorf("reclaim %d devices, %d B in %d groups; owners %d devices, %d B in %d groups",
			rc.NoHost.Devices, rc.NoHost.Bytes, rc.NoHost.Groups, sum.NotInUse.Devices, sum.NotInUse.Bytes, sum.NotInUse.Groups)
	}
	// A where filter is one array's list: the estate-wide line is left out.
	var one reclaimResp
	get(t, h, "/api/reclaim?where=nowhere", &one)
	if one.NoHost != nil {
		t.Error("reclaim?where= carries the estate-wide line")
	}
}

// leftoverDemo is a small demo estate with its fake metrics behind the API.
func leftoverDemo(t *testing.T) (http.Handler, *topology.Snapshot) {
	t.Helper()
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 24, VMs: 200})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e, NoBaselines: true})
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	snap, err := topology.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { snap.Close() })
	return (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler(), snap
}

func objCol(tb ObjTable, key string) int {
	for i, c := range tb.Cols {
		if c.Key == key {
			return i
		}
	}
	return -1
}

func objTableOf(p ObjPage, key string) (ObjTable, bool) {
	for _, tb := range p.Tables {
		if tb.Key == key {
			return tb, true
		}
	}
	return ObjTable{}, false
}

// F68: the array-load page has one row per NetApp FC port, its LIFs nested
// under it (a busy port was listed twice), and the port's IOPS are its LIFs'.
// F60: the aggregate's and the SVM's volumes are slowest first; "Rose at" only
// when a volume rose.
func TestLeftoverNetAppTables(t *testing.T) {
	h, snap := leftoverDemo(t)
	r, err := snap.Rows(context.Background(), `SELECT cluster, aggr, svm FROM ontap_volumes WHERE COALESCE(aggr,'') <> '' GROUP BY cluster, aggr ORDER BY cluster = 'ntap-01' DESC, count(*) DESC LIMIT 1`)
	if err != nil || len(r) == 0 {
		t.Fatalf("no NetApp aggregate: %v", err)
	}
	cluster, aggr, svm := rowStr(r[0], "cluster"), rowStr(r[0], "aggr"), rowStr(r[0], "svm")

	var al ObjPage
	if code := get(t, h, "/api/obj/array-load?platform=ontap&array="+url.QueryEscape(cluster), &al); code != 200 {
		t.Fatalf("array-load: %d", code)
	}
	pt, ok := objTableOf(al, "ports")
	if !ok {
		t.Fatal("array-load has no ports table")
	}
	ki, ii := objCol(pt, "kind"), objCol(pt, "iops")
	nested := 0
	for _, row := range pt.Rows {
		if row.Cells[ki].Text == "NetApp FC LIF" {
			t.Errorf("LIF %s has a row of its own", row.Cells[objCol(pt, "port")].Text)
		}
		if len(row.Sub) == 0 {
			continue
		}
		nested++
		var sum float64
		for _, s := range row.Sub {
			if n := s.Cells[ii].Num; n != nil {
				sum += *n
			}
		}
		if n := row.Cells[ii].Num; n == nil || math.Abs(*n-sum) > 0.01*max(1, sum) {
			t.Errorf("port %s: IOPS %v, its LIFs %v", row.Cells[objCol(pt, "port")].Text, n, sum)
		}
	}
	if nested == 0 {
		t.Errorf("no NetApp FC port of %s holds its LIFs: %d rows", cluster, len(pt.Rows))
	}

	for _, u := range []string{
		"/api/obj/netapp-aggr?cluster=" + url.QueryEscape(cluster) + "&aggr=" + url.QueryEscape(aggr),
		"/api/obj/netapp-svm?cluster=" + url.QueryEscape(cluster) + "&svm=" + url.QueryEscape(svm),
	} {
		var p ObjPage
		if code := get(t, h, u, &p); code != 200 {
			t.Fatalf("%s: %d", u, code)
		}
		vt, ok := objTableOf(p, "volumes")
		if !ok {
			t.Fatalf("%s: no volumes table", u)
		}
		li := objCol(vt, "lat")
		prev, seen := math.Inf(1), 0
		for _, row := range vt.Rows {
			n := row.Cells[li].Num
			if n == nil {
				prev = math.Inf(-1)
				continue
			}
			seen++
			if *n > prev {
				t.Errorf("%s: volume latency %v after %v: not slowest first", u, *n, prev)
				break
			}
			prev = *n
		}
		if seen == 0 {
			t.Errorf("%s: no volume latency", u)
		}
		if ri := objCol(vt, "rose"); ri >= 0 {
			any := false
			for _, row := range vt.Rows {
				any = any || row.Cells[ri].Text != ""
			}
			if !any {
				t.Errorf("%s: an empty Rose at column", u)
			}
		}
	}
}

// F136: Top ports counts against the fabric pages' one port universe
// (physical switch ports) and keeps port-channels apart.
func TestTopPortsUniverse(t *testing.T) {
	set := &topSet{Ports: []TopPort{
		{Switch: "a", Fabric: "A", Port: "fc1/1", Kind: "host", Util: 0.5},
		{Switch: "a", Fabric: "A", Port: "fc1/2", Kind: "host"}, // nothing read: a port all the same
		{Switch: "a", Fabric: "A", Port: "port-channel1", Kind: "isl", Util: 0.4},
		{Switch: "b", Fabric: "B", Port: "fc1/1", Kind: "storage", Util: 0.2},
	}}
	v := topView(set, "load", "all", "24h", "", "", "", nil, 50)
	if v.SwitchPorts != 3 || v.Channels != 1 || v.Total != 3 {
		t.Errorf("switch ports %d, channels %d, total %d: want 3, 1, 3", v.SwitchPorts, v.Channels, v.Total)
	}
	if v := topView(set, "load", "all", "24h", "B", "", "", nil, 50); v.SwitchPorts != 1 || v.Channels != 0 {
		t.Errorf("fabric B: switch ports %d, channels %d: want 1, 0", v.SwitchPorts, v.Channels)
	}
}
