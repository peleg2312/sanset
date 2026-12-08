package api

import (
	"sort"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

func ded(cat, sev string) HealthDeduction {
	return HealthDeduction{Category: cat, Severity: sev, Points: sevPoints[sev]}
}

func TestScoreObject(t *testing.T) {
	for _, c := range []struct {
		name         string
		ds           []HealthDeduction
		score        int
		color, worst string
	}{
		{"nothing open", nil, 100, "good", ""},
		{"one info", []HealthDeduction{ded(catConfig, "info")}, 98, "good", catConfig},
		{"one warning", []HealthDeduction{ded(catCap, "warn")}, 90, "fair", catCap},
		{"one critical", []HealthDeduction{ded(catProt, "crit")}, 70, "poor", catProt},
		{"worst category sets the colour, not the total", []HealthDeduction{ded(catPerf, "warn"), ded(catCap, "warn"), ded(catConfig, "warn"), ded(catComp, "warn")}, 60, "fair", catPerf},
		{"worst category is the lowest", []HealthDeduction{ded(catPerf, "warn"), ded(catComp, "crit")}, 60, "poor", catComp},
		{"two warnings in one category", []HealthDeduction{ded(catPerf, "warn"), ded(catPerf, "warn"), ded(catPerf, "warn")}, 70, "poor", catPerf},
		{"floor at 0", []HealthDeduction{ded(catPerf, "crit"), ded(catPerf, "crit"), ded(catProt, "crit"), ded(catComp, "crit")}, 0, "poor", catPerf},
		{"infos stay good up to 2", []HealthDeduction{ded(catComp, "info"), ded(catComp, "info")}, 96, "good", catComp},
		{"three infos are fair", []HealthDeduction{ded(catComp, "info"), ded(catComp, "info"), ded(catComp, "info")}, 94, "fair", catComp},
	} {
		t.Run(c.name, func(t *testing.T) {
			score, cats, color, worst := scoreObject(c.ds)
			if score != c.score || color != c.color || worst != c.worst || len(cats) != len(healthCats) {
				t.Errorf("got %d %s %s (%d categories), want %d %s %s", score, color, worst, len(cats), c.score, c.color, c.worst)
			}
		})
	}
}

func TestTopIssueIsInWorstCategory(t *testing.T) {
	d := func(cat, sev, title string) HealthDeduction {
		x := ded(cat, sev)
		x.Title = title
		return x
	}
	for _, c := range []struct {
		name string
		ds   []HealthDeduction
		want string
	}{
		{"nothing open", nil, ""},
		{"one issue", []HealthDeduction{d(catPerf, "warn", "slow groups")}, "slow groups"},
		// PMAX ...0001 on the bad day: worst "Data protection" (two criticals), top issue was the slow groups.
		{"worst category wins over the single costliest", []HealthDeduction{d(catPerf, "crit", "14 storage groups slow"), d(catProt, "crit", "SRDF suspended"), d(catProt, "warn", "snapshots piling up")}, "SRDF suspended"},
		{"costliest inside the worst category", []HealthDeduction{d(catPerf, "crit", "a"), d(catPerf, "warn", "b")}, "a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sort.SliceStable(c.ds, func(i, j int) bool { return c.ds[i].Points > c.ds[j].Points })
			_, _, _, worst := scoreObject(c.ds)
			if got := topIssue(c.ds, worst); got != c.want {
				t.Errorf("top = %q (worst %s), want %q", got, worst, c.want)
			}
		})
	}
}

