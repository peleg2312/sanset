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

func TestPmaxSLOLine(t *testing.T) {
	for _, c := range []struct {
		level string
		rt    float64
		tone  string
	}{
		{"Diamond", 0.5, ""}, {"Diamond", 1.2, ""}, {"Diamond", 1.7, "warn"}, {"Diamond", 3.7, "crit"},
		{"Gold", 1.6, ""}, {"Gold", 2.1, "warn"}, {"Gold", 4.1, "crit"}, {"Optimized", 40, ""}, {"", 40, ""}, {"bronze", 30, "crit"},
	} {
		l := pmaxSLOLine("SG_X", c.level, c.rt)
		got := ""
		if l != nil {
			got = l.Tone
		}
		if got != c.tone {
			t.Errorf("%s %.1f ms: %q, want %q", c.level, c.rt, got, c.tone)
		}
	}
	if l := pmaxSLOLine("SG_X", "Diamond", 3.2); l == nil || !strings.Contains(l.Text, "3.2 ms") || !strings.Contains(l.Text, "about 0.6 ms") {
		t.Errorf("wording: %+v", l)
	}
	if pmaxSLOText("Optimized") != "Optimized (no response time target)" || pmaxSLOText("Gold") != "Gold (expects about 1 ms)" {
		t.Error(pmaxSLOText("Optimized"), pmaxSLOText("Gold"))
	}
}

// The director and FE port pages list the busiest devices behind them, and a
// storage group page names its service level, in the demo.
func TestPmaxDirectorDevicesDemo(t *testing.T) {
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
	rows, err := snap.Rows(context.Background(), `SELECT p.array, p.port FROM pmax_pg_ports p JOIN pmax_mviews m ON m.array = p.array AND m.pg = p.pg ORDER BY p.array, p.port LIMIT 1`)
	if err != nil || len(rows) == 0 {
		t.Fatalf("no masked port: %v", err)
	}
	a, port := rowStr(rows[0], "array"), rowStr(rows[0], "port")
	tables := func(kind string, q url.Values) (*ObjPage, map[string]ObjTable) {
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
	for _, pg := range []struct {
		kind string
		q    url.Values
	}{
		{"pmax-director", url.Values{"array": {a}, "director": {pmaxDir(port)}}},
		{"pmax-port", url.Values{"array": {a}, "port": {port}}},
	} {
		_, tb := tables(pg.kind, pg.q)
		td, ok := tb["topdevs"]
		if !ok || len(td.Rows) == 0 {
			t.Fatalf("%s: no busiest devices table (%v)", pg.kind, keysOfTables(tb))
		}
		prev := 1e18
		for _, r := range td.Rows {
			if r.Cells[1].Num == nil || *r.Cells[1].Num > prev {
				t.Fatalf("%s: not busiest first", pg.kind)
			}
			prev = *r.Cells[1].Num
			if !strings.HasPrefix(r.Cells[5].Href, "/o/pmax-sg?") {
				t.Errorf("%s: group cell %+v", pg.kind, r.Cells[5])
			}
		}
		if _, ok := tb["groups"]; !ok {
			t.Errorf("%s: groups table gone", pg.kind)
		}
	}
	// A storage group page: service level fact.
	sgs, _ := snap.Rows(context.Background(), `SELECT DISTINCT g.sg FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume WHERE v.array = ? ORDER BY g.sg LIMIT 1`, a)
	p, _ := tables("pmax-sg", url.Values{"array": {a}, "sg": {rowStr(sgs[0], "sg")}})
	found := false
	for _, f := range p.Facts {
		if f.Label == "Service level" && f.Value != "" {
			found = true
		}
	}
	if !found {
		t.Errorf("no service level fact: %+v", p.Facts)
	}
}

func keysOfTables(m map[string]ObjTable) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
