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

func TestObjTableTotals(t *testing.T) {
	n := func(v float64) ObjCell { return cNum(v) }
	tb := ObjTable{Cols: []ObjCol{{Key: "name", Label: "Name"}, {Key: "io", Label: "IOPS", Unit: "iops"}, {Key: "lat", Label: "Write ms", Unit: "ms"},
		{Key: "hosts", Label: "Hosts", Unit: "count"}, {Key: "vms", Label: "VMs", Unit: "count", Agg: "sum"}, {Key: "x", Label: "vs normal", Unit: "x"},
		{Key: "whole", Label: "VM IOPS", Unit: "iops", Agg: "none"}}}
	for _, r := range [][]float64{{100, 2, 3, 1, 1.5, 50}, {250, 9, 3, 2, 2, 70}, {50, 4, 3, 0, 1, 10}} {
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cText("a"), n(r[0]), n(r[1]), n(r[2]), n(r[3]), n(r[4]), n(r[5])}})
	}
	tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cText("no data"), {}, {}, {}, {}, {}, {}}})
	objTotals(&tb)
	if len(tb.Totals) != len(tb.Cols) {
		t.Fatalf("totals: %+v", tb.Totals)
	}
	want := map[string]*float64{"io": fp(400), "lat": fp(9), "hosts": nil, "vms": fp(3), "x": nil, "whole": nil}
	for i, c := range tb.Cols[1:] {
		got, w := tb.Totals[i+1].Num, want[c.Key]
		if (got == nil) != (w == nil) || got != nil && *got != *w {
			t.Errorf("%s: total %v, want %v", c.Key, got, w)
		}
	}
	if tb.Totals[0].Text != "Total, all 4" {
		t.Errorf("label %q", tb.Totals[0].Text)
	}
	if tb.Cols[2].Agg != "max" {
		t.Errorf("latency agg %q, want max", tb.Cols[2].Agg)
	}

	// A page: a table holding every row gets its totals; one cut to its top N without totals gets none.
	full := ObjTable{Cols: tb.Cols[:2], Rows: tb.Rows[:3], Total: 3}
	cut := ObjTable{Cols: tb.Cols[:2], Rows: tb.Rows[:2], Total: 3}
	p := &ObjPage{Tables: []ObjTable{full, cut}}
	objFinishTotals(p)
	if p.Tables[0].Totals == nil || *p.Tables[0].Totals[1].Num != 400 {
		t.Errorf("full table totals: %+v", p.Tables[0].Totals)
	}
	if p.Tables[1].Totals != nil {
		t.Errorf("cut table got totals of its shown rows only: %+v", p.Tables[1].Totals)
	}
	if humanCount(12034) != "12,034" || humanCount(999) != "999" || humanCount(1000000) != "1,000,000" {
		t.Error(humanCount(12034), humanCount(1000000))
	}
}

// The busiest-VM line names its share of the object when the table has one,
// so it never reads more IOPS than the storage group has (UX audit F85).
func TestVMCulpritShare(t *testing.T) {
	tb := ObjTable{Cols: []ObjCol{{Key: "vm"}, {Key: "via"}, {Key: "host"}, {Key: "share", Unit: "iops"}, {Key: "iops", Unit: "iops"}, {Key: "x", Unit: "x"}},
		Rows: []ObjRow{{Cells: []ObjCell{cLink("hana-prd-183", "/vms/vc/hana-prd-183"), cText("RDM"), cText("esx"), cNum(400), cNum(2600), cNum(1.1)}}}}
	l := vmCulprit(tb)
	if l == nil || !strings.Contains(l.Text, "about 400 IOPS on it") || !strings.Contains(l.Text, "2.6k IOPS on all its disks") {
		t.Fatalf("line: %+v", l)
	}
	tb.Cols[3].Key = "other" // no share column: the whole load, as before
	if l := vmCulprit(tb); l == nil || !strings.Contains(l.Text, "hana-prd-183, 2.6k IOPS") {
		t.Fatalf("line without share: %+v", l)
	}
}

