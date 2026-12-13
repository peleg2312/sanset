package api

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestParsePlanPowerFlex(t *testing.T) {
	n := &topology.PlanNames{
		Hosts: map[string][]string{}, Clusters: map[string][]string{}, Switches: map[string]string{}, Fabrics: map[string]string{}, Domains: map[string]string{},
		PFSystems: map[string]string{"pflex-01": "pflex-01", "pf": "pflex-01", "pflex-ocp1": "pflex-ocp1"},
		SDSs: map[string][]string{"sds-03": {"pflex-01/sds-03", "pflex-ocp1/sds-03"}, "sds-07": {"pflex-01/sds-07"},
			"sds-09": {"pflex-01/sds-09"}, "sds_09": {"pflex-01/sds_09"}, "sds10": {"pflex-01/sds10"}},
		PDs:   map[string][]string{"pd-a": {"pflex-01/PD-A", "pflex-ocp1/PD-A"}, "pd-b01": {"pflex-01/PD-B01"}},
		Pools: map[string][]string{"sp_esx": {"pflex-01/SP_ESX"}, "sp_esx2": {"pflex-01/SP_ESX2"}},
	}
	cases := []struct {
		line    string
		want    string // kind value; ...
		unknown string
	}{
		{"Take sds-07 down for BIOS", "sds pflex-01/sds-07", ""},
		{"Take sds-03 down", "", "on which PowerFlex system"},
		{"Reboot sds-03 of pflex-01", "sds pflex-01/sds-03", ""},
		{"Reboot pflex-ocp1/sds-03", "sds pflex-ocp1/sds-03", ""},
		{"Reboot pf/sds-03 and pf/sds-07", "sds pflex-01/sds-03; sds pflex-01/sds-07", ""},
		{"Firmware on all SDSs of PD-A on pflex-01", "pfpd pflex-01/PD-A", ""},
		{"Patch the SP_ESX pool nodes", "pfpool pflex-01/SP_ESX", ""},
		{"SP_ESX reboot", "", ""}, // a pool name only with the word pool
		{"Upgrade the gateway of pflex-01", "pfgateway pflex-01", ""},
		{"Restart MDM on pflex-ocp1", "pfgateway pflex-ocp1", ""},
		// Loose names: case, dashes, underscores and dots are ignored; several matches are listed, never guessed.
		{"Take sds07 down", "sds pflex-01/sds-07", ""},
		{"Reboot SDS_07 of pflex01", "sds pflex-01/sds-07", ""},
		{"Reboot pflex-01/sds-10", "sds pflex-01/sds10", ""},
		{"Reboot pf/sds.07", "sds pflex-01/sds-07", ""},
		{"Firmware on all SDSs of PD_B01 on pflex-01", "pfpd pflex-01/PD-B01", ""},
		{"Patch the SP-ESX2 pool nodes", "pfpool pflex-01/SP_ESX2", ""},
		{"Take sds09 down", "", "which one? sds-09, sds_09"},
		{"Take sds-11 down", "", ""},
	}
	for _, c := range cases {
		t.Run(c.line, func(t *testing.T) {
			steps := parsePlan(c.line, n)
			var got []string
			var unk []string
			for _, st := range steps {
				for _, tg := range st.Targets {
					got = append(got, tg.Kind+" "+tg.Value)
				}
				unk = append(unk, st.Unknown...)
				if len(st.Targets) > 0 && st.Action != "down" {
					t.Errorf("action %s", st.Action)
				}
			}
			if strings.Join(got, "; ") != c.want {
				t.Errorf("targets %q, want %q", got, c.want)
			}
			if c.unknown != "" && !strings.Contains(strings.Join(unk, " "), c.unknown) {
				t.Errorf("unknown %q, want %q", unk, c.unknown)
			}
		})
	}
}

