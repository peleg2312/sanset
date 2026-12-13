package api

import (
	"context"
	"math"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestRobustNormal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		v         []float64
		med, sprd float64
	}{
		{"one odd week", []float64{100, 102, 98, 900}, 101, 1.4826 * 2},
		{"all equal", []float64{50, 50, 50}, 50, 0},
		{"most equal", []float64{0, 0, 0, 40}, 0, 1.2533 * 10},
		{"two weeks", []float64{10, 30}, 20, 1.4826 * 10},
	} {
		m, s := robustNormal(tc.v)
		if math.Abs(m-tc.med) > 1e-9 || math.Abs(s-tc.sprd) > 1e-9 {
			t.Errorf("%s: %v %v, want %v %v", tc.name, m, s, tc.med, tc.sprd)
		}
	}
}

func TestPortJudge(t *testing.T) {
	rx, crc, util := portFams[0], portFams[3], portFams[2]
	for _, tc := range []struct {
		name string
		f    portFam
		now  float64
		n    portNormal
		dir  string
	}{
		{"4x traffic", rx, 400e6, portNormal{Median: 100e6, Spread: 10e6}, "high"},
		{"1.5x traffic: not off", rx, 150e6, portNormal{Median: 100e6, Spread: 5e6}, ""},
		{"wide normal: not off", rx, 300e6, portNormal{Median: 100e6, Spread: 90e6}, ""},
		{"tiny port under floor", rx, 8e6, portNormal{Median: 1e6, Spread: 0.1e6}, ""},
		{"traffic gone", rx, 10e6, portNormal{Median: 400e6, Spread: 20e6}, "low"},
		{"half traffic: not off", rx, 200e6, portNormal{Median: 400e6, Spread: 20e6}, ""},
		{"crc from none", crc, 120, portNormal{}, "high"},
		{"crc a few", crc, 6, portNormal{}, ""},
		{"crc as usual", crc, 120, portNormal{Median: 110, Spread: 15}, ""},
		{"util drop does not count", util, 1, portNormal{Median: 60, Spread: 3}, ""},
	} {
		_, _, dir := portJudge(tc.f, tc.now, tc.n, 3)
		if dir != tc.dir {
			t.Errorf("%s: %q, want %q", tc.name, dir, tc.dir)
		}
	}
}

// The past weeks are one read with a week's step, except across a DST
// change, where the same wall-clock hour is not 7 x 24 h back.
func TestPortWeeks(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Skip(err)
	}
	old := time.Local
	time.Local = loc
	defer func() { time.Local = old }()
	week := 7 * 24 * time.Hour
	for _, tc := range []struct {
		at   string
		even bool
	}{
		{"2026-12-08T10:00:00+02:00", true},
		{"2026-11-10T10:00:00+02:00", false}, // DST ended 2026-10-25: 3 weeks back is summer time
		{"2026-11-30T10:00:00+02:00", true},
	} {
		at, _ := time.Parse(time.RFC3339, tc.at)
		ts, even := portWeeks(at, week, 4)
		if even != tc.even || len(ts) != 4 {
			t.Errorf("%s: even %v (%d weeks), want %v", tc.at, even, len(ts), tc.even)
		}
		for _, x := range ts {
			if h := x.In(loc).Hour(); h != 11 {
				t.Errorf("%s: week ends %v, want 11:00 local", tc.at, x.In(loc))
			}
		}
	}
}

func TestJudgePortNormals(t *testing.T) {
	ports := []topology.FabricPort{
		{Switch: "mds-a1", Fabric: "A", Port: "fc1/1", Mode: "F", State: "up", Logins: 1, WWPN: "20:00:00:25:b5:aa:00:01", Host: "vc1/esx01"},
		{Switch: "mds-a1", Fabric: "A", Port: "fc1/9", Mode: "F", State: "up", Logins: 1, WWPN: "50:00:09:73:00:00:00:01", Array: "000197900123", ArrayPort: "FA-1D:4"},
		{Switch: "mds-a1", Fabric: "A", Port: "port-channel1", Mode: "F", State: "up", FIUplink: true},
		{Switch: "mds-a1", Fabric: "A", Port: "fc16/1", Mode: "F", State: "up", Channel: "port-channel1"},
	}
	lk := newPortLookup(ports, nil)
	anchor := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)
	norms := &portNormalSet{Anchor: anchor, By: map[string]map[string]portNormal{
		"rx":     {"mds-a1/fc1/1": {Median: 100e6, Spread: 5e6, Seasons: 4}, "mds-a1/fc1/9": {Median: 300e6, Spread: 10e6, Seasons: 4}, "mds-a1/port-channel1": {Median: 1e9, Spread: 50e6, Seasons: 4}, "mds-a1/fc16/1": {Median: 250e6, Spread: 1e6, Seasons: 4}},
		"crc":    {"mds-a1/fc1/1": {Seasons: 4}},
		"fe_mbs": {"000197900123/FA-1D:4": {Median: 50, Spread: 3, Seasons: 3}},
	}}
	now := map[string]map[string]float64{
		"rx": {"mds-a1/fc1/1": 420e6, "mds-a1/fc1/9": 310e6, "mds-a1/port-channel1": 1.05e9, "mds-a1/fc16/1": 900e6,
			"mds-a1/fc1/2": 9e9}, // fc1/2 has no normal: not judged
		"crc":    {"mds-a1/fc1/1": 50},
		"fe_mbs": {"000197900123/FA-1D:4": 210},
		// fc1/9 has no CRC number now: not read, never judged as 0.
	}
	rows, judged := judgePortNormals(norms, now, lk, 3)
	if judged != 5 {
		t.Errorf("judged %d, want 5 (member's traffic goes with its channel)", judged)
	}
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	var sw, fe PortOff
	for _, r := range rows {
		switch r.Kind {
		case "switch":
			sw = r
		case "powermax":
			fe = r
		}
	}
	if sw.Port != "fc1/1" || sw.Link != "host" || sw.Host != "vc1/esx01" || len(sw.Also) != 1 || sw.Element != "port:mds-a1/fc1/1" {
		t.Errorf("switch row %+v", sw)
	}
	if !strings.Contains(sw.Text, "usual Tuesday 10:00") {
		t.Errorf("text %q", sw.Text)
	}
	if fe.Switch != "mds-a1" || fe.Port != "fc1/9" || fe.Ratio != 4.2 || !strings.HasPrefix(fe.Text, "PowerMax 000197900123 FA-1D:4: 4.2x its usual Tuesday 10:00 traffic") {
		t.Errorf("FE row %+v", fe)
	}
	v := portOffView(&portOffResp{Rows: rows}, "powermax", "", "", "", 0, 50)
	if v.Total != 1 || v.Kinds["switch"] != 1 || v.Kinds["powermax"] != 1 {
		t.Errorf("view %+v", v)
	}
}

