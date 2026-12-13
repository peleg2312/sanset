package api

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestWhatIfNormalize(t *testing.T) {
	for _, c := range []struct {
		in     WhatIfReq
		err    string
		factor float64
	}{
		{WhatIfReq{Objects: []string{"SG_A, SG_B"}, Action: "Scale"}, "", 1.5},
		{WhatIfReq{Objects: []string{"SG_A"}, Action: "scale", Factor: 3.5}, "between 0.5 and 3", 0},
		{WhatIfReq{Objects: []string{"SG_A"}, Action: "clone", Target: "0412"}, "", 1},
		{WhatIfReq{Objects: []string{"SG_A"}, Action: "move"}, "needs a target", 0},
		{WhatIfReq{Action: "scale"}, "at least one", 0},
		{WhatIfReq{Action: "new"}, "IOPS and/or size", 0},
		{WhatIfReq{Action: "new", IOPS: 1000, Objects: []string{"x"}}, "", 0},
		{WhatIfReq{Action: "delete", Objects: []string{"x"}}, "action must be", 0},
	} {
		err := c.in.normalize()
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%+v: %v", c.in, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%+v: got %v, want %q", c.in, err, c.err)
		case c.err == "" && c.factor != 0 && c.in.Factor != c.factor:
			t.Errorf("%+v: factor %v, want %v", c.in, c.in.Factor, c.factor)
		}
	}
	in := WhatIfReq{Objects: []string{"SG_A, SG_B", " "}, Action: "scale"}
	in.normalize()
	if len(in.Objects) != 2 {
		t.Errorf("objects split: %q", in.Objects)
	}
}

func TestHourOfWeekProfile(t *testing.T) {
	// 4 weeks of hourly points: the p95 (nearest rank) of 4 samples is the highest.
	mon10 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.Local) // a Monday
	var b [wiHours][]float64
	for w := 0; w < 4; w++ {
		at := mon10.AddDate(0, 0, 7*w)
		h := hourOfWeek(float64(at.Unix()))
		b[h] = append(b[h], float64(10+w))
	}
	h := 1*24 + 10
	if got := p95(b[h]); got != 13 {
		t.Errorf("p95 of 10..13 = %v", got)
	}
	if hourLabel(h) != "Mon 10:00" {
		t.Errorf("label %q", hourLabel(h))
	}
	p := nanProf()
	p[5], p[100] = 3, 7
	if v, at, ok := p.peak(); !ok || v != 7 || at != 100 {
		t.Errorf("peak %v %v %v", v, at, ok)
	}
	if f := p.filled(); f[0] != 7 || f[5] != 3 {
		t.Errorf("filled: empty hours count as the busiest: %v %v", f[0], f[5])
	}
}