func TestPFModelTarget(t *testing.T) {
	n := &topology.PlanNames{PFSystems: map[string]string{"pflex-01": "pflex-01", "pflex-ocp1": "pflex-ocp1"},
		SDSs: map[string][]string{"sds-03": {"pflex-01/sds-03", "pflex-ocp1/sds-03"}, "sds-09": {"pflex-01/sds-09"}, "sds_09": {"pflex-01/sds_09"}}, PDs: map[string][]string{}, Pools: map[string][]string{}}
	cases := []struct {
		kind, name, system, want string
		ok                       bool
	}{
		{"sds", "sds-03", "pflex-01", "pflex-01/sds-03", true},
		{"sds", "pflex-ocp1/sds-03", "", "pflex-ocp1/sds-03", true},
		{"sds", "sds-03", "", "", false}, // two systems have it
		{"pfgateway", "pflex-01", "", "pflex-01", true},
		{"pfgateway", "gateway", "pflex-ocp1", "pflex-ocp1", true},
		{"pfgateway", "nope", "", "", false},
		{"sds", "SDS03", "pflex-01", "pflex-01/sds-03", true}, // loose name
		{"sds", "sds-03", "pflex01", "pflex-01/sds-03", true}, // loose system
		{"sds", "sds09", "pflex-01", "", false},               // two loose matches
		{"pfgateway", "pflex_ocp1", "", "pflex-ocp1", true},
	}
	for _, c := range cases {
		tg, _, ok := pfModelTarget(c.kind, c.name, c.system, n)
		if ok != c.ok || (ok && tg.Value != c.want) {
			t.Errorf("%+v: %+v %v", c, tg, ok)
		}
	}
	if _, amb, ok := pfModelTarget("sds", "sds09", "pflex-01", n); ok || strings.Join(amb, ",") != "sds-09,sds_09" {
		t.Errorf("ambiguous: %v %v", amb, ok)
	}
}

// The demo's pflex-01 has PD-A (sds-01 to sds-06, healthy) and PD-B
// (sds-07 to sds-12, rebuilding).
func TestCheckPlanPowerFlex(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	ctx := context.Background()
	e := demo.Build(demo.Scale{VCenters: 14, Hosts: 400, VMs: 4000}) // the size that has pflex-01
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(ctx, db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	s := &Server{Snaps: &Snapshots{}}
	if err := s.Snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Snaps.Close)
	type step struct {
		verdict, pf, finding string
	}
	cases := []struct {
		name            string
		plan            string
		steps           []step
		together        string // "" = no together row
		togetherFinding string
	}{
		{name: "one SDS", plan: "1. Take pflex-01/sds-03 down for BIOS",
			steps: []step{{"check", topology.PFSurvivable, "survivable, not safe"}}},
		{name: "rebuilding domain", plan: "1. Reboot pflex-01/sds-08",
			steps: []step{{"check", topology.PFCheckFirst, "rebuild running"}}},
		{name: "two SDSs of one domain in one step", plan: "1. Reboot pflex-01/sds-01 and pflex-01/sds-02",
			steps: []step{{"stop", topology.PFLoseAccess, "lose access"}}},
		{name: "sequential steps, one domain", plan: "1. Reboot pflex-01/sds-01\n2. Reboot pflex-01/sds-02\n3. Reboot pflex-01/sds-07",
			steps: []step{{"check", topology.PFSurvivable, "survivable"}, {"check", topology.PFSurvivable, "Wait for the rebuild to finish between steps"},
				{"check", topology.PFCheckFirst, "rebuild running"}},
			together: "stop", togetherFinding: "two SDSs of pflex-01/PD-A down"},
		{name: "one step already loses access, another pair only together", plan: "1. Reboot sds-03 and sds-04 of pflex-01\n2. Reboot pflex-01/sds-01\n3. Reboot pflex-01/sds-09\n4. Reboot pflex-01/sds-10",
			steps: []step{{"stop", topology.PFLoseAccess, "2 SDSs down at once"}, {"check", topology.PFSurvivable, "Wait for the rebuild"},
				{"check", topology.PFCheckFirst, "rebuild running"}, {"check", topology.PFCheckFirst, "Wait for the rebuild"}},
			together: "stop", togetherFinding: "pflex-01/PD-"},
		{name: "two domains, one SDS each", plan: "1. Reboot pflex-01/sds-01\n2. Reboot pflex-dc1/sds-01",
			steps: []step{{"check", topology.PFSurvivable, "survivable"}, {"check", topology.PFSurvivable, "survivable"}}},
		{name: "gateway", plan: "1. Upgrade the gateway of pflex-01",
			steps: []step{{"check", topology.PFManagementOnly, "management only"}}},
		{name: "ambiguous SDS", plan: "1. Take sds-03 down",
			steps: []step{{"unknown", "", "on which PowerFlex system"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := s.CheckPlan(ctx, c.plan)
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Steps) != len(c.steps) {
				t.Fatalf("steps %+v", out.Steps)
			}
			for i, w := range c.steps {
				g := out.Steps[i]
				if g.Verdict != w.verdict || g.PFVerdict != w.pf || !strings.Contains(g.Finding, w.finding) {
					t.Errorf("step %d: %s %q %s, want %s %q %q", i+1, g.Verdict, g.PFVerdict, g.Finding, w.verdict, w.pf, w.finding)
				}
			}
			switch {
			case c.together == "" && out.Together != nil && out.Together.Verdict == "stop":
				t.Errorf("together %+v", out.Together)
			case c.together != "" && (out.Together == nil || out.Together.Verdict != c.together || !strings.Contains(out.Together.Finding, c.togetherFinding)):
				t.Errorf("together %+v, want %s %q", out.Together, c.together, c.togetherFinding)
			}
		})
	}
}