// TestDemoPortNormals: the demo's two planted ports are off their normal
// with who is on them; the daily backup port, busy now as every day, is not.
func TestDemoPortNormals(t *testing.T) {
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
	pn := e.PortNorm
	if pn.Surge == "" || pn.Backup == "" || pn.FE == "" {
		t.Fatalf("nothing planted: %+v", pn)
	}
	var r portOffResp
	start := time.Now()
	if code := get(t, h, "/api/fabric/port-normals?limit=500", &r); code != 200 {
		t.Fatalf("port-normals: %d", code)
	}
	t.Logf("%d off of %d judged, %d learning, first answer %v; errors %v", r.Off, r.Judged, r.Learning, time.Since(start), r.Errors)
	var surge, fe, backup *PortOff
	for i, x := range r.Rows {
		switch {
		case x.Kind == "switch" && x.Switch+"/"+x.Port == pn.Surge:
			surge = &r.Rows[i]
		case x.Kind == "switch" && x.Switch+"/"+x.Port == pn.Backup:
			backup = &r.Rows[i]
		case x.Kind == "powermax" && x.Array+"/"+x.ArrayPort == pn.FE:
			fe = &r.Rows[i]
		}
	}
	// NPV: the hosts' surge is on their FI's port-channel (Link "fi").
	if surge == nil || surge.Link != "host" && surge.Link != "fi" || surge.Host == "" || surge.Ratio < 3 {
		t.Errorf("surge port %s: %+v", pn.Surge, surge)
	}
	if fe == nil || fe.Switch == "" || fe.Ratio < 3 {
		t.Errorf("FE port %s: %+v", pn.FE, fe)
	}
	if backup != nil {
		t.Errorf("daily backup port %s off normal: %+v", pn.Backup, backup)
	}
	if r.Judged < 1000 {
		t.Errorf("only %d judged", r.Judged)
	}
	for _, x := range r.Rows {
		t.Log(x.Text, " | ", x.Attached)
	}
	start = time.Now()
	if code := get(t, h, "/api/fabric/port-normals?kind=switch&limit=50", &r); code != 200 || time.Since(start) > 300*time.Millisecond {
		t.Errorf("cached page: %d in %v", code, time.Since(start))
	}
}

// A front-end port on a busy director (a root cause on Home) is the cause's
// doing: no signal of its own. Switch ports give one signal each.
func TestPortOffSignals(t *testing.T) {
	rows := []PortOff{
		{Kind: "powermax", Array: "A1", ArrayPort: "FA-1D:4", Metric: "fe_busy", Text: "x", Element: "director:A1/FA-1D"},
		{Kind: "switch", Switch: "sw", Port: "fc1/1", Metric: "rx", Text: "sw fc1/1: 4.0x", Element: "port:sw/fc1/1"},
		{Kind: "netapp", Array: "c1", ArrayPort: "svm/lif1", Metric: "lif_rx", Text: "y", Element: "ontap:c1"},
	}
	e := &Estate{Causes: []Cause{{Kind: "director", Array: "A1", Items: []string{"FA-1D"}}}}
	sigs := portOffSignals(rows, e, &pathCache{idx: &topology.Elements{}, m: map[string][]string{}, ups: map[string][]string{}})
	if len(sigs) != 2 || sigs[0].Element != "port:sw/fc1/1" || sigs[0].Title != "sw fc1/1: 4.0x" {
		t.Errorf("%+v", sigs)
	}
}
