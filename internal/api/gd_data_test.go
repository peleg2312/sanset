package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// seriesBy answers a fixed series list for every query.
type seriesBy func(q string) []Series

func (f seriesBy) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]Series, error) {
	return f(q), nil
}

func TestMemberSetRanksByNowOrAvg(t *testing.T) {
	steady := Series{Labels: map[string]string{"m": "steady"}}
	jump := Series{Labels: map[string]string{"m": "jump"}}
	for i := 0; i < 10; i++ {
		steady.Points = append(steady.Points, [2]float64{float64(i), 5000})
		v := 1000.0
		if i == 9 {
			v = 26000
		}
		jump.Points = append(jump.Points, [2]float64{float64(i), v})
	}
	quiet := Series{Labels: map[string]string{"m": "quiet"}, Points: [][2]float64{{0, 10}, {9, 10}}}
	s := &Server{Metrics: &VMClient{Direct: seriesBy(func(string) []Series { return []Series{steady, jump, quiet} })}}
	set := s.memberSet(context.Background(), memberSpec{Qs: []string{"x"}, Name: memberLabel("m"), Top: 2}, time.Now(), time.Hour, time.Minute)
	if len(set.Lines) != 2 || set.Lines[0].Name != "jump" || set.Lines[1].Name != "steady" || set.Others != 1 {
		t.Fatalf("lines %+v others %d", set.Lines, set.Others)
	}
}

func TestVolOpsFallback(t *testing.T) {
	got := volOpsFallback(map[string]float64{"a": 100, "b": 5000}, map[string]float64{"a": 26000, "b": 4900, "c": 70})
	if got["a"] != 26000 || got["b"] != 5000 || got["c"] != 70 {
		t.Fatalf("%v", got)
	}
	if volOpsFallback(nil, map[string]float64{"x": 1})["x"] != 1 {
		t.Fatal("no LUN ops at all")
	}
}

func TestHBASplitAndQueue(t *testing.T) {
	h := func(n string, mb, q float64) ESXHBA {
		return ESXHBA{HBA: n, ReadMBps: f64(mb / 2), WriteMBps: f64(mb / 2), ReadMs: f64(1), WriteMs: f64(1), ReadIOPS: f64(500), WriteIOPS: f64(500), QueueMs: f64(q)}
	}
	for _, c := range []struct {
		name  string
		hbas  []ESXHBA
		state string
	}{
		{"even", []ESXHBA{h("vmhba2", 300, 0), h("vmhba3", 280, 0)}, "ok"},
		{"one side", []ESXHBA{h("vmhba2", 1500, 0), h("vmhba3", 40, 0)}, "warn"},
		{"idle host", []ESXHBA{h("vmhba2", 10, 0), h("vmhba3", 0, 0)}, "ok"},
	} {
		it, ok := hbaSplitItem("esx01", c.hbas)
		if !ok || it.Status != c.state || len(it.Checks) != 3 {
			t.Errorf("%s: %+v", c.name, it)
		}
	}
	if _, ok := hbaSplitItem("esx01", []ESXHBA{h("vmhba2", 1, 0)}); ok {
		t.Error("one HBA: no split")
	}
	hop := hbaHopOf("esx01", []ESXHBA{h("vmhba2", 300, 7), h("vmhba3", 300, 0.2)}, nil)
	if hop == nil {
		t.Fatal("no hop")
	}
	for i, want := range []string{"bad", "ok"} {
		q := findCheck(&hop.Items[i], "Queue latency")
		if q == nil || q.State != want || q.Warn != 1 || q.Bad != 2 {
			t.Errorf("%s queue %+v", hop.Items[i].Name, q)
		}
		if findCheck(&hop.Items[i], "MB/s") == nil {
			t.Errorf("%s: no MB/s", hop.Items[i].Name)
		}
	}
}