func TestFCSpeed(t *testing.T) {
	for in, want := range map[string]float64{"32G": 3200, "128G": 12800, "16": 1600, "auto": 0, "": 0, "64Gbps": 6400, "32GFC": 3200, "32 Gbit/s": 3200, " 64 Gbps ": 6400, "0": 0, "-8G": 0} {
		if got := fcSpeed(in); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestSetCoefficients(t *testing.T) {
	ad := map[string]*wiArrayData{
		"a": {iops: 100000, sumDir: 200, sumPort: 400},
		"b": {iops: 50000, sumDir: 200, sumPort: 300},
		"c": {sumDir: 40}, // no I/O history: borrows
	}
	setCoefficients(ad)
	if ad["a"].kd != 0.002 || ad["a"].borrowed {
		t.Errorf("a: %+v", ad["a"])
	}
	if !ad["c"].borrowed || math.IsNaN(ad["c"].kd) || math.IsNaN(ad["c"].kp) {
		t.Errorf("c: %+v", ad["c"])
	}
}

func TestWiFERows(t *testing.T) {
	ad := map[string]*wiArrayData{"T": {
		dirs:  map[string]*howProf{"FA-1D": flatProf(40), "FA-2D": flatProf(30)},
		ports: map[string]*howProf{"FA-1D:4": flatProf(40), "FA-2D:4": flatProf(30)},
		iops:  10000, sumDir: 70, sumPort: 70,
	}}
	setCoefficients(ad)
	// 10,000 IOPS more, all hours, over two ports on two directors: +35% each.
	load := flatProf(10000)
	load[50] = 20000 // a busier hour: +70% there
	rows := wiFERows([]wiFlow{{array: "T", ports: []string{"FA-1D:4", "FA-2D:4"}, iops: load, sign: 1}}, ad, map[string]string{"T": "target"})
	if len(rows) != 4 {
		t.Fatalf("rows: %+v", rows)
	}
	r := rows[0]
	if r.Kind != "fedir" || r.ID != "FA-1D" || *r.Before != 40 || *r.After != 110 || r.State != "bad" || r.PeakAt != hourLabel(50) {
		t.Errorf("first row %+v after %v", r, *r.After)
	}
	v, txt := wiVerdict(rows)
	if v != "over" || !strings.Contains(txt, "FA-1D") || !strings.Contains(txt, "limit 80%") {
		t.Errorf("verdict %s %s", v, txt)
	}
	// Moving it away makes it lighter: not a reason to say "over".
	rows = wiFERows([]wiFlow{{array: "T", ports: []string{"FA-1D:4"}, iops: flatProf(1000), sign: -1}}, ad, map[string]string{"T": "source"})
	if v, _ := wiVerdict(rows); v != "fits" {
		t.Errorf("lighter verdict %s: %+v", v, rows)
	}
}

func TestWiCapRows(t *testing.T) {
	pools := []Pool{
		{Platform: "powermax", Array: "S", Name: "SRP_1", Used: 50, Total: 100, GrowthPerDay: 0.1},
		{Platform: "powermax", Array: "T", Name: "SRP_1", Used: 80, Total: 100, GrowthPerDay: 0.1},
	}
	loads := []WIObjectLoad{{WIObject: topology.WIObject{Kind: "sg", System: "S", Name: "SG_X", Alloc: 10}}}
	rows := wiCapRows(WhatIfReq{Action: "move"}, loads, wiTarget{platform: "powermax", system: "T"}, pools)
	got := map[string]WIRow{}
	for _, r := range rows {
		got[r.Side] = r
	}
	if s, tg := got["source"], got["target"]; *s.After != 40 || *tg.After != 90 || tg.State != "warn" || *tg.DaysAfter != 100 || *tg.DaysBefore != 200 {
		t.Errorf("move: %+v", rows)
	}
	rows = wiCapRows(WhatIfReq{Action: "clone"}, loads, wiTarget{platform: "powermax", system: "T"}, pools)
	if len(rows) != 1 || rows[0].Side != "target" {
		t.Errorf("clone touches only the target: %+v", rows)
	}
}

// With no examples configured, the page still gets starters from the topology.
func TestWhatIfStarterExamples(t *testing.T) {
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps}).Handler()
	var ex []WhatIfExample
	if code := get(t, h, "/api/whatif/examples", &ex); code != 200 || len(ex) == 0 {
		t.Fatalf("%d %+v", code, ex)
	}
	for _, x := range ex {
		if err := x.Req.normalize(); err != nil || x.Title == "" {
			t.Errorf("%+v: %v", x, err)
		}
	}
	set := []WhatIfExample{{Title: "configured", Req: WhatIfReq{Action: "new", IOPS: 1}}}
	h = (&Server{Snaps: snaps, WhatIfExamples: set}).Handler()
	if code := get(t, h, "/api/whatif/examples", &ex); code != 200 || len(ex) != 1 || ex[0].Title != "configured" {
		t.Fatalf("configured examples win: %d %+v", code, ex)
	}
	if code := get(t, (&Server{}).Handler(), "/api/whatif/examples", &ex); code != 200 || ex == nil || len(ex) != 0 {
		t.Fatalf("no snapshot: %d %+v", code, ex)
	}
}

