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

// TestDemoLUNStats: every platform's LUN has its own numbers (NetApp LUN,
// PowerFlex volume, PowerMax device), the LUN list sorts by them, and a
// PowerMax device without its own numbers falls back to its group's.
func TestDemoLUNStats(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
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
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	var all listResp[topology.LUNRow]
	if code := get(t, h, "/api/luns?sort=naa&offset=0&limit=500", &all); code != 200 {
		t.Fatalf("luns: %d", code)
	}
	pick := map[string]string{}
	for _, r := range all.Rows {
		switch {
		case r.Array != "" && r.Group != "" && pick["powermax"] == "":
			pick["powermax"] = r.NAA
		case r.Array == "" && r.System != "" && strings.Count(r.Volume, "/") == 2 && pick["netapp"] == "":
			pick["netapp"] = r.NAA
		case r.Array == "" && r.System != "" && !strings.Contains(r.Volume, "/") && pick["powerflex"] == "":
			pick["powerflex"] = r.NAA
		}
	}
	for _, p := range []string{"netapp", "powerflex"} {
		if pick[p] == "" {
			var rs listResp[topology.LUNRow]
			get(t, h, "/api/luns?sort=naa&offset=0&limit=500&q="+url.QueryEscape(map[string]string{"netapp": "/", "powerflex": "ocp"}[p]), &rs)
			for _, r := range rs.Rows {
				if r.Array == "" && r.System != "" && (p == "netapp") == (strings.Count(r.Volume, "/") == 2) {
					pick[p] = r.NAA
					break
				}
			}
		}
	}
	q := url.Values{}
	for _, n := range pick {
		q.Add("l", n)
	}
	var st map[string]VMStat
	if code := get(t, h, "/api/lunstats?"+q.Encode(), &st); code != 200 {
		t.Fatalf("lunstats: %d", code)
	}
	for p, n := range pick {
		s, ok := st[n]
		if !ok || s.Scope != "lun" || s.Write == nil || s.IOPS == nil || len(s.Spark) == 0 {
			t.Errorf("%s %s: %+v", p, n, s)
		}
	}
	if pick["powermax"] == "" || pick["netapp"] == "" {
		t.Errorf("demo LUNs found: %v", pick)
	}

	// Sorted by write latency, slowest first: the first rows are each slower
	// than the next by their own numbers.
	var top listResp[topology.LUNRow]
	if code := get(t, h, "/api/luns?sort=-lat&offset=0&limit=20", &top); code != 200 {
		t.Fatalf("luns -lat: %d", code)
	}
	q = url.Values{}
	for _, r := range top.Rows {
		q.Add("l", r.NAA)
	}
	st = nil
	get(t, h, "/api/lunstats?"+q.Encode(), &st)
	prev := 1e9
	for i, r := range top.Rows {
		s := st[r.NAA]
		if s.Write == nil {
			t.Fatalf("row %d %s: no write latency", i, r.NAA)
		}
		if *s.Write > prev*1.05 { // 15-minute averages read twice; small drift allowed
			t.Errorf("row %d %s: %.2f ms after %.2f ms", i, r.NAA, *s.Write, prev)
		}
		prev = *s.Write
	}
}