func TestNATportChecks(t *testing.T) {
	ports := []TargetPortHealth{
		{Platform: "netapp", System: "ntap-01", Name: "lif_fc_a2", Sub: "ntap-01-02 0e"},
		{Platform: "netapp", System: "ntap-01", Name: "lif_fc_b2", Sub: "ntap-01-02 0f"},
		{Platform: "powermax", System: "0001", Name: "FA-1D:4"},
	}
	h := &DiagHop{Key: "tport", Items: tportItems(ports)}
	nums := map[string]naPortNums{
		"ntap-01/ntap-01-02/0e": {Full: f64(38), Err: f64(0)},
		"ntap-01/ntap-01-02/0f": {Full: f64(0), Err: f64(18)},
	}
	naTportChecks(h, ports, nums, map[string]string{"ntap-01/lif_fc_b2": "down"})
	q := findCheck(&h.Items[0], "Queue full answers (port 0e)")
	if q == nil || q.State != "bad" {
		t.Fatalf("0e queue full %+v", h.Items[0].Checks)
	}
	if c := findCheck(&h.Items[1], "LIF state"); c == nil || c.State != "bad" || c.Note != "down" || h.Items[1].Checks[0].Label != "LIF state" {
		t.Fatalf("0f LIF state %+v", h.Items[1].Checks)
	}
	if e := findCheck(&h.Items[1], "Link errors (port 0f"); e == nil || e.State != "bad" {
		t.Fatalf("0f link errors %+v", h.Items[1].Checks)
	}
	if e := findCheck(&h.Items[0], "Link errors (port 0e"); e == nil || e.State != "ok" {
		t.Fatalf("0e link errors %+v", h.Items[0].Checks)
	}
	if len(h.Items[2].Checks) != 3 {
		t.Fatalf("PowerMax port changed: %+v", h.Items[2].Checks)
	}
}

func TestPickLIFStates(t *testing.T) {
	m := map[string]float64{}
	for _, l := range []map[string]string{
		{"cluster": "c1", "svm": "s", "lif": "a", "state": "up"},
		{"cluster": "c1", "svm": "s", "lif": "b", "state": "up"},
		{"cluster": "c1", "svm": "s", "lif": "b", "state": "down"},
		{"cluster": "c1", "vserver": "s", "lif": "c", "state": "Down"},
	} {
		m[lifStateKey(l)] = 1
	}
	got := pickLIFStates(m)
	if got["c1/s/a"] != "up" || got["c1/s/b"] != "down" || got["c1/s/c"] != "down" || len(got) != 3 {
		t.Fatalf("%v", got)
	}
}

func TestNADiskTable(t *testing.T) {
	busy := map[string]float64{"1.0.3": 30, "1.0.7": 93, "1.0.4": 28}
	norm := map[string]float64{"1.0.3": 29, "1.0.7": 31, "1.0.4": 27}
	rg := map[string]float64{"1.0.3\x00rg0": 1, "1.0.7\x00rg0": 1, "1.0.4\x00rg1": 1}
	tb := naDiskTable(busy, norm, map[string]float64{"1.0.7": 22}, nil, rg)
	if len(tb.Rows) != 3 || tb.Rows[0].Cells[0].Text != "1.0.7" || tb.Rows[0].Cells[1].Text != "rg0" || tb.Rows[0].Cells[2].Tone != "crit" {
		t.Fatalf("%+v", tb.Rows)
	}
	if tb.Rows[0].Cells[4].Num == nil || *tb.Rows[0].Cells[4].Num < 2.9 || tb.Rows[0].Cells[4].Tone != "warn" {
		t.Fatalf("vs normal %+v", tb.Rows[0].Cells[4])
	}
	if tb.Rows[1].Cells[2].Tone != "" {
		t.Fatalf("quiet disk toned %+v", tb.Rows[1].Cells)
	}
}