func TestBuildHealth(t *testing.T) {
	days := 20.0
	in := healthInputs{
		objs:     &topology.HealthObjects{Hosts: map[string]string{"vc1/esx1": "c1", "vc1/esx2": "c1"}, VMHosts: map[string]string{"vc1/vm1": "vc1/esx2"}},
		arrays:   map[string]string{"0412": "unis01", "0500": "unis02"},
		ontap:    map[string]string{"ntap-01": "harvest", "ntap-02": "harvest"}, // ntap-02: no capacity, no latency, still counted
		switches: []topology.Switch{{Name: "mds-a"}, {Name: "mds-b"}},
		findings: []topology.Finding{
			{Check: "host_one_fabric", Object: "vc1/esx1", Detail: "fabric A only", Refs: []string{"host:vc1/esx1"}},
			{Check: "vm_one_fabric", Object: "vc1/vm1", Detail: "one fabric", Refs: []string{"vm:vc1/vm1"}},
			{Check: "zone_no_target", Object: "A/z1", Refs: []string{"fabric:A"}}, // no host: not scored
		},
		ins: &insightsResp{SlowRatio: 2, offAll: []OffNormal{{Kind: "sg", System: "0412", ID: "SG_A", NowMs: 6, NormalMs: 2, Ratio: 3}}},
		capr: &capacityResp{Pools: []Pool{{Platform: "powermax", Array: "0412", Name: "SRP_1", Used: 50, Total: 100, DaysLeft: &days},
			{Platform: "ontap", Array: "ntap-01", Name: "aggr1", Used: 10, Total: 100}}},
		repl: &replSet{Items: []ReplItem{{Kind: "srdf", Platform: "PowerMax", Severity: "crit", System: "0500", Text: "suspended"},
			{Kind: "srdf", Platform: "PowerMax", Severity: "ok", System: "0412"}}},
		sh:  &switchHealthResp{Switches: []SwitchHealth{{Switch: "mds-a", Checks: []mds.Check{{Name: "cores", Title: "Core files", State: "fail"}, {Name: "locks", Title: "Locks", State: "warn"}, {Name: "cpu", State: "pass"}}}}},
		opt: &opticsResp{Ports: []OpticPort{{Switch: "mds-b", Port: "fc1/1", Host: "vc1/esx2", State: "weak"}}},
		fresh: &freshnessResp{Sources: []SourceAge{{Type: config.TypeUnisphere, Name: "unis02", Stale: true, Note: "PowerMax 0500 numbers are 30 min old"},
			{Type: config.TypeMDS, Name: "mds-a", Stale: false}}},
		notes: map[string][]string{},
	}
	set := buildHealth(in)
	get := func(kind, name string) *HealthScore {
		o := set.by[hkey(kind, name)]
		if o == nil {
			t.Fatalf("no %s %s", kind, name)
		}
		return o
	}
	if o := get(hkHost, "vc1/esx1"); o.Score != 70 || o.Color != "poor" || o.Deductions[0].Rule != "check:host_one_fabric" || o.Link != "/hosts/vc1/esx1" {
		t.Errorf("esx1: %+v", o)
	}
	if o := get(hkHost, "vc1/esx2"); o.Score != 60 || o.Issues != 2 || o.Worst != catConfig {
		t.Errorf("esx2 (VM finding and weak optic): %+v", o)
	}
	if o := get(hkPowerMax, "0412"); o.Score != 60 || o.Worst != catCap || o.Uncertain {
		t.Errorf("0412 (slow group, pool full in 20 days): %+v", o)
	}
	if o := get(hkPowerMax, "0500"); o.Score != 70 || o.Worst != catProt || !o.Uncertain || !strings.Contains(o.Note, "30 min") {
		t.Errorf("0500 (stale and suspended): %+v", o)
	}
	if o := get(hkNetApp, "ntap-01"); o.Score != 100 || o.Color != "good" {
		t.Errorf("clean cluster from capacity: %+v", o)
	}
	if o := get(hkSwitch, "mds-a"); o.Score != 60 || o.Worst != catComp || o.Categories[2].Issues != 1 {
		t.Errorf("mds-a: %+v", o)
	}
	if o := get(hkSwitch, "mds-b"); o.Score != 90 || o.Deductions[0].Category != catComp {
		t.Errorf("mds-b: %+v", o)
	}
	for i := 1; i < len(set.all); i++ {
		if set.all[i].Score < set.all[i-1].Score {
			t.Fatalf("not worst first at %d", i)
		}
	}
	if o := get(hkNetApp, "ntap-02"); o.Score != 100 {
		t.Errorf("cluster known from the topology only: %+v", o)
	}
	if len(set.all) != 8 {
		t.Errorf("%d objects, want 8", len(set.all))
	}
}

func TestSortHealth(t *testing.T) {
	// The default order: score, then kind and name.
	all := []*HealthScore{
		{Kind: "host", Name: "b", Score: 40, Issues: 3},
		{Kind: "switch", Name: "a", Score: 40, Issues: 1},
		{Kind: "host", Name: "C", Score: 90, Issues: 1},
		{Kind: "powermax", Name: "d", Score: 100},
	}
	names := func(l []*HealthScore) string {
		var out []string
		for _, o := range l {
			out = append(out, o.Name)
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct{ key, want string }{
		{"", "b,a,C,d"},
		{"score", "b,a,C,d"},
		{"bogus", "b,a,C,d"},
		{"-score", "d,C,b,a"}, // ties keep the default order
		{"name", "a,b,C,d"},   // case-insensitive
		{"-name", "d,C,b,a"},
		{"kind", "b,C,d,a"},
		{"issues", "b,a,C,d"}, // most first, ties in default order
		{"-issues", "d,a,C,b"},
	} {
		got := sortHealth(all, c.key)
		if names(got) != c.want {
			t.Errorf("sort=%q: %s, want %s", c.key, names(got), c.want)
		}
	}
	if names(all) != "b,a,C,d" {
		t.Errorf("sortHealth changed its input: %s", names(all))
	}
}

// A storage group slow with no normal yet counts on Health as on Home, and
// the detail says the normal is not known (not "0.0x its normal 0.0 ms").
func TestBuildHealthNoNormal(t *testing.T) {
	set := buildHealth(healthInputs{
		arrays: map[string]string{"0412": "unis01"},
		ins:    &insightsResp{SlowRatio: 2, offAll: []OffNormal{{Kind: "sg", System: "0412", ID: "SG_NEW", NowMs: 9, NoNormal: true}}},
		notes:  map[string][]string{},
	})
	o := set.by[hkey(hkPowerMax, "0412")]
	if o == nil || o.Color == "good" || len(o.Deductions) != 1 {
		t.Fatalf("0412: %+v", o)
	}
	if d := o.Deductions[0].Detail; !strings.Contains(d, "normal not known yet") {
		t.Errorf("detail %q", d)
	}
}