// TestPFSequenceOnce: the second SDS of a domain says its PowerFlex effect in
// a few words (it is step 6's), and the wait between steps once.
func TestPFSequenceOnce(t *testing.T) {
	pf := "PowerFlex: survivable, not safe. One copy of the data stays online. 165 VMs run on one copy until the rebuild ends."
	other := "PowerFlex: check first. A rebuild is running in pflex-01/PD-A."
	doms := [][]string{nil, {"pflex-01/PD-A"}, {"pflex-01/PD-A"}, {"pflex-01/PD-A"}, {"pflex-02/PD-B"}}
	text := []string{"", pf, pf, other, pf}
	checks := []PlanCheck{{PlanStep: PlanStep{N: 5}, Verdict: "safe", Finding: "Fabric fine."}}
	for i, n := range []int{6, 7, 8, 9} {
		checks = append(checks, PlanCheck{PlanStep: PlanStep{N: n}, Verdict: "check", Finding: text[i+1]})
	}
	pfSequence(doms, text, checks)
	want := []struct{ has, not string }{
		{"Fabric fine.", "PowerFlex"},
		{pf, "Wait for the rebuild"},
		{"PowerFlex: survivable, not safe, as in step 6.", "One copy of the data"},
		{other, "as in step"},
		{pf, "Wait for the rebuild"},
	}
	for i, w := range want {
		f := checks[i].Finding
		if !strings.Contains(f, w.has) || strings.Contains(f, w.not) {
			t.Errorf("step %d: %q, want %q and not %q", checks[i].N, f, w.has, w.not)
		}
	}
	if !strings.HasPrefix(checks[2].Finding, "Wait for the rebuild to finish between steps") || strings.Count(checks[2].Finding, "PowerFlex:") != 1 {
		t.Errorf("step 7: %q", checks[2].Finding)
	}
}

type domainModel struct{ name string }

func (domainModel) Name() string { return "domain" }
func (m domainModel) Extract(context.Context, string, string, Tool) (map[string]any, error) {
	return map[string]any{"steps": []any{map[string]any{"text": "reboot FI A", "action": "down",
		"targets": []any{map[string]any{"kind": "fi", "name": m.name, "side": "a"}}}}}, nil
}
func (domainModel) Agent(context.Context, string, []ChatTurn, []Tool, ToolRunner) (string, []Step, error) {
	return "", nil, nil
}

// The model path takes a UCS domain loosely too: one match used, several listed.
func TestModelStepsLooseDomain(t *testing.T) {
	n := &topology.PlanNames{Domains: map[string]string{"ucs-dom01": "ucs-dom01", "ucs-dom02": "ucs-dom02", "dom_03": "dom_03", "dom-03": "dom-03"}}
	s := &Server{}
	for _, c := range []struct{ name, target, unknown string }{
		{"ucs-dom01", "ucs-dom01/A", ""},
		{"UCS_DOM01", "ucs-dom01/A", ""},
		{"ucsdom02", "ucs-dom02/A", ""},
		{"dom03", "", "(which one? dom-03, dom_03)"},
		{"nope9", "", "nope9"},
	} {
		steps, err := s.modelSteps(context.Background(), &Assistant{Model: domainModel{c.name}}, "plan", n)
		if err != nil || len(steps) != 1 {
			t.Fatalf("%s: %v %v", c.name, steps, err)
		}
		got := ""
		if len(steps[0].Targets) > 0 {
			got = steps[0].Targets[0].Value
		}
		if got != c.target || (c.unknown != "" && !strings.Contains(strings.Join(steps[0].Unknown, ";"), c.unknown)) {
			t.Errorf("%s: target %q unknown %q", c.name, got, steps[0].Unknown)
		}
	}
}