func TestFirstRise(t *testing.T) {
	var pts [][2]float64
	for i := 0; i < 20; i++ {
		v := 1000.0
		if i >= 15 {
			v = 1700
		}
		pts = append(pts, [2]float64{float64(1000 + i*300), v})
	}
	at, ok := firstRise(pts, riseFactor, riseMin)
	if !ok || at.Unix() != 1000+15*300 {
		t.Fatalf("rose %v %v", at, ok)
	}
	if _, ok := firstRise(pts, 2, riseMin); ok {
		t.Fatal("1.7x is not 2x")
	}
	if c := lunXCell(map[string]float64{"a": 16500}, map[string]float64{"a": 1000}, "a"); c.Tone != "crit" {
		t.Fatalf("%+v", c)
	}
	if c := lunXCell(map[string]float64{"a": 10}, map[string]float64{"a": 5}, "a"); c.Tone != "warn" {
		t.Fatalf("small LUN doubling: %+v", c)
	}
}

func TestQoSUseText(t *testing.T) {
	ms := []ObjMetric{{Key: "iops", Now: f64(11800)}, {Key: "rmbps", Now: f64(40)}, {Key: "wmbps", Now: f64(52)}}
	txt, tone, ok := qosUseText(ms, naQoSPolicy{MaxIOPS: 12000})
	if !ok || tone != "crit" || txt != "11.8k of 12.0k IOPS (98%)" {
		t.Fatalf("%q %q %v", txt, tone, ok)
	}
	if _, _, ok := qosUseText(ms, naQoSPolicy{}); ok {
		t.Fatal("no max: no use")
	}
}

func TestQoSUsePct(t *testing.T) {
	if p := qosUsePct(f64(290), f64(50), 300, 0); p == nil || *p < 96 || *p > 97 {
		t.Fatalf("%v", p)
	}
	if p := qosUsePct(f64(100), f64(190), 300, 200); p == nil || *p != 95 {
		t.Fatalf("MB/s is the higher: %v", p)
	}
	if qosUsePct(f64(1), nil, 0, 0) != nil {
		t.Fatal("no max")
	}
}

func TestPmaxLimitAndBusiest(t *testing.T) {
	p := &pmaxDeep{sgIOPS: map[string]float64{"A/SG": 7480}, limIOPS: map[string]float64{"A/SG": 2000}, sgMBs: map[string]float64{"A/SG": 60}}
	c, ok := p.limitCheck("A", "SG")
	if !ok || c.State != "bad" || c.Note != "7.5k of 2.0k IOPS" {
		t.Fatalf("%+v", c)
	}
	if _, ok := p.limitCheck("A", "OTHER"); ok {
		t.Fatal("no limit, no check")
	}
	devs := []topology.DevSG{{DevID: "04E53", NAA: "naa.x"}, {DevID: "04E54"}, {DevID: "036DD"}}
	io := map[string]float64{"A/04E53": 6000, "A/04E54": 900, "A/036DD": 300}
	mb := map[string]float64{"A/04E53": 50, "A/04E54": 7, "A/036DD": 480}
	c, ok = busiestDeviceOf(devs, "A", io, mb, f64(7200), f64(540), map[string]bool{"naa.x": true})
	if !ok || *c.Now != 6000 || !strings.Contains(c.Note, "device 04E53 (this VM's): 83%") || !strings.Contains(c.Note, "most MB/s: device 036DD") {
		t.Fatalf("%+v", c)
	}
}

