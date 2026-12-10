package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// A report with a site picked counts that site only (it said the estate's numbers before).
func TestReportSiteCounts(t *testing.T) {
	if testing.Short() {
		t.Skip("full demo estate")
	}
	a := newAbsent(t, absentCase{"all", absentKinds})
	pools := func(site string) (float64, bool) {
		u := "/api/report"
		if site != "" {
			u += "?site=" + site
		}
		code, b := a.do(t, "GET", u, nil)
		if code != 200 {
			t.Fatalf("%s: %d %s", u, code, b)
		}
		var r Report
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		for _, s := range r.Sections {
			if s.ID == "capacity" {
				for _, c := range s.Counts {
					if c.Label == "Pools" {
						return c.N, true
					}
				}
			}
		}
		return 0, false
	}
	all, ok := pools("")
	if !ok || all == 0 {
		t.Skip("demo has no capacity pools")
	}
	sum := 0.0
	for _, s := range []string{"maof", "fn"} {
		n, _ := pools(s)
		if n >= all {
			t.Errorf("site %s counts %v pools, the estate %v", s, n, all)
		}
		sum += n
	}
	if sum > all {
		t.Errorf("sites together count %v pools, more than the estate's %v", sum, all)
	}
}

func TestReportAtSiteCuts(t *testing.T) {
	names := map[string]string{"sw1": "a", "sw2": "b", "arr1": "a", "arr2": "b"}
	here := func(v string) bool { return atSiteName(v, "a", names) }
	r := replAtSite(&replSet{Items: []ReplItem{
		{Kind: "srdf", System: "arr1", Severity: "crit"}, {Kind: "srdf", System: "arr2", Severity: "crit"},
		{Kind: "snapmirror", System: "unknown", Severity: "warn"},
	}}, here)
	if r.SRDF.Total != 1 || r.SRDF.Crit != 1 || r.SnapMirror.Warn != 1 || len(r.Items) != 2 {
		t.Errorf("replication cut: %+v", r)
	}
	p := protAtSite(&protResp{Items: []ProtGap{{Platform: "powermax", System: "arr1", Bytes: 5}, {Platform: "powermax", System: "arr2", Bytes: 7}}}, here)
	if p.Counts["powermax"].Gaps != 1 || p.Counts["powermax"].Bytes != 5 || p.Total != 1 {
		t.Errorf("protection cut: %+v", p)
	}
}

// "No pool fills" and "nothing idle" are verdicts only with numbers behind them.
func TestReportNoDataVerdicts(t *testing.T) {
	for _, c := range []struct {
		name  string
		pools []Pool
		want  string
	}{
		{"no pools", nil, "No pool numbers"},
		{"only stale", []Pool{{Platform: "powermax", Array: "A", Name: "SRP", Used: 10, Total: 100, Stale: true}}, "has a forecast yet"},
		{"only new", []Pool{{Platform: "powermax", Array: "A", Name: "SRP", Used: 10, Total: 100, New: true}}, "has a forecast yet"},
		{"forecast, calm", []Pool{{Platform: "powermax", Array: "A", Name: "SRP", Used: 10, Total: 100}}, "No pool is full"},
	} {
		in := &reportIn{day: reportDay{Today: true}, capa: &capacityResp{Pools: c.pools}}
		if got := capacitySection(in).Summary; !strings.Contains(strings.ToLower(got), strings.ToLower(c.want)) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	in := &reportIn{day: reportDay{Today: true}, idle: &idleSet{Totals: map[string]IdleTotal{}, NoData: map[string]int{"powermax": 4}}}
	if got := reclaimSection(in).Summary; !strings.Contains(got, "judged idle") {
		t.Errorf("reclaim with no numbers: %q", got)
	}
}