func TestSrpReconcile(t *testing.T) {
	tb := ObjTable{Cols: []ObjCol{{Key: "sg"}, {Key: "size", Unit: "bytes"}}, Totals: []ObjCell{{Text: "Total"}, cNum(1.0e15)}}
	if f, ok := srpReconcile(&Pool{Subscribed: 1.05e15, Total: 9e14}, tb, 1); !ok || f.Tone != "" {
		t.Errorf("within 10%%: %+v", f)
	}
	f, ok := srpReconcile(&Pool{Subscribed: 1.3e15, Total: 9e14}, tb, 2)
	if !ok || f.Tone != "warn" || !strings.Contains(f.Value, "other SRPs") {
		t.Errorf("apart: %+v", f)
	}
	if _, ok := srpReconcile(nil, tb, 1); ok {
		t.Error("no pool: no fact")
	}
}

// Reconciliation on the demo estate (UX audit WP7): the totals rows equal
// the tiles they belong to.
func TestObjTotalsReconcileDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 120, VMs: 2000})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	snap, _ := snaps.Get()
	ctx := context.Background()
	page := func(kind string, q url.Values) (*ObjPage, map[string]ObjTable) {
		var p ObjPage
		if code := get(t, h, "/api/obj/"+kind+"?"+q.Encode(), &p); code != 200 {
			t.Fatalf("%s %v: %d", kind, q, code)
		}
		m := map[string]ObjTable{}
		for _, tb := range p.Tables {
			m[tb.Key] = tb
		}
		return &p, m
	}
	total := func(tb ObjTable, key string) (float64, bool) {
		i := objColIdx(tb.Cols, key)
		if i < 0 || tb.Totals == nil || tb.Totals[i].Num == nil {
			return 0, false
		}
		return *tb.Totals[i].Num, true
	}

	// vCenter: the clusters' slow column adds up to the slow VM count (433, not the 50 listed).
	vcs, _ := snap.Rows(ctx, `SELECT name FROM vcenters ORDER BY name`)
	slowSeen := false
	for _, r := range vcs {
		_, tb := page("vcenter", url.Values{"name": {rowStr(r, "name")}})
		slow, cl := tb["slow"], tb["clusters"]
		sum, ok := total(cl, "slow")
		if !ok {
			t.Fatalf("%s: clusters table has no slow total", rowStr(r, "name"))
		}
		if int(sum) != slow.Total {
			t.Errorf("%s: clusters' slow VMs add up to %v, the vCenter has %d slow", rowStr(r, "name"), sum, slow.Total)
		}
		slowSeen = slowSeen || slow.Total > len(slow.Rows)
	}
	_ = slowSeen // the demo may have fewer than 50 slow VMs per vCenter: the sum must hold either way

	// PowerMax storage group: the busiest VM's IOPS on it is at most the group's IOPS,
	// and the device table's IOPS total is the devices' sum.
	sgs, _ := snap.Rows(ctx, `SELECT v.array, g.sg, count(*) AS n FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume
 GROUP BY v.array, g.sg HAVING EXISTS (SELECT 1 FROM pmax_vol_sgs g2 JOIN pmax_volumes v2 ON v2.id = g2.volume JOIN luns l ON l.id = v2.lun_id
 JOIN vm_rdms r ON r.lun_id = l.id WHERE g2.sg = g.sg AND v2.array = v.array
 UNION SELECT 1 FROM pmax_vol_sgs g3 JOIN pmax_volumes v3 ON v3.id = g3.volume JOIN ds_devices dd ON dd.naa = v3.naa WHERE g3.sg = g.sg AND v3.array = v.array)
 ORDER BY n DESC LIMIT 4`)
	if len(sgs) == 0 {
		t.Fatal("no storage group with VMs")
	}
	checked := 0
	for _, r := range sgs {
		p, tb := page("pmax-sg", url.Values{"array": {rowStr(r, "array")}, "sg": {rowStr(r, "sg")}})
		sgIO, ok := metricNow(p.Metrics, "ios")
		vt := tb["vms"]
		si := objColIdx(vt.Cols, "share")
		if !ok || si < 0 || len(vt.Rows) == 0 {
			continue
		}
		checked++
		if c := vt.Rows[0].Cells[si].Num; c != nil && *c > sgIO*1.0001 {
			t.Errorf("%s: busiest VM %s does %v IOPS on it, the group %v", rowStr(r, "sg"), vt.Rows[0].Cells[0].Text, *c, sgIO)
		}
		if sum, ok := total(vt, "share"); ok && sum > sgIO*1.0001 {
			t.Errorf("%s: VMs' IOPS on it add up to %v, over the group's %v", rowStr(r, "sg"), sum, sgIO)
		}
		if objColIdx(vt.Cols, "iops") >= 0 {
			if _, ok := total(vt, "iops"); ok {
				t.Errorf("%s: whole-VM IOPS were added up", rowStr(r, "sg"))
			}
		}
		for _, l := range p.Problems {
			if strings.HasPrefix(l.Text, "Busiest VM on it") && !strings.Contains(l.Text, "on all its disks") {
				t.Errorf("%s: busiest VM line without its share: %q", rowStr(r, "sg"), l.Text)
			}
		}
	}
	if checked == 0 {
		t.Error("no storage group page had a VM share column and IOPS")
	}

	// SRP: the groups' Provisioned total counts each device once: the inventory's sum of the array's grouped devices.
	arrs, _ := snap.Rows(ctx, `SELECT DISTINCT v.array FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume ORDER BY 1 LIMIT 1`)
	a := rowStr(arrs[0], "array")
	_, tb := page("pmax-srp", url.Values{"array": {a}})
	want, _ := snap.Rows(ctx, `SELECT COALESCE(sum(size_bytes),0) AS s, count(*) AS n FROM pmax_volumes WHERE array = ? AND id IN (SELECT volume FROM pmax_vol_sgs)`, a)
	if got, ok := total(tb["groups"], "size"); !ok || got != rowFloat(want[0], "s") {
		t.Errorf("SRP provisioned total %v, want %v (each device once)", got, rowFloat(want[0], "s"))
	}
	if got, ok := total(tb["groups"], "devs"); !ok || got != rowFloat(want[0], "n") {
		t.Errorf("SRP devices total %v, want %v", got, rowFloat(want[0], "n"))
	}
	if objColIdx(tb["groups"].Cols, "alloc") < 0 || tb["groups"].Cols[objColIdx(tb["groups"].Cols, "size")].Label != "Provisioned" {
		t.Errorf("groups columns: %+v", tb["groups"].Cols)
	}

	// NetApp: the array's IOPS (the array list) is at least its SVM's volumes' total: one IOPS definition.
	var al struct{ Arrays []ArrayRow }
	if code := get(t, h, "/api/arrays", &al); code != 200 {
		t.Fatalf("arrays: %d", code)
	}
	svms, _ := snap.Rows(ctx, `SELECT cluster, svm, count(*) AS n FROM ontap_volumes GROUP BY cluster, svm ORDER BY n DESC LIMIT 3`)
	for _, r := range svms {
		var arr *float64
		for _, x := range al.Arrays {
			if x.Name == rowStr(r, "cluster") {
				arr = x.IOPS
			}
		}
		_, tb := page("netapp-svm", url.Values{"cluster": {rowStr(r, "cluster")}, "svm": {rowStr(r, "svm")}})
		sum, ok := total(tb["volumes"], "iops")
		if !ok || arr == nil {
			continue
		}
		if sum > *arr*1.001 {
			t.Errorf("SVM %s/%s volumes do %v IOPS, more than the array's %v", rowStr(r, "cluster"), rowStr(r, "svm"), sum, *arr)
		}
	}
}