func TestDevXAndByChange(t *testing.T) {
	rows := []ObjRow{
		{Cells: []ObjCell{cText("a"), cNum(9000), devXCell(map[string]float64{"a": 9000}, map[string]float64{"a": 8000}, "a", devRiseIOPS), devXCell(map[string]float64{"a": 70}, map[string]float64{"a": 60}, "a", devRiseMBs)}},
		{Cells: []ObjCell{cText("b"), cNum(300), devXCell(map[string]float64{"b": 300}, map[string]float64{"b": 280}, "b", devRiseIOPS), devXCell(map[string]float64{"b": 500}, map[string]float64{"b": 8}, "b", devRiseMBs)}},
		{Cells: []ObjCell{cText("c"), cNum(50), devXCell(map[string]float64{"c": 50}, map[string]float64{"c": 5}, "c", devRiseIOPS), ObjCell{}}},
	}
	rows = byChange(rows, 2, 3)
	if rows[0].Cells[0].Text != "b" || rows[1].Cells[0].Text != "a" || rows[2].Cells[0].Text != "c" {
		t.Fatalf("order %s %s %s", rows[0].Cells[0].Text, rows[1].Cells[0].Text, rows[2].Cells[0].Text)
	}
	if rows[2].Cells[2].Tone != "" {
		t.Fatal("10x of 5 IOPS is no change worth a tone")
	}
}

func TestDirShareRows(t *testing.T) {
	tb := ObjTable{Cols: []ObjCol{{Key: "sg"}, {Key: "io"}}, Rows: []ObjRow{
		{Cells: []ObjCell{cText("SG_A"), cNum(8000)}},
		{Cells: []ObjCell{cText("SG_B"), cNum(60000)}},
		{Cells: []ObjCell{cText("SG_C"), cNum(100)}},
	}, Totals: []ObjCell{{}, {}}}
	dirShareRows(&tb, 1, map[string]int{"SG_A": 8, "SG_B": 4, "SG_C": 2}, map[string]int{"SG_A": 1, "SG_B": 2, "SG_C": 2})
	if tb.Rows[0].Cells[0].Text != "SG_B" || *tb.Rows[0].Cells[2].Num != 30000 || *tb.Rows[1].Cells[2].Num != 1000 || *tb.Totals[2].Num != 31100 {
		t.Fatalf("%+v", tb.Rows)
	}
}

func TestPfSDSItems(t *testing.T) {
	sdss := []pfSDSRow{{"sds-01", "Normal"}, {"sds-04", "Normal"}, {"sds-07", "Normal"}}
	live := liveSDSStates(map[string]float64{"pf1/sds-04\x00Normal": 1, "pf1/sds-04\x00Disconnected": 1})
	disk := map[string]float64{"pf1/SP1/sds-01": 0.9, "pf1/SP1/sds-07": 4}
	reb := map[string]float64{"pf1/SP1/sds-07": 200 << 20, "pf1/SP1/sds-01": 30 << 20}
	items := pfSDSItemsOf("pf1", "SP1", sdss, live, disk, nil, reb)
	if len(items) != 3 || items[0].Name != "sds-04" || items[0].Status != "bad" || items[1].Name != "sds-07" {
		t.Fatalf("%+v", items)
	}
	if c := findCheck(&items[1], "Rebalance traffic"); c == nil || c.State != "warn" {
		t.Fatalf("rebalance %+v", items[1].Checks)
	}
	if pfSDSItemsOf("pf1", "SP1", nil, nil, disk, nil, nil) != nil {
		t.Fatal("no topology SDSs: the per-disk rows stand")
	}
}

func TestDQPeerChecks(t *testing.T) {
	h := &DiagHop{Items: []DiagItem{
		{Name: "naa.1", Checks: []Check{{Label: "Device queue depth (DQLEN)", Now: f64(16), State: "ok"}}},
		{Name: "naa.2", Checks: []Check{{Label: "Device queue depth (DQLEN)", Now: f64(64), State: "ok"}}},
	}}
	dqPeerChecks(h, map[string]float64{"naa.1": 64, "naa.2": 64})
	c := h.Items[0].Checks[0]
	if c.State != "warn" || c.Normal == nil || *c.Normal != 64 || !strings.Contains(c.Note, "16 on this host, 64") {
		t.Fatalf("%+v", c)
	}
	if h.Items[1].Checks[0].State != "ok" || *h.Items[1].Checks[0].Normal != 64 {
		t.Fatalf("%+v", h.Items[1].Checks[0])
	}
}

