package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestBuildFreshness(t *testing.T) {
	now := time.Date(2026, 12, 7, 21, 35, 0, 0, time.Local)
	ts := func(ago time.Duration) *int64 { v := now.Add(-ago).Unix(); return &v }
	f := func(v float64) *float64 { return &v }
	src := &sourcesResp{Sources: []SourceStatus{
		{Name: "unis01", Type: "unisphere", Interval: "5m", LastSuccess: ts(21 * time.Minute), LagSeconds: f(240)},
		{Name: "unis02", Type: "unisphere", Interval: "5m", LastSuccess: ts(2 * time.Minute), LagSeconds: f(90)},
		{Name: "aria-01", Type: "aria", Interval: "5m", LastSuccess: ts(4 * time.Minute), LagSeconds: f(480)},  // 12 min: fresh
		{Name: "aria-02", Type: "aria", Interval: "5m", LastSuccess: ts(10 * time.Minute), LagSeconds: f(420)}, // 17 min: stale
		{Name: "mds-a1", Type: "mds", Interval: "5m", LastSuccess: ts(16 * time.Minute)},
		{Name: "pflex-1", Type: "powerflex", Interval: "5m"},                                            // never succeeded: unknown, not stale
		{Name: "pflex-2", Type: "powerflex", Interval: "5m", Status: "failing", Why: "never succeeded"}, // never answered and failing: stale
		{Name: "ucs-central", Type: "ucs", Interval: "24h", LastSuccess: ts(20 * time.Hour)},
		{Name: "/kuparashit", Type: "kuparashit", Interval: "on change", LastSuccess: ts(30 * time.Hour)},
	}}
	objs := &topology.SourceObjects{Arrays: map[string]string{"000197900412": "unis01", "000197900413": "unis01", "000197900500": "unis02"}}
	got := buildFreshness(src, objs, func(string) time.Duration { return 5 * time.Minute }, now)

	by := map[string]SourceAge{}
	for _, a := range got.Sources {
		by[a.Name] = a
	}
	for _, tc := range []struct {
		name  string
		stale bool
		note  string
	}{
		{"unis01", true, "PowerMax 000197900412, 000197900413 numbers are 25 min old (Unisphere unis01 last answered 21:14 pinned)"},
		{"unis02", false, ""},
		{"aria-01", false, ""},
		{"aria-02", true, "VM latency and IOPS numbers are 17 min old (Aria aria-02 last answered 21:25 pinned)"},
		{"mds-a1", true, "Switch mds-a1 numbers are 16 min old (MDS mds-a1 last answered 21:19 pinned)"},
		{"pflex-1", false, ""},
		{"pflex-2", true, "PowerFlex gateway pflex-2 has never answered (never succeeded)"},
		{"ucs-central", false, ""},
		{"/kuparashit", true, "vCenter exports /kuparashit numbers are 30 h old"},
	} {
		a := by[tc.name]
		if a.Stale != tc.stale || !strings.HasPrefix(a.Note, tc.note) {
			t.Errorf("%s: stale %v note %q, want %v %q", tc.name, a.Stale, a.Note, tc.stale, tc.note)
		}
	}
	if got.StaleCount != 5 || !got.Sources[0].Stale || got.Sources[len(got.Sources)-1].Stale {
		t.Errorf("count %d, order %+v", got.StaleCount, got.Sources)
	}
	if n := got.note([]string{"unisphere", "powerflex"}); !strings.Contains(n, "PowerMax 000197900412") || strings.Contains(n, "Switch") {
		t.Errorf("note: %q", n)
	}
	if n := got.note([]string{"powerflex"}); n != "PowerFlex gateway pflex-2 has never answered (never succeeded)" {
		t.Errorf("powerflex note: %q", n)
	}
}

func TestStaleAfterOverride(t *testing.T) {
	t.Cleanup(func() { SetStaleAfter(nil) })
	if staleLimit("unisphere", 5*time.Minute) != 10*time.Minute || staleLimit("newtype", 10*time.Minute) != 30*time.Minute {
		t.Fatal("defaults")
	}
	SetStaleAfter(map[string]config.Duration{"unisphere": {Duration: 30 * time.Minute}})
	if staleLimit("unisphere", 5*time.Minute) != 30*time.Minute || staleLimit("aria", 5*time.Minute) != 15*time.Minute {
		t.Fatal("override")
	}
}

