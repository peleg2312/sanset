package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestCPKind(t *testing.T) {
	for in, want := range map[string]string{
		"back_to_back_CP": "b2b", "back-to-back CP": "b2b", "back_to_back_cp": "b2b", "back-to-back CP start": "",
		"deferred_back_to_back_CP": "deferred", "deferred back-to-back CP": "deferred",
		"full_NV_log_generated_CP": "nvlog", "full NV-log generated CP": "nvlog", "nvlog_full": "nvlog",
		"nvlog replay takeover time limit CP": "other", "wafl_timer_generated_CP": "timer", "wafl_timer generated CP": "timer",
		"snapshot generated CP": "other", "total": "",
	} {
		if got := cpKind(in); got != want {
			t.Errorf("cpKind(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHeadCheck(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		used, lat, daily *float64
		state, note      string
	}{
		{f(130), f(140), f(60), "bad", "a spike"},
		{f(130), f(140), f(120), "bad", "a trend"},
		{f(130), f(70), nil, "warn", "has not bent"}, // past the utilisation, latency still flat
		{f(130), nil, nil, "bad", ""},                // latency not read: utilisation alone
		{f(90), f(80), nil, "warn", ""},
		{f(50), f(60), nil, "ok", ""},
		{nil, nil, nil, "nodata", ""},
	} {
		got := headCheck("Node CPU headroom used", "node", c.used, c.lat, c.daily)
		if got.State != c.state || !strings.Contains(got.Note, c.note) {
			t.Errorf("%v %v %v: %s %q, want %s ~%q", deref(c.used), deref(c.lat), deref(c.daily), got.State, got.Note, c.state, c.note)
		}
	}
}

func TestBuildNAPressure(t *testing.T) {
	in := naPressIn{
		cpuUsed: map[string]float64{"c1/n1": 140, "c1/n2": 40}, cpuLat: map[string]float64{"c1/n1": 1.2, "c1/n2": 0.2},
		cpuOpt: map[string]float64{"c1/n1": 0.4, "c1/n2": 0.4}, cpuDaily: map[string]float64{"c1/n1": 50},
		aggrUsed: map[string]float64{"c1/a1": 125, "c1/a2": 30}, aggrLat: map[string]float64{"c1/a1": 2, "c1/a2": 0.3},
		aggrOpt: map[string]float64{"c1/a1": 0.8, "c1/a2": 0.8}, aggrNode: map[string]string{"c1/a1": "n1"},
		cp: map[string]float64{
			"c1/n2/wafl_timer_generated_CP": 2, "c1/n2/full_NV_log_generated_CP": 10, "c1/n2/back_to_back_CP": 0, "c1/n2/deferred_back_to_back_CP": 3,
			"c1/n1/wafl_timer_generated_CP": 6,
		},
		cpNorm: map[string]float64{"c1/n2/full_NV_log_generated_CP": 2},
		cpUtil: map[string]float64{"c1/n2": 85, "c1/n1": 20}, cpUtilNorm: map[string]float64{"c1/n2": 25, "c1/n1": 20},
		nodeVMs: map[string][]int{"c1/n1": {1, 2}, "c1/n2": {3}}, aggrVMs: map[string][]int{"c1/a1": {2, 4}},
	}
	p := buildNAPressure(in)
	if p.NodesBad != 2 || p.AggrsBad != 1 || p.VMsBehind != 4 {
		t.Fatalf("bad nodes %d, aggrs %d, VMs %d", p.NodesBad, p.AggrsBad, p.VMsBehind)
	}
	n2 := p.allNodes[1]
	if n2.Node != "n2" || n2.CP == nil || n2.CP.nvState != "bad" || n2.CP.deferState != "bad" || n2.Head.State != "ok" {
		t.Errorf("n2: %+v %+v", n2, n2.CP)
	}
	if a := p.view("").Aggrs; len(a) != 1 || a[0].Aggr != "a1" || a[0].Node != "n1" || a[0].VMs != 2 {
		t.Errorf("estate aggregates: %+v", a)
	}
	if v := p.view("c1"); len(v.Nodes) != 2 || len(v.Aggrs) != 2 {
		t.Errorf("cluster view: %d nodes, %d aggregates", len(v.Nodes), len(v.Aggrs))
	}
	var ds []HealthDeduction
	naPressureDeductions(p, func(kind, name string, d HealthDeduction) { ds = append(ds, d) })
	if len(ds) != 2 || ds[0].Severity != "crit" || ds[1].Severity != "crit" {
		t.Errorf("deductions: %+v", ds)
	}
}

// TestNAPressureDemo: the demo's headroom and CP cases show in the estate list.
func TestNAPressureDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full) // the inside-the-node cases are planted at site scale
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
	var p naPressureResp
	if code := get(t, h, "/api/netapp/pressure", &p); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(p.Errors) > 0 || len(p.NotRead) > 0 {
		t.Fatalf("errors %v, not read %v", p.Errors, p.NotRead)
	}
	state := map[string]string{}
	for _, n := range p.Nodes {
		state[n.Node] = n.State
		if n.Node == "ntap-01-03" && (n.Head.State != "bad" || n.VMs == 0) {
			t.Errorf("ntap-01-03: %+v", n)
		}
	}
	for _, n := range []string{"ntap-01-03", "ntap-01-15", "ntap-01-25", "ntap-01-26", "ntap-01-27"} {
		if state[n] != "bad" {
			t.Errorf("node %s: %q, want bad (nodes %+v)", n, state[n], p.Nodes)
		}
	}
	aggr := false
	for _, a := range p.Aggrs {
		aggr = aggr || strings.HasPrefix(a.Aggr, "aggr2_") && a.State == "bad" && strings.Contains(a.Head.Note, "trend")
	}
	if !aggr {
		t.Errorf("no aggr2_* past its optimal point all day: %+v", p.Aggrs)
	}
	var c naPressureResp
	get(t, h, "/api/netapp/pressure?cluster=ntap-01", &c)
	if len(c.Nodes) < len(p.Nodes) || len(c.Aggrs) <= len(p.Aggrs) {
		t.Errorf("cluster view: %d nodes, %d aggregates", len(c.Nodes), len(c.Aggrs))
	}
}