func TestSCSIStatusAndPaths(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"H:0x0 D:0x28 P:0x0", "D:0x28 QUEUE FULL (task set full: the array port's queue is full)"},
		{"H:0x5 D:0x0 P:0x0", "H:0x5 abort (the command timed out and ESXi aborted it)"},
		{"H:0x0 D:0x2 P:0x0 sense 0x6 0x29 0x0", "D:0x2 check condition; sense key 0x6 unit attention"},
	} {
		if got := scsiStatusText(c.in); got != c.want {
			t.Errorf("%q: %q", c.in, got)
		}
	}
	by := map[string][]hbaTarget{"vmhba2": {{"FA-1D:4", "z_esx01_hba0", -1}}, "vmhba3": {{"FA-2D:4", "z1", -1}, {"FA-3D:4", "z1", -1}}}
	got := logPathText([]string{"vmhba2:C0:T1:L5", "vmhba2:C0:T1:L6", "vmhba3:C0:T0:L5"}, by)
	if got != "vmhba2 T1 = FA-1D:4 (zone z_esx01_hba0); vmhba3 T0 = one of FA-2D:4, FA-3D:4 (zone z1)" {
		t.Fatalf("%q", got)
	}
	// The vCenter source read each pair's T: the log's T names one port and its zone.
	by = map[string][]hbaTarget{"vmhba3": {{"FA-2D:4", "z_a", 0}, {"FA-3D:4", "z_b", 1}}}
	if got := logPathText([]string{"vmhba3:C0:T1:L5", "vmhba3:C0:T0:L5", "vmhba3:C0:T7:L5"}, by); got != "vmhba3 T1 = FA-3D:4 (zone z_b); vmhba3 T0 = FA-2D:4 (zone z_a); vmhba3 T7 = one of FA-2D:4, FA-3D:4 (zone z_a, z_b)" {
		t.Fatalf("exact T: %q", got)
	}
}

func TestFIMemberDownSince(t *testing.T) {
	pts := [][2]float64{{1000, 1}, {1300, 1}, {1600, 0}, {1900, 0}}
	at, ok := downSince(pts)
	if !ok || at.Unix() != 1600 {
		t.Fatalf("%v %v", at, ok)
	}
	if _, ok := downSince([][2]float64{{1, 0}, {2, 0}}); ok {
		t.Fatal("down all day: no since")
	}
	if _, ok := downSince([][2]float64{{1, 0}, {2, 1}}); ok {
		t.Fatal("up now")
	}
	got := mdsDownText([]string{"mds-a-02 fc1/28", "mds-a-02 fc1/29"}, map[string]float64{"mds-a-02 fc1/28": 0, "mds-a-02 fc1/29": 1},
		map[string]time.Time{"mds-a-02 fc1/28": time.Unix(1600, 0)})
	if len(got) != 1 || !strings.HasPrefix(got[0], "mds-a-02 fc1/28 down since ") {
		t.Fatalf("%v", got)
	}
}

func TestTopTalkersTable(t *testing.T) {
	avg := map[string]float64{"vc1/app-1": 900, "vc1/app-2": 2500}
	pk := map[string]float64{"vc1/app-1": 52000}
	pk5 := map[string]float64{"vc1/app-1": 4000, "vc1/app-2": 3100}
	tb := topTalkersTable(avg, pk, pk5, map[string]string{"vc1/app-1": "esx-07"})
	if len(tb.Rows) != 2 || tb.Rows[0].Cells[0].Text != "app-1" || *tb.Rows[0].Cells[2].Num != 52000 || tb.Rows[0].Cells[4].Tone != "warn" || tb.Rows[0].Cells[1].Href == "" {
		t.Fatalf("%+v", tb.Rows)
	}
	if tb.Rows[1].Cells[5].Text != "highest 5-minute average" {
		t.Fatalf("%+v", tb.Rows[1])
	}
}