// TestDemoFreshness: the demo plants one stale source (unis04, 25 min behind);
// /api/freshness names it and its arrays, and AI answers that use Unisphere
// numbers start with the stale line.
func TestDemoFreshness(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 80, VMs: 600})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	var srcs []config.Source
	var ds []demo.Source
	add := func(typ, name string) {
		s := config.Source{Name: name, Type: typ}
		s.Interval.Duration = 5 * time.Minute
		srcs = append(srcs, s)
		ds = append(ds, demo.Source{Type: typ, Name: name})
	}
	add("aria", "aria-01")
	for i := 1; i <= 5; i++ {
		add("unisphere", fmt.Sprintf("unis%02d", i))
	}
	for _, sw := range e.MDS {
		add("mds", sw)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e, Sources: ds})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList(srcs)}
	h := srv.Handler()
	var f freshnessResp
	if code := get(t, h, "/api/freshness", &f); code != 200 {
		t.Fatalf("freshness %d", code)
	}
	if f.StaleCount != 1 || f.Sources[0].Name != "unis04" || len(f.Sources[0].Covers) == 0 || !strings.Contains(f.Sources[0].Note, "numbers are 25 min old (Unisphere unis04") {
		t.Fatalf("freshness: %d stale, first %+v", f.StaleCount, f.Sources[0])
	}
	for _, a := range f.Sources[0].Covers {
		if f.Arrays[a] != "unis04" {
			t.Errorf("array %s maps to %q", a, f.Arrays[a])
		}
	}
	text, isErr, err := srv.RunTool(context.Background(), "capacity", map[string]any{"limit": 1})
	if err != nil || isErr || !strings.HasPrefix(text, "Stale data: PowerMax ") {
		t.Errorf("capacity tool: %v %v %.120s", err, isErr, text)
	}
	text, _, _ = srv.RunTool(context.Background(), "fabric_health", nil)
	if strings.HasPrefix(text, "Stale data") {
		t.Errorf("fabric_health marked stale: %.120s", text)
	}
}

// An Aria that answers while one of its vCenter adapters stopped collecting:
// that vCenter is late (its own newest numbers are old), the others are not,
// and only its VMs count as without live numbers. A vCenter two Arias report
// belongs to the one with its newer numbers.
func TestFreshnessAriaLateVCenter(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	ts := func(ago time.Duration) *int64 { v := now.Add(-ago).Unix(); return &v }
	f := func(v float64) *float64 { return &v }
	src := &sourcesResp{Sources: []SourceStatus{
		{Name: "aria-1", Type: "aria", Interval: "5m", LastSuccess: ts(2 * time.Minute), LagSeconds: f(300)},
		{Name: "aria-2", Type: "aria", Interval: "5m", LastSuccess: ts(3 * time.Minute), LagSeconds: f(300)},
	}}
	fr := buildFreshness(src, &topology.SourceObjects{}, func(string) time.Duration { return 5 * time.Minute }, now)
	at := func(ago time.Duration) float64 { return float64(now.Add(-ago).Unix()) }
	fr.setAria(map[string][]string{"aria-1": {"vc01", "vc07", "vc09"}, "aria-2": {"vc09"}},
		map[string]float64{
			"aria-1\x00vc01": at(7 * time.Minute),
			"aria-1\x00vc07": at(50 * time.Minute), // adapter stopped
			"aria-1\x00vc09": at(60 * time.Minute), // old Aria of vc09, being retired
			"aria-2\x00vc09": at(6 * time.Minute),
		}, now)
	var a1 SourceAge
	for _, a := range fr.Sources {
		if a.Name == "aria-1" {
			a1 = a
		}
	}
	if a1.Stale || len(a1.LateVCs) != 1 || a1.LateVCs["vc07"] != 3000 {
		t.Fatalf("aria-1: stale %v late %v, want only vc07 late by 50 min", a1.Stale, a1.LateVCs)
	}
	if fr.Aria["vc09"] != "aria-2" {
		t.Errorf("vc09 reported by %q, want aria-2 (newer numbers)", fr.Aria["vc09"])
	}
	as := fr.ariaStale()
	if !as.covers("vc07") || as.covers("vc01") || as.covers("vc09") || as.all {
		t.Errorf("stale vCenters %v all %v, want vc07 only", as.vcs, as.all)
	}
	if want := now.Add(-50 * time.Minute); !as.since.Equal(want) {
		t.Errorf("as of %v, want %v (vc07's newest)", as.since, want)
	}
}
