package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Replication, switch-health and capacity criticals reach Home; slow storage
// (from the estate) and warnings do not come through here.
func TestBuildProblems(t *testing.T) {
	set := buildHealth(healthInputs{
		arrays: map[string]string{"0412": "u1", "0500": "u1"},
		pflex:  map[string]string{"pf01": "p1", "pf02": "p1"},
		ins:    &insightsResp{SlowRatio: 2, offAll: []OffNormal{{Kind: "sg", System: "0412", ID: "SG_A", NowMs: 30, NormalMs: 1, Ratio: 30}}},
		capr: &capacityResp{Pools: []Pool{
			{Platform: "powerflex", Array: "pf01", Name: "sp1", Used: 100, Total: 100},
			{Platform: "powerflex", Array: "pf01", Name: "sp2", Used: 99, Total: 100},
			{Platform: "powerflex", Array: "pf02", Name: "sp1", Used: 100, Total: 100},
			{Platform: "powermax", Array: "0412", Name: "SRP_1", Used: 88, Total: 100}, // warn only
		}},
		repl:  &replSet{Items: []ReplItem{{Kind: "srdf", Platform: "PowerMax", Severity: "crit", System: "0500", Text: "SRDF group 12 suspended"}}},
		sh:    &switchHealthResp{Switches: []SwitchHealth{{Switch: "mds-a01", Checks: []mds.Check{{Name: "cores", Title: "Core file", State: "fail", Reason: "core file from 2026-12-01"}}}}},
		notes: map[string][]string{},
	})
	ps := buildProblems(set)
	got := map[string]Problem{}
	for _, p := range ps {
		got[p.Rule] = p
	}
	if len(ps) != 3 {
		t.Fatalf("%d problems, want 3 (pools, SRDF, core file): %+v", len(ps), ps)
	}
	if p := got["pool_runway"]; p.Count != 2 || !strings.Contains(p.Title, "Pools full") || ps[0].Rule != "pool_runway" {
		t.Errorf("pools: %+v (want 2 systems, listed first)", p)
	}
	if p := got["srdf"]; p.Count != 1 || p.Title != "PowerMax 0500: SRDF problem" || p.Detail != "SRDF group 12 suspended" {
		t.Errorf("srdf: %+v", p)
	}
	if p := got["switch_cores"]; p.Count != 1 || !strings.HasPrefix(p.Title, "mds-a01: ") {
		t.Errorf("core file: %+v", p)
	}
	if _, ok := got["slow_storage"]; ok {
		t.Error("slow storage comes from the estate, not here")
	}
}
