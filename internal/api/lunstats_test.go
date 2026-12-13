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
	t.Cleanup(snaps.Close)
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
		if s.Bps == nil || *s.Bps <= 0 {
			t.Errorf("%s %s: no throughput: %+v", p, n, s)
		}
		// NetApp and PowerFlex split reads and writes; a PowerMax device has a total only.
		if split := p != "powermax"; split != (s.ReadIOPS != nil && s.WriteIOPS != nil) || split != (s.ReadBps != nil && s.WriteBps != nil) {
			t.Errorf("%s %s: read/write split: %+v", p, n, s)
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

	// Sorted by throughput, biggest first.
	var mb listResp[topology.LUNRow]
	if code := get(t, h, "/api/luns?sort=-mbps&offset=0&limit=20", &mb); code != 200 || len(mb.Rows) < 2 {
		t.Fatalf("luns -mbps: %d, %d rows", code, len(mb.Rows))
	}
	q = url.Values{}
	for _, r := range mb.Rows {
		q.Add("l", r.NAA)
	}
	st = nil
	get(t, h, "/api/lunstats?"+q.Encode(), &st)
	prev = 1e18
	for i, r := range mb.Rows {
		s := st[r.NAA]
		if s.Bps == nil {
			continue // a LUN with no number is listed last
		}
		if *s.Bps > prev*1.1 {
			t.Errorf("row %d %s: %.0f B/s after %.0f B/s", i, r.NAA, *s.Bps, prev)
		}
		prev = *s.Bps
	}

	// The LUN page's load block: its own numbers with the source named, and the VM sum.
	for p, n := range pick {
		var ld LunLoad
		if code := get(t, h, "/api/luns/"+n+"/load?range=6h", &ld); code != 200 || ld.Source == "" || ld.IOPS == nil || ld.IOPS.Now == nil || ld.Bps == nil || len(ld.Series["bps"]) == 0 {
			t.Errorf("%s load: %d %+v", p, code, ld)
		}
	}
}

// TestLoadSpec: which numbers each platform's LUN has, and none made up.
func TestLoadSpec(t *testing.T) {
	pm := &topology.LUNDetail{PowerMax: &topology.PMVolume{Array: "A1", Device: "00ABC", StorageGroups: []string{"sg1"}}}
	cases := []struct {
		name                   string
		d                      *topology.LUNDetail
		dev                    bool
		ok                     bool
		source, scope          string
		split                  bool // read and write IOPS
		bytesSplit, bytesTotal bool
	}{
		{"powermax device", pm, true, true, "Unisphere", "lun", false, false, true},
		{"powermax group", pm, false, true, "Unisphere", "group", true, false, true},
		{"powerflex", &topology.LUNDetail{PowerFlex: &topology.PFVolume{System: "pf1", Name: "v1"}}, false, true, "PowerFlex", "lun", true, true, false},              // total = read + write in Go
		{"netapp lun", &topology.LUNDetail{NetApp: &topology.NALUN{Cluster: "c", SVM: "s", Volume: "v", LUN: "l"}}, false, true, "Harvest", "lun", true, true, false}, // total = read + write in Go
		{"netapp volume only", &topology.LUNDetail{NetApp: &topology.NALUN{Cluster: "c", SVM: "s", Volume: "v"}}, false, false, "", "", false, false, false},
		{"no array", &topology.LUNDetail{}, false, false, "", "", false, false, false},
	}
	for _, c := range cases {
		sp, ok := loadSpecOf(c.d, c.dev)
		if ok != c.ok || sp.Source != c.source || sp.Scope != c.scope {
			t.Errorf("%s: %v %+v", c.name, ok, sp)
			continue
		}
		if (sp.rIOPS != nil && sp.wIOPS != nil) != c.split || (sp.rBps != nil && sp.wBps != nil) != c.bytesSplit || (sp.bps != nil) != c.bytesTotal {
			t.Errorf("%s: split %v/%v total %v", c.name, sp.rIOPS != nil, sp.rBps != nil, sp.bps != nil)
		}
	}
	// PowerMax MB/s is binary megabytes, scaled to bytes in Go (a store that
	// ignores PromQL arithmetic showed "190 B/s" at 24k IOPS).
	sp, _ := loadSpecOf(pm, true)
	if sp.bpsScale != 1<<20 {
		t.Errorf("powermax MB/s not scaled to bytes: %v", sp.bpsScale)
	}
}

func TestSumScaledPtr(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	if sumPtr(nil, nil) != nil || scaled(nil, 5) != nil {
		t.Error("unknown became a number")
	}
	if v := sumPtr(f(2), nil); v == nil || *v != 2 {
		t.Error("one side")
	}
	if v := sumPtr(f(2), f(3)); *v != 5 {
		t.Error("sum")
	}
	if v := scaled(f(2), 1<<20); *v != 2<<20 {
		t.Error("scale")
	}
}
