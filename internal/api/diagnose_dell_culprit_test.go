package api

import (
	"math"
	"strings"
	"testing"
)

func TestDellPickRise(t *testing.T) {
	rows := []riseRow{
		{id: "02230", now: 9000, norm: 8000},   // usual
		{id: "02232", now: 95000, norm: 8800},  // the hog: x10.8
		{id: "02233", now: 400, norm: 10},      // x40 but too small
		{id: "02234", now: 30000, norm: 20000}, // grew, under the ratio
	}
	for _, tc := range []struct {
		name   string
		rows   []riseRow
		minAbs float64
		want   string
		ok     bool
	}{
		{"hog", rows, 500, "02232", true},
		{"none rose", rows[:1], 500, "", false},
		{"small ones only", rows[2:3], 500, "", false},
		{"from nothing", []riseRow{{id: "x", now: 2000}}, 500, "x", true},
	} {
		got, ok := pickRise(tc.rows, tc.minAbs)
		if ok != tc.ok || got.id != tc.want {
			t.Errorf("%s: got %q %v, want %q %v", tc.name, got.id, ok, tc.want, tc.ok)
		}
	}
}

func TestDellRiseSince(t *testing.T) {
	flat := [][2]float64{{0, 10}, {300, 10}, {600, 11}, {900, 10}}
	step := [][2]float64{{0, 10}, {300, 10}, {600, 100}, {900, 105}}
	always := [][2]float64{{0, 100}, {300, 100}, {600, 100}}
	for _, tc := range []struct {
		name string
		pts  [][2]float64
		want int64
	}{
		{"flat", flat, 0},
		{"step at 600", step, 600},
		{"high the whole window", always, 0},
		{"too short", step[:2], 0},
	} {
		if got := riseSince(tc.pts, 10, 30); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestDellPickVM(t *testing.T) {
	stats := map[string]map[string]float64{
		"vc1/quiet": {"riops": 100, "riops_n": 90, "rkbps": 1024},
		"vc1/loud":  {"wiops": 90000, "wiops_n": 1300, "wkbps": 50 * 1024},
		"vc1/big":   {"riops": 500, "riops_n": 450, "rkbps": 513 * 1024},
	}
	k, io, n, _, ok := pickVM(stats, false, 0)
	if !ok || k != "vc1/loud" || io != 90000 || n != 1300 {
		t.Errorf("by IOPS: got %s %v %v %v", k, io, n, ok)
	}
	// No VM rose in IOPS: by MB/s, only when it carries half the device's MB/s.
	delete(stats, "vc1/loud")
	if k, _, _, mb, ok := pickVM(stats, true, 600); !ok || k != "vc1/big" || math.Abs(mb-513) > 0.1 {
		t.Errorf("by MB/s: got %s %v %v", k, mb, ok)
	}
	if _, _, _, _, ok := pickVM(stats, true, 5000); ok {
		t.Error("by MB/s: a VM with a tenth of the device's MB/s must not be named")
	}
	if _, _, _, _, ok := pickVM(stats, false, 600); ok {
		t.Error("IOPS only: no VM rose, none must be named")
	}
}

func TestDellSRPTrend(t *testing.T) {
	const day = 86400.0
	capa := [][2]float64{}
	used := [][2]float64{}
	for i := 0; i <= 7; i++ {
		capa = append(capa, [2]float64{float64(i) * day, 1000})
		used = append(used, [2]float64{float64(i) * day, 900 + float64(i)*10}) // 90 % to 97 %, 10 a day
	}
	tr, ok := srpTrendOf(used, capa)
	if !ok {
		t.Fatal("97 % used: want a trend")
	}
	if math.Abs(tr.PerDay-10) > 0.01 {
		t.Errorf("per day %v, want 10", tr.PerDay)
	}
	if tr.Crossed != int64(5*day) { // 950 at day 5: first point at or past 95 %
		t.Errorf("crossed at %d, want %d", tr.Crossed, int64(5*day))
	}
	if _, ok := srpTrendOf([][2]float64{{0, 500}}, [][2]float64{{0, 1000}}); ok {
		t.Error("50 % used: no trend wanted")
	}
}

func TestDellWriteMBEst(t *testing.T) {
	got := pmaxWriteMBEst(
		map[string]float64{"a": 40},             // MBWritten sent
		map[string]float64{"a": 100, "b": 2000}, // MB/s
		map[string]float64{"a": 10, "b": 900},   // writes
		map[string]float64{"a": 20, "b": 1000})  // IOPS
	if got["a"] != 40 {
		t.Errorf("a: MBWritten wins, got %v", got["a"])
	}
	if math.Abs(got["b"]-1800) > 0.01 {
		t.Errorf("b: 2000 MB/s x 90 %% writes = 1800, got %v", got["b"])
	}
	if writeMBs("b", nil, map[string]float64{"b": 2000}, map[string]float64{"b": 900}, map[string]float64{"b": 1000}) != 1800 {
		t.Error("writeMBs: estimate wanted")
	}
}

func TestDellDirShareCap(t *testing.T) {
	tb := ObjTable{Cols: []ObjCol{{Key: "sg"}, {Key: "ondir", Label: "IOPS on this director (est.)"}},
		Rows: []ObjRow{{Cells: []ObjCell{cText("SG_A"), cNum(450000)}}, {Cells: []ObjCell{cText("SG_B"), cNum(175000)}}}}
	dirShareCap(&tb, 246000)
	var sum float64
	for _, r := range tb.Rows {
		sum += *r.Cells[1].Num
	}
	if math.Abs(sum-246000) > 1 {
		t.Errorf("column adds to %v, want the director's 246000", sum)
	}
	if !strings.Contains(tb.Cols[1].Title, "scaled down") {
		t.Error("the column must say it was scaled")
	}
	tb2 := ObjTable{Cols: tb.Cols[:2:2], Rows: []ObjRow{{Cells: []ObjCell{cText("SG_C"), cNum(1000)}}}}
	dirShareCap(&tb2, 246000)
	if *tb2.Rows[0].Cells[1].Num != 1000 {
		t.Error("under the director's IOPS: unchanged")
	}
}

func TestDellPoolIOPSCheck(t *testing.T) {
	tot, totN, w, wN := 75000.0, 31000.0, 47266.0, 15631.0
	c := pfPoolIOPSCheck(&tot, &totN, &w, &wN)
	if c.State != "warn" || *c.Now != tot {
		t.Errorf("grew: state %s now %v, want warn on reads + writes (%v)", c.State, *c.Now, tot)
	}
	if !strings.Contains(c.Note, "reads + writes") || !strings.Contains(c.Note, "writes 47.3k IOPS") {
		t.Errorf("note must name both: %q", c.Note)
	}
	flatN := 74000.0
	if c := pfPoolIOPSCheck(&tot, &flatN, &w, &w); c.State == "warn" {
		t.Errorf("flat: want no warn, got %q", c.Note)
	}
}

func TestDellLimitWords(t *testing.T) {
	base := "Storage group SG_VDI_A_03 spent 62% of the last 15 minutes over its host I/O limit. A setting, not a fault."
	hog := &dellCulprit{Kind: "device", Name: "02232", Now: 95000, Norm: 8800, Unit: "IOPS", Share: 42, VM: "vdi-a-0455", VC: "vcsa-prod-02", VMNow: 92000, VMNorm: 1300}
	for _, tc := range []struct {
		name       string
		dd         *dellDiag
		title      []string
		next       []string
		notInNexts string
	}{
		{"old limit, hog device", &dellDiag{
			lim: map[string]float64{"A/SG": 227500}, sgNorm: map[string]float64{"A/SG": 182000},
			limAt: map[string]limitStep{"A/SG": {Seen: true}}, hogIO: map[string]*dellCulprit{"A/SG": hog}},
			[]string{"02232", "vdi-a-0455", "uses it up"}, []string{"vdi-a-0455", "own"}, "Raise"},
		{"new limit under the usual load", &dellDiag{
			lim: map[string]float64{"A/SG": 117007}, sgNorm: map[string]float64{"A/SG": 195000}, sgPeak: map[string]float64{"A/SG": 197000},
			limAt: map[string]limitStep{"A/SG": {At: 1765569300, Appeared: true}}},
			nil, []string{"Raise SG", "197k", "Set Host I/O Limits"}, ""},
	} {
		v := Verdict{Title: "Storage group SG is held back by its host I/O limit", Detail: base}
		pmaxLimitWords(&v, tc.dd, "A", "SG")
		all := v.Title + " " + v.Detail
		for _, w := range tc.title {
			if !strings.Contains(all, w) {
				t.Errorf("%s: %q missing from %q", tc.name, w, all)
			}
		}
		nx := strings.Join(v.Next, " | ")
		for _, w := range tc.next {
			if !strings.Contains(nx, w) {
				t.Errorf("%s: next %q missing from %q", tc.name, w, nx)
			}
		}
		if tc.notInNexts != "" && strings.Contains(nx, tc.notInNexts) {
			t.Errorf("%s: next must not say %q: %q", tc.name, tc.notInNexts, nx)
		}
		if strings.Contains(v.Detail, "A setting, not a fault") {
			t.Errorf("%s: the culprit or the change replaces 'a setting, not a fault': %q", tc.name, v.Detail)
		}
	}
}

func TestDellPfWords(t *testing.T) {
	st := "Disconnected"
	sds := DiagItem{Name: "sds-01", Checks: []Check{{Label: "SDS state", Unit: "text", State: "bad", Note: st}}}
	newSDS := DiagItem{Name: "sds-05", Checks: []Check{{Label: "Rebalance traffic on this SDS", Unit: "MB/s", Now: fp(200), State: "warn", Note: "71% of the pool's rebalance moves data to or from this SDS"}}}
	d := &Diagnosis{Hops: []DiagHop{{Key: "pf-disk", Items: []DiagItem{sds, newSDS}}}}
	pool := &DiagItem{Name: "SP_ESX", Sub: "pool on pflex-01"}
	vol := &DiagItem{Name: "vol_ds_pf_02"}
	if f := pfFailedSDS(d); f == nil || f.Name != "sds-01" {
		t.Fatal("failed SDS not found")
	}
	title, _, next := pfRebuildWords(d, pool, &Check{Now: fp(401)}, vol, &Check{Now: fp(8)}, pfFailedSDS(d))
	if !strings.Contains(title, "SDS sds-01 is disconnected") || !strings.Contains(next[0], "Bring SDS sds-01 back") {
		t.Errorf("rebuild: %q / %q", title, next[0])
	}
	title, detail, _ := pfRebalanceWords(d, pool, &Check{Now: fp(280)})
	if !strings.Contains(title, "onto SDS sds-05") || !strings.Contains(detail, "71%") {
		t.Errorf("rebalance: %q / %q", title, detail)
	}
	d.dell = &dellDiag{pfLoud: map[string]*dellCulprit{"pflex-01/SP_ESX": {Kind: "volume", Name: "vol_ds_pf_07", Now: 45000, Norm: 1000, Unit: "IOPS", Share: 60, VM: "pf-app-031", VC: "vcsa-prod-02", VMNow: 44000, VMNorm: 900}}}
	title, detail, next = pfPoolLoadWords(d, pool, &Check{Note: "×2.4 its normal (reads + writes)"})
	if !strings.Contains(title, "volume vol_ds_pf_07 (VM pf-app-031) drives it") || !strings.Contains(detail, "60% of the pool's") || !strings.Contains(next[0], "pf-app-031") {
		t.Errorf("pool load: %q / %q / %q", title, detail, next)
	}
	// The hop's one-line summary shows a state's text, not "unknown".
	h := DiagHop{Key: "pf-disk", Items: []DiagItem{sds}}
	if w := hopWhy(&h, nil); w != "" && strings.Contains(w, "unknown") {
		t.Errorf("hop why: %q", w)
	}
}
