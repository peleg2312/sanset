package api

import (
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// A vCenter a vcenter source fed in the last 15 minutes is vCenter's, not
// Aria's: a down Aria must not mark its VMs stale (bad-day estate: vc04 fed
// by vCenter showed "Stale: VM latency ... vc04 (aria-1)" during an Aria 503).
func TestFreshnessVCenterFedNotAria(t *testing.T) {
	now := time.Date(2026, 12, 12, 13, 40, 0, 0, time.Local)
	ts := func(ago time.Duration) *int64 { v := now.Add(-ago).Unix(); return &v }
	src := &sourcesResp{Sources: []SourceStatus{
		{Name: "aria-1", Type: "aria", Interval: "5m", LastSuccess: ts(25 * time.Minute), Status: "failing", Error: "503"},
		{Name: "vc04-direct", Type: "vcenter", Interval: "5m", LastSuccess: ts(3 * time.Minute)},
		{Name: "vc05", Type: "vcenter", Interval: "5m", LastSuccess: ts(40 * time.Minute)}, // stopped: Aria's numbers are stored again
	}}
	f := buildFreshness(src, &topology.SourceObjects{}, func(string) time.Duration { return 5 * time.Minute }, now)
	f.setVCenter(map[string][]string{"vc04-direct": {"vc04"}}, now)
	f.setAria(map[string][]string{"aria-1": {"vc02", "vc04.corp.local", "vc05"}}, nil, now)

	if f.VCenter["vc04"] != "vc04-direct" || len(f.VCenter) != 1 {
		t.Fatalf("VCenter %v, want only vc04 -> vc04-direct", f.VCenter)
	}
	if _, ok := f.Aria["vc04.corp.local"]; ok {
		t.Errorf("vc04 is still Aria's: %v", f.Aria)
	}
	var aria SourceAge
	for _, a := range f.Sources {
		if a.Name == "aria-1" {
			aria = a
		}
	}
	if strings.Join(aria.Covers, ",") != "vc02,vc05" || strings.Join(aria.ByVCenter, ",") != "vc04.corp.local" {
		t.Errorf("aria-1 covers %v, by vCenter %v", aria.Covers, aria.ByVCenter)
	}
	if strings.Contains(aria.Note, "vc04") {
		t.Errorf("note blames Aria for vc04: %q", aria.Note)
	}
	as := f.ariaStale()
	if as.covers("vc04") || as.covers("vc04.corp.local") || !as.covers("vc02") || !as.covers("vc05") {
		t.Errorf("ariaStale %+v", as)
	}

	// Every vCenter of the Aria fed by vCenter: nothing is stale because of it,
	// and it is not read as an Aria of unknown reach (which covered every VM).
	f2 := buildFreshness(src, &topology.SourceObjects{}, func(string) time.Duration { return 5 * time.Minute }, now)
	f2.setVCenter(map[string][]string{"vc04-direct": {"vc04"}}, now)
	f2.setAria(map[string][]string{"aria-1": {"vc04"}}, nil, now)
	as = f2.ariaStale()
	if as.down() || as.covers("vc04") {
		t.Errorf("all fed by vCenter, still down: %+v", as)
	}
	for _, a := range f2.Sources {
		if a.Name == "aria-1" && (len(a.Covers) != 0 || !strings.Contains(a.Note, "no VM numbers depend on it")) {
			t.Errorf("aria-1 covers %v note %q", a.Covers, a.Note)
		}
	}

	// An Aria whose reach is unknown leaves the fed vCenters alone too.
	f3 := buildFreshness(src, &topology.SourceObjects{}, func(string) time.Duration { return 5 * time.Minute }, now)
	f3.setVCenter(map[string][]string{"vc04-direct": {"vc04"}}, now)
	f3.setAria(nil, nil, now)
	as = f3.ariaStale()
	if as.covers("vc04") || !as.covers("vc02") {
		t.Errorf("unknown reach: %+v", as)
	}
}

// Harvest's NetApp clusters are read hourly: their row says "1h" while
// interval() (configured sources only) said 5 min, so 18 fresh clusters
// were marked stale at 15 minutes.
func TestFreshnessUsesRowInterval(t *testing.T) {
	now := time.Date(2026, 12, 12, 13, 40, 0, 0, time.Local)
	ts := func(ago time.Duration) *int64 { v := now.Add(-ago).Unix(); return &v }
	src := &sourcesResp{Sources: []SourceStatus{
		{Name: "ntap-02", Type: "harvest", Interval: "1h", LastSuccess: ts(40 * time.Minute)},
		{Name: "ntap-03", Type: "harvest", Interval: "1h", LastSuccess: ts(4 * time.Hour)},
	}}
	f := buildFreshness(src, &topology.SourceObjects{}, func(string) time.Duration { return 5 * time.Minute }, now)
	if f.StaleCount != 1 {
		t.Fatalf("stale count %d, want 1 (only ntap-03): %+v", f.StaleCount, f.Sources)
	}
	for _, a := range f.Sources {
		if a.Name == "ntap-02" && (a.Stale || a.LimitSeconds != 3*3600) {
			t.Errorf("ntap-02 stale %v limit %v", a.Stale, a.LimitSeconds)
		}
	}
}