// Capacity numbers without any IOPS history must never read "Fits".
func TestWiVerdictNoLoadHistory(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	rows := []WIRow{
		{Kind: "pool", Before: pct(40), After: pct(41), State: "ok"},
		{Kind: "fedir", ID: "FA-1D"},
		{Kind: "feport", ID: "FA-1D:4"},
	}
	v, txt := wiVerdict(rows)
	if v != "unknown" || !strings.Contains(txt, "Not enough data") || strings.Contains(txt, "Fits:") {
		t.Errorf("verdict %s %q", v, txt)
	}
	// Capacity-only scenarios (no load rows at all) still read from capacity.
	if v, _ := wiVerdict(rows[:1]); v != "fits" {
		t.Errorf("capacity only: %s", v)
	}
	// Known load keeps working.
	rows[1].Before, rows[1].After, rows[1].State = pct(10), pct(20), "ok"
	if v, _ := wiVerdict(rows); v != "fits" {
		t.Errorf("with load: %s", v)
	}
}

// A move to an array with no busy history, while the source gets lighter, was
// "Fits": the target's rows have no number, the source's rows are fine.
func TestWiVerdictUnknownTarget(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	src := WIRow{Kind: "fedir", Side: "source", System: "000197900001", Label: "FE director 1D", Before: f(50), After: f(30), State: "ok", Unit: "%"}
	for _, c := range []struct {
		name string
		rows []WIRow
		want string
	}{
		{"target nodata, source lighter", []WIRow{src, {Kind: "fedir", Side: "target", System: "000197900002", Label: "FE director 2D", State: "nodata", Unit: "%"}}, "unknown"},
		{"target ISL nodata", []WIRow{src, {Kind: "isl", Side: "path", System: "mds1", Label: "ISL mds1 fc1/1", State: "nodata", Unit: "%"}}, "unknown"},
		{"source nodata only", []WIRow{{Kind: "fedir", Side: "source", State: "nodata"}, {Kind: "fedir", Side: "target", Before: f(10), After: f(20), State: "ok", Unit: "%"}}, "fits"},
		{"target known and over, another nodata", []WIRow{{Kind: "fedir", Side: "target", Before: f(70), After: f(95), State: "bad", Unit: "%", Bad: 80}, {Kind: "feport", Side: "target", State: "nodata"}}, "over"},
		{"all known", []WIRow{src, {Kind: "fedir", Side: "target", Before: f(10), After: f(20), State: "ok", Unit: "%"}}, "fits"},
	} {
		if got, txt := wiVerdict(c.rows); got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, txt, c.want)
		}
	}
}

func TestWiBlindLoad(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		name string
		c    WICandidate
		iops float64
		want string
	}{
		{"capacity only, IOPS asked", WICandidate{WIArray: WIArray{State: "ok", CapAfter: f(40)}}, 5000, "nodata"},
		{"size only asked", WICandidate{WIArray: WIArray{State: "ok", CapAfter: f(40)}}, 0, "ok"},
		{"director known", WICandidate{WIArray: WIArray{State: "ok", DirAfter: f(40)}}, 5000, "ok"},
		{"port known, warn", WICandidate{WIArray: WIArray{State: "warn", PortAfter: f(60)}}, 5000, "warn"},
	} {
		c.c.Why = "tightest: pool 40% after"
		wiBlindLoad(&c.c, c.iops)
		if c.c.State != c.want {
			t.Errorf("%s: %s, want %s", c.name, c.c.State, c.want)
		}
	}
}

func TestWiCapRowsClampAndStale(t *testing.T) {
	pools := []Pool{
		{Platform: "powermax", Array: "S", Name: "SRP_1", Used: 50, Total: 100, Stale: true},
		{Platform: "powermax", Array: "T", Name: "SRP_1", Used: 10, Total: 100},
	}
	loads := []WIObjectLoad{{WIObject: topology.WIObject{Kind: "sg", System: "S", Name: "SG_X", Alloc: 80}}}
	for _, r := range wiCapRows(WhatIfReq{Action: "move"}, loads, wiTarget{platform: "powermax", system: "T"}, pools) {
		if r.After != nil && *r.After < 0 {
			t.Errorf("negative used: %+v", r)
		}
		if r.Side == "source" && (*r.After != 0 || !strings.Contains(r.Note, "old")) {
			t.Errorf("source: %+v", r)
		}
	}
}
