package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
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

// Two owners on one volume is a critical on the storage system, so Health
// and Home list it; an unmapped volume ESXi uses only warns.
func TestTwoOwnersProblem(t *testing.T) {
	set := buildHealth(healthInputs{
		pflex: map[string]string{"pf01": "p1"},
		findings: []topology.Finding{
			{Check: "volume_two_owners", Object: "pf01/shared", Detail: "2 OpenShift clusters: PVs a pv1, b pv2", Refs: []string{"pflex:pf01", "ocp:a", "ocp:b"}},
			{Check: "volume_two_owners", Object: "pf01/vmfs", Detail: "OpenShift and ESXi", Refs: []string{"lun:eui.x", "pflex:pf01", "ocp:a"}},
			{Check: "volume_two_owners", Object: "000120000001 0A1", Detail: "OpenShift and ESXi", Refs: []string{"lun:naa.x", "array:000120000001", "ocp:a"}},
			{Check: "pflex_unmapped_in_use", Object: "eui.y", Detail: "mapped to no SDC", Refs: []string{"lun:eui.y"}},
		},
		notes: map[string][]string{},
	})
	pf := set.by[hkey(hkPowerFlex, "pf01")]
	if pf == nil || len(pf.Deductions) != 1 || pf.Deductions[0].Severity != "crit" || pf.Deductions[0].Category != catProt ||
		pf.Deductions[0].Title != "Two owners write to one volume (2)" || pf.Color != "poor" {
		t.Fatalf("pf01: %+v", pf)
	}
	ps := buildProblems(set)
	if len(ps) != 1 || ps[0].Rule != "check:volume_two_owners" || ps[0].Count != 2 || !strings.HasPrefix(ps[0].Title, "Volumes with two owners") ||
		ps[0].Link != "/checks?open=volume_two_owners" {
		t.Fatalf("problems %+v", ps)
	}
}

// The browser demo shows both storage faults: a PowerFlex volume bound in
// two OpenShift clusters (a Home critical) and a PowerFlex datastore that
// lost its SDC mappings (a risk and a check).
func TestDemoStorageFaults(t *testing.T) {
	_, h := aiDemo(t)
	var checks checksResp
	get(t, h, "/api/checks", &checks)
	open := map[string]int{}
	for _, c := range checks.Checks {
		open[c.ID] = c.Open
	}
	if open["volume_two_owners"] != 1 || open["pflex_unmapped_in_use"] != 1 {
		t.Errorf("open findings: two owners %d, unmapped in use %d; want 1 and 1", open["volume_two_owners"], open["pflex_unmapped_in_use"])
	}
	var ps problemsResp
	get(t, h, "/api/problems", &ps)
	found := false
	for _, p := range ps.Problems {
		found = found || p.Rule == "check:volume_two_owners"
	}
	if !found {
		t.Errorf("Home criticals miss the two-owner volume: %+v", ps.Problems)
	}
}
