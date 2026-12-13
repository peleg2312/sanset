package api

import (
	"context"
	"math"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// One normal (UX audit F54, F90): the hour-of-week normal first, then the
// stored 4-week median, then (storage groups) the live one. A kind with
// stored baselines and none for the object is too young: no normal.
func TestLatNormsOrder(t *testing.T) {
	n := &latNorms{
		seas: map[string]Normal{normKey("sg", "0412", "SG_A"): {Mean: 0.75}},
		st:   &storedSet{obj: map[string]float64{"sg\x000412\x00SG_A": 0.66, "sg\x000412\x00SG_B": 0.9}, kinds: map[string]bool{"sg": true}},
		live: map[string]float64{"0412/SG_C": 2},
	}
	for _, c := range []struct {
		kind, sys, id string
		v             float64
		ok            bool
	}{
		{"sg", "0412", "SG_A", 0.75, true}, // seasonal beats stored
		{"sg", "0412", "SG_B", 0.9, true},  // stored
		{"sg", "0412", "SG_C", 0, false},   // stored kind, none for it: too young (live not asked)
		{"pflex", "pf1", "v1", 0, false},   // nothing known
	} {
		v, ok := n.get(c.kind, c.sys, c.id)
		if v != c.v || ok != c.ok {
			t.Errorf("%s %s: %v %v, want %v %v", c.kind, c.id, v, ok, c.v, c.ok)
		}
	}
	n.st = nil
	if v, ok := n.get("sg", "0412", "SG_C"); !ok || v != 2 {
		t.Errorf("live normal when none stored: %v %v", v, ok)
	}
	var nilN *latNorms
	if _, ok := nilN.get("sg", "a", "b"); ok {
		t.Error("nil normals know something")
	}
}

// An SRP's problem rolls up from its storage groups (UX audit F80): one
// slow group makes the pool worth a look, with a link to that group, in
// the words of the array page's health line.
func TestSRPProblemRollsUpFromSG(t *testing.T) {
	lats := []unitLat{
		judgeLat(unitLat{ID: "SG_GEN_01", Now: 0.6, Normal: 0.5, Known: true, Level: "Diamond"}),
		judgeLat(unitLat{ID: "SG_GEN_09", Now: 5.7, Normal: 0.9, Known: true, Level: "Diamond"}),
		judgeLat(unitLat{ID: "SG_GEN_02", Now: 0.8, Normal: 0.7, Known: true}),
	}
	sortLats(lats)
	if lats[0].ID != "SG_GEN_09" || !lats[0].Slow || !lats[0].OverSLO {
		t.Fatalf("worst first: %+v", lats[0])
	}
	l, w, ok := memberLatLine("000197900523", lats, "storage groups")
	if !ok || w.ID != "SG_GEN_09" {
		t.Fatalf("no roll-up: %+v", l)
	}
	if l.Tone != "warn" {
		t.Errorf("tone %q: one slow member makes the pool worth a look, not broken", l.Tone)
	}
	if l.Href != "/o/pmax-sg?array=000197900523&sg=SG_GEN_09" {
		t.Errorf("href %q", l.Href)
	}
	for _, want := range []string{"1 of 3 storage groups is slow", "SG_GEN_09: 5.7 ms write latency, ×6.3 its normal 0.9 ms", "Diamond service level expects about 0.6 ms"} {
		if !strings.Contains(l.Text, want) {
			t.Errorf("%q lacks %q", l.Text, want)
		}
	}
	// As the SRP page's verdict.
	p := &ObjPage{Problems: []ObjLine{l}, Metrics: []ObjMetric{{Key: "rt", Label: "Response time", Unit: "ms", Now: fp(0.68), Tone: "ok"}}}
	v := objVerdictFrom(p)
	if v.Tone != "warn" || !strings.HasPrefix(v.Title, "Worth a look: 1 of 3 storage groups is slow") || len(v.Lines) == 0 || v.Lines[0].Href == "" {
		t.Errorf("SRP verdict %+v", v)
	}
	// Nothing slow, nothing over its level: no line.
	if _, _, ok := memberLatLine("a", lats[1:], "storage groups"); ok {
		t.Error("a line with no slow group")
	}
}

// A director that is not busy says the cause is elsewhere (UX audit F81).
func TestServedLineNotTheCause(t *testing.T) {
	lats := []unitLat{judgeLat(unitLat{ID: "SG_GEN_09", Now: 5.7, Normal: 0.9, Known: true})}
	l, ok := servedLine("a", lats, &ObjMetric{Key: "busy", Now: fp(29), Tone: "ok"}, "director")
	if !ok || !strings.HasPrefix(l.Text, "Busy is fine (29%), but 1 of 1 storage groups it serves is slow") || !strings.HasSuffix(l.Text, "the cause is not this director") {
		t.Errorf("%+v", l)
	}
	l, _ = servedLine("a", lats, &ObjMetric{Key: "busy", Now: fp(91), Tone: "crit"}, "director")
	if !strings.Contains(l.Text, "This director is 91% busy") || !strings.Contains(l.Text, "part of the cause") {
		t.Errorf("busy: %q", l.Text)
	}
}

// The health line and the object pages write the same numbers alike.
func TestLatTextWords(t *testing.T) {
	u := judgeLat(unitLat{ID: "x", Now: 10.44, Normal: 0.7535, Known: true})
	if got := latText(u); got != "10.4 ms write latency, ×14 its normal 0.8 ms" {
		t.Errorf("%q", got)
	}
	if got := latText(judgeLat(unitLat{ID: "x", Now: 9})); got != "9.0 ms write latency, normal not known yet" {
		t.Errorf("%q", got)
	}
	if latTone(u) != "crit" || latTone(judgeLat(unitLat{Now: 0.5, Normal: 0.4, Known: true})) != "" {
		t.Error("tones")
	}
}

// The array-load verdict counts its pools past a limit (UX audit F68).
func TestLoadVerdictPools(t *testing.T) {
	pools := []ObjRow{
		{Cells: []ObjCell{{Text: "aggr1_28", Href: "/o/netapp-aggr?aggr=aggr1_28&cluster=c"}, {}, {}, {}, {}, {Text: "headroom 131% used, disks 87% busy", Tone: "crit"}}},
		{Cells: []ObjCell{{Text: "aggr1_01"}, {}, {}, {}, {}, {Text: ""}}},
	}
	p := &ObjPage{}
	v := loadVerdict(p, 4, 1, pools)
	if v.Tone != "crit" || v.Title != "1 pool past a limit and 1 front-end port busy" {
		t.Errorf("%+v", v)
	}
	if len(p.Problems) != 1 || p.Problems[0].Href == "" || !strings.Contains(p.Problems[0].Text, "aggr1_28") {
		t.Errorf("%+v", p.Problems)
	}
	if v := loadVerdict(&ObjPage{}, 4, 0, pools[1:]); v.Tone != "ok" {
		t.Errorf("%+v", v)
	}
}

// An aggregate's verdict names its slowest volume with a link, and its
// node's consistency points (UX audit F60, F76).
func TestNAAggrMoreLines(t *testing.T) {
	ms := []ObjMetric{
		{Key: "wlat_worst", Now: fp(7.9), Normal: fp(0.67), Tone: "warn"},
		{Key: "lat", Now: fp(6.3), Tone: "warn"},
		{Key: "cp", Now: fp(98), Tone: "crit"},
		{Key: "b2b", Now: fp(6), Tone: "warn"},
		{Key: "headroom", Now: fp(124), Tone: "crit"},
		{Key: "disk", Now: fp(20), Tone: "ok"},
	}
	lines := naAggrMoreLines(ms, "ntap-01", "aggr1_02", "ntap-01-02",
		map[string]float64{"svm_esx/vol_esx_network": 6.37, "svm_esx/vol_a": 0.4},
		map[string]float64{"svm_esx/vol_esx_network": 7.9, "svm_esx/vol_b": 0.5})
	if len(lines) != 4 {
		t.Fatalf("%d lines: %+v", len(lines), lines)
	}
	if !strings.Contains(lines[0].Text, "vol_esx_network 7.9 ms") || lines[0].Href != naVolHref("ntap-01", "svm_esx", "vol_esx_network") {
		t.Errorf("worst volume: %+v", lines[0])
	}
	if lines[1].Href != naNodeHref("ntap-01", "ntap-01-02") || !strings.Contains(lines[1].Text, "98%") {
		t.Errorf("cp: %+v", lines[1])
	}
	if !strings.Contains(lines[2].Text, "6 a minute") {
		t.Errorf("b2b: %+v", lines[2])
	}
	if lines[3].Tone != "info" || !strings.Contains(lines[3].Text, "only 20% busy") {
		t.Errorf("headroom vs disks: %+v", lines[3])
	}
}

// The same storage group shows the same normal on the array page and its
// own page (UX audit F54, F90), and a slow group rolls up to its SRP.
func TestOneNormalDemo(t *testing.T) {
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
	var list struct{ Arrays []ArrayRow }
	if code := get(t, h, "/api/arrays?platform=powermax", &list); code != 200 {
		t.Fatalf("arrays: %d", code)
	}
	checked := 0
	for _, a := range list.Arrays {
		if a.Worst == "" || a.WorstNormal == nil || a.Slow == 0 {
			continue
		}
		var sg ObjPage
		if code := get(t, h, "/api/obj/pmax-sg?"+url.Values{"array": {a.Name}, "sg": {a.Worst}}.Encode(), &sg); code != 200 {
			t.Fatalf("sg page: %d", code)
		}
		m := metricOf(sg.Metrics, "wrt")
		if m == nil || m.Normal == nil || math.Abs(*m.Normal-*a.WorstNormal) > 1e-9 {
			t.Errorf("%s %s: array normal %v, group page %+v", a.Name, a.Worst, *a.WorstNormal, m)
		}
		var srp ObjPage
		if code := get(t, h, "/api/obj/pmax-srp?"+url.Values{"array": {a.Name}}.Encode(), &srp); code != 200 {
			t.Fatalf("srp page: %d", code)
		}
		if srp.Verdict.Tone == "ok" {
			t.Errorf("%s: SRP normal with %s slow: %+v", a.Name, a.Worst, srp.Verdict)
		}
		linked := false
		for _, pr := range srp.Problems {
			linked = linked || strings.Contains(pr.Href, "sg=")
		}
		if !linked {
			t.Errorf("%s: SRP problems do not link a group: %+v", a.Name, srp.Problems)
		}
		if checked++; checked >= 2 {
			break
		}
	}
	if checked == 0 {
		t.Fatal("no PowerMax array with a slow group in the demo")
	}
}
