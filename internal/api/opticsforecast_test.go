package api

import (
	"context"
	"math"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// series makes 12-hour points over days, ending at now: v(daysAgo), with
// skip(i) leaving a point out (a gap).
func fcSeries(now float64, days int, v func(ago float64, i int) float64, skip func(i int) bool) [][2]float64 {
	var out [][2]float64
	for i := 0; i <= days*2; i++ {
		ago := float64(days*2-i) / 2
		if skip != nil && skip(i) {
			continue
		}
		out = append(out, [2]float64{now - ago*86400, v(ago, i)})
	}
	return out
}

// noise is a fixed pseudo-random wobble in [-a, a].
func noise(i int, a float64) float64 { return a * (2*math.Mod(float64(i)*0.6180339887, 1) - 1) }

func TestFitTrend(t *testing.T) {
	cfg := config.DefaultOpticsForecast
	now := 1.8e9
	cases := []struct {
		name      string
		pts       [][2]float64
		rising    bool
		ok        bool
		slope     float64 // per day, when ok (±0.02)
		nowV      float64 // ±0.2
		enoughHis bool
	}{
		{"steady with noise", fcSeries(now, 30, func(_ float64, i int) float64 { return -3 + noise(i, 0.1) }, nil), false, false, 0, 0, true},
		{"slow fall, noisy", fcSeries(now, 30, func(ago float64, i int) float64 { return -6 + 0.08*ago + noise(i, 0.15) }, nil), false, true, -0.08, -6, true},
		{"fall with outliers", fcSeries(now, 30, func(ago float64, i int) float64 {
			if i%9 == 4 {
				return -25 // a bad reading
			}
			if i%13 == 0 {
				return -40 // port down: no light
			}
			return -7 + 0.1*ago + noise(i, 0.1)
		}, nil), false, true, -0.1, -7, true},
		{"fall with gaps", fcSeries(now, 30, func(ago float64, i int) float64 { return -5 + 0.06*ago + noise(i, 0.05) },
			func(i int) bool { return i >= 10 && i < 22 || i%5 == 0 }), false, true, -0.06, -5, true},
		{"fall too small (0.3 dB in 30 days)", fcSeries(now, 30, func(ago float64, i int) float64 { return -4 + 0.01*ago + noise(i, 0.02) }, nil), false, false, 0, 0, true},
		{"rising Rx is not a fault", fcSeries(now, 30, func(ago float64, i int) float64 { return -6 - 0.08*ago + noise(i, 0.1) }, nil), false, false, 0, 0, true},
		{"too little history", fcSeries(now, 10, func(ago float64, i int) float64 { return -6 + 0.2*ago }, nil), false, false, 0, 0, false},
		{"history too sparse", fcSeries(now, 30, func(ago float64, i int) float64 { return -6 + 0.2*ago }, func(i int) bool { return i%5 != 0 }), false, false, 0, 0, false},
		{"one step, no trend", fcSeries(now, 30, func(ago float64, i int) float64 {
			if ago < 3 {
				return -5.5 + noise(i, 0.05)
			}
			return -3 + noise(i, 0.05)
		}, nil), false, false, 0, 0, true},
		{"warming optic", fcSeries(now, 30, func(ago float64, i int) float64 { return 60 - 0.3*ago + noise(i, 1.5) }, nil), true, true, 0.3, 60, true},
	}
	for _, c := range cases {
		minChange := cfg.MinDropDB
		if c.rising {
			minChange = tempMinRise
		}
		tr, ok := fitTrend(c.pts, now, cfg, c.rising, minChange)
		if ok != c.ok {
			t.Errorf("%s: flagged %v, want %v (slope %.3f now %.2f)", c.name, ok, c.ok, tr.slope, tr.now)
			continue
		}
		if (tr.days > 0) != c.enoughHis {
			t.Errorf("%s: history %.1f days", c.name, tr.days)
		}
		if ok && (math.Abs(tr.slope-c.slope) > 0.02 || math.Abs(tr.now-c.nowV) > 0.2) {
			t.Errorf("%s: slope %.3f now %.2f, want %.3f %.2f", c.name, tr.slope, tr.now, c.slope, c.nowV)
		}
	}
}

func TestForecastOptics(t *testing.T) {
	cfg := config.DefaultOpticsForecast
	now := 1.8e9
	fall := func(n, s float64) [][2]float64 {
		return fcSeries(now, 30, func(ago float64, i int) float64 { return n + s*ago + noise(i, 0.05) }, nil)
	}
	ports := []OpticPort{
		{Switch: "a", Port: "fc1/1", RxWarnLo: -11, RxAlarmLo: -15, TxWarnLo: -7, TxAlarmLo: -11}, // warning in 15 days, alarm in 55
		{Switch: "a", Port: "fc1/2", RxWarnLo: -11, RxAlarmLo: -15, TxWarnLo: -7, TxAlarmLo: -11}, // falls, but crosses nothing within 60 days
		{Switch: "a", Port: "fc1/3", RxWarnLo: -11, RxAlarmLo: -15, State: "weak"},                // already below warning: alarm in 20 days
		{Switch: "a", Port: "fc1/4"}, // no levels reported: never guessed
		{Switch: "a", Port: "fc1/5", RxWarnLo: -11, RxAlarmLo: -15, TxWarnLo: -7, TxAlarmLo: -11}, // Tx wearing
	}
	rx := map[string][][2]float64{
		"a/fc1/1": fall(-8, 0.2), "a/fc1/2": fall(-3, 0.05), "a/fc1/3": fall(-12, 0.15), "a/fc1/4": fall(-8, 0.2),
		"a/fc1/5": fall(-3, 0),
	}
	tx := map[string][][2]float64{"a/fc1/5": fall(-6, 0.05)}
	out := forecastOptics(ports, rx, tx, nil, nil, cfg, now)
	if len(out.Optics) != 3 || out.Fitted != 4 {
		t.Fatalf("%d flagged (%d fitted): %+v", len(out.Optics), out.Fitted, out.Optics)
	}
	got := map[string]OpticTrend{}
	for _, o := range out.Optics {
		got[o.Port+" "+o.Metric] = o
	}
	d := func(p *float64) float64 {
		if p == nil {
			return -1
		}
		return *p
	}
	if o := got["fc1/1 rx"]; d(o.DaysToWarn) != 15 || d(o.DaysToAlarm) != 35 || o.Text == "" {
		t.Errorf("fc1/1: %+v warn %v alarm %v", o, d(o.DaysToWarn), d(o.DaysToAlarm))
	}
	if o := got["fc1/3 rx"]; d(o.DaysToWarn) != 0 || d(o.DaysToAlarm) != 20 {
		t.Errorf("fc1/3: warn %v alarm %v", d(o.DaysToWarn), d(o.DaysToAlarm))
	}
	if o := got["fc1/5 tx"]; d(o.DaysToWarn) != 20 || o.DaysToAlarm != nil {
		t.Errorf("fc1/5: warn %v alarm %v", d(o.DaysToWarn), d(o.DaysToAlarm))
	}
	if out.Optics[0].Port != "fc1/1" {
		t.Errorf("soonest first: %s", out.Optics[0].Port)
	}
}

// A new install: a few days of readings fit nothing, and the answer says why.
func TestForecastOpticsShortHistory(t *testing.T) {
	cfg := config.DefaultOpticsForecast
	now := 1.8e9
	rx := map[string][][2]float64{"a/fc1/1": fcSeries(now, 5, func(ago float64, i int) float64 { return -8 + 0.2*ago }, nil)}
	out := forecastOptics([]OpticPort{{Switch: "a", Port: "fc1/1", RxWarnLo: -11, RxAlarmLo: -15}}, rx, nil, nil, nil, cfg, now)
	if len(out.Optics) != 0 || out.Fitted != 0 || !strings.Contains(out.Note, "Not enough history") || out.HistoryDays < 4 || out.HistoryDays > 5 {
		t.Fatalf("short history: %d rows, %d fitted, %.1f days, note %q", len(out.Optics), out.Fitted, out.HistoryDays, out.Note)
	}
	if full := forecastOptics([]OpticPort{{Switch: "a", Port: "fc1/1", RxWarnLo: -11, RxAlarmLo: -15}},
		map[string][][2]float64{"a/fc1/1": fcSeries(now, 30, func(ago float64, i int) float64 { return -8 + 0.2*ago }, nil)}, nil, nil, nil, cfg, now); full.Note != "" {
		t.Errorf("30 days: note %q", full.Note)
	}
}

func TestErrorGrowth(t *testing.T) {
	cfg := config.DefaultOpticsForecast
	ports := []topology.FabricPort{{Switch: "a", Fabric: "A", Port: "fc1/1", Host: "vc1/esx1", Logins: 1}, {Switch: "a", Port: "fc1/2"},
		{Switch: "a", Port: "fc1/3"}, {Switch: "a", Port: "fc1/4"}, {Switch: "a", Port: "fc1/5"}}
	days := func(f func(d int) float64) [][2]float64 {
		var out [][2]float64
		for d := 0; d < 15; d++ {
			out = append(out, [2]float64{float64(d * 86400), f(d)})
		}
		return out
	}
	crc := map[string][][2]float64{
		"a/fc1/1": days(func(d int) float64 { return float64(d * d * 10) }),                // growing fast
		"a/fc1/2": days(func(d int) float64 { return 500 }),                                // steady errors
		"a/fc1/3": days(func(d int) float64 { return float64(d) }),                         // growing but few
		"a/fc1/4": days(func(d int) float64 { return map[bool]float64{true: 50}[d >= 8] }), // new this week
		"a/fc1/5": days(func(d int) float64 { return math.NaN() })[:5],                     // too little history
	}
	out := errorGrowth(ports, errCounters, []map[string][][2]float64{crc}, cfg)
	if len(out) != 2 {
		t.Fatalf("%+v", out)
	}
	if out[0].Port != "fc1/4" || out[0].LastWeek != 0 || out[0].ThisWeek != 350 {
		t.Errorf("new errors first: %+v", out[0])
	}
	if e := out[1]; e.Port != "fc1/1" || e.Growth < 2 || e.Host != "vc1/esx1" || len(e.Daily) != 15 || e.Counter != "crc" {
		t.Errorf("growing: %+v", e)
	}
}

// TestDemoOpticsForecast: the demo's wearing optics and its port with rising
// CRC errors show in the forecast, and nothing steady does.
func TestDemoOpticsForecast(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e, NoBaselines: true})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var fc opticsForecastResp
	if code := get(t, h, "/api/fabric/optics/forecast", &fc); code != 200 {
		t.Fatalf("forecast: %d", code)
	}
	if len(fc.Notes) > 0 {
		t.Errorf("notes: %v", fc.Notes)
	}
	a, b, c, d, f := e.WearingPorts()
	want := map[string]string{}
	for i, m := range map[int]string{a: "rx", b: "rx", c: "tx", d: "temp"} {
		want[e.Ports[i].Switch+"/"+e.Ports[i].Port] = m
	}
	got := map[string]OpticTrend{}
	for _, o := range fc.Optics {
		got[o.Switch+"/"+o.Port] = o
		if want[o.Switch+"/"+o.Port] != o.Metric {
			t.Errorf("flagged a steady optic: %+v", o)
		}
	}
	for k, m := range want {
		o, ok := got[k]
		if !ok || o.Metric != m || o.DaysToWarn == nil || *o.DaysToWarn < 8 || *o.DaysToWarn > 40 || len(o.Points) < 20 || o.Attached == "" {
			t.Errorf("%s %s: %+v", k, m, o)
		}
	}
	fast := e.Ports[b].Switch + "/" + e.Ports[b].Port
	if o := got[fast]; o.DaysToAlarm == nil || len(fc.Optics) == 0 || fc.Optics[0].Switch+"/"+fc.Optics[0].Port != fast {
		t.Errorf("the fastest fall leads, with an alarm date: %+v", fc.Optics)
	}
	if fc.Fitted < 100 {
		t.Errorf("only %d ports fitted", fc.Fitted)
	}
	crc := e.Ports[f].Switch + "/" + e.Ports[f].Port
	found := false
	for _, x := range fc.Errors {
		if x.Switch+"/"+x.Port == crc && x.Counter == "crc" && x.Growth >= 2 && x.Host != "" {
			found = true
		}
	}
	if !found {
		t.Errorf("rising CRC on %s not found: %+v", crc, fc.Errors)
	}
	// One switch only.
	var one opticsForecastResp
	get(t, h, "/api/fabric/optics/forecast?switch="+e.Ports[b].Switch, &one)
	for _, o := range one.Optics {
		if o.Switch != e.Ports[b].Switch {
			t.Errorf("switch filter: %+v", o)
		}
	}
}
