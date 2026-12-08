package aieval

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/aiguard"
	"github.com/peleg2312/sanset/internal/demo"
)

// The shipped suite parses, has 20 scenarios, and every cause it expects is
// one the demo estate still plants on that VM.
func TestShippedSuite(t *testing.T) {
	s, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Scenarios) < 20 {
		t.Fatalf("%d scenarios", len(s.Scenarios))
	}
	e := demo.Build(demo.Scale{VCenters: s.Estate.VCenters, Hosts: s.Estate.Hosts, VMs: s.Estate.VMs})
	planted := map[string]string{}
	for _, sc := range e.Scenarios {
		planted[sc.VM] = sc.Cause
	}
	for _, sc := range s.Scenarios {
		if x := sc.Expect; x.Cause != "" && planted[x.VM] != x.Cause {
			t.Errorf("%s: demo plants %q on %s, suite expects %q", sc.ID, planted[x.VM], x.VM, x.Cause)
		}
	}
}

func TestParseRejects(t *testing.T) {
	for _, bad := range []string{
		"scenarios: [{id: a}]",
		"scenarios: [{id: a, question: q}, {id: a, question: q}]",
		"scenarios: [{id: a, question: q, expect: {cause: x}}]",
		"scenarios: [{id: a, question: q, expect: {nosuch: 1}}]",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	s, _ := Default()
	if err := s.Only("nosuch"); err == nil {
		t.Error("Only accepted an unknown id")
	}
}

func TestScore(t *testing.T) {
	tbl := func(list string, p map[string]string) *struct {
		List   string
		Params map[string]string
	} {
		return &struct {
			List   string
			Params map[string]string
		}{list, p}
	}
	cases := []struct {
		name  string
		x     Expect
		a     answer
		fails int
	}{
		{"table ok", Expect{Table: &Table{List: "vms", Filters: map[string]string{"minlat": "20"}}}, answer{Table: tbl("vms", map[string]string{"minlat": "20"})}, 0},
		{"table extra filter", Expect{Table: &Table{List: "vms", Filters: map[string]string{"minlat": "20"}}}, answer{Table: tbl("vms", map[string]string{"minlat": "20", "vc": "x"})}, 1},
		{"no table", Expect{Table: &Table{List: "luns"}}, answer{Answer: "here"}, 1},
		{"tools", Expect{Tools: []string{"impact"}, MaxTools: 1}, answer{Steps: stepsOf("search", "impact")}, 1},
		{"any tool", Expect{AnyTool: []string{"insights", "capacity"}}, answer{Steps: stepsOf("capacity")}, 0},
		{"answer alternatives", Expect{AnswerHas: []string{"fabric b|fabric-b"}}, answer{Answer: "Fabric-B is fine"}, 0},
		{"guard", Expect{}, answer{Guard: &struct {
			Checked     int
			Unsupported []aiguard.Unsupported
		}{3, []aiguard.Unsupported{{Text: "14 ms"}}}}, 1},
		{"guard allowed", Expect{MaxUnsupported: 1}, answer{Guard: &struct {
			Checked     int
			Unsupported []aiguard.Unsupported
		}{3, []aiguard.Unsupported{{Text: "14 ms"}}}}, 0},
	}
	for _, c := range cases {
		var r Result
		if f := score(nil, c.x, &c.a, &r); len(f) != c.fails {
			t.Errorf("%s: %q", c.name, f)
		}
	}
	if !mentionsCause("the front end director is saturated", "pmax-fe-director") || mentionsCause("all fine", "na-throttle") {
		t.Error("mentionsCause")
	}
}

func stepsOf(names ...string) []apiStep {
	var out []apiStep
	for _, n := range names {
		out = append(out, apiStep{Tool: n})
	}
	return out
}

// The harness end to end with scripted models (no gateway): the right
// answers pass; a model that makes up a number or misses the cause fails
// with the reason; tokens come from the audit; the scorecard compares both.
func TestHarness(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	s, _ := Default()
	if err := s.Only("why-ora-prod-db71,table-orphan-luns-1tb,impact-fabric-b,why-app-na-indirect"); err != nil {
		t.Fatal(err)
	}
	env, err := NewEnv(context.Background(), s.Estate)
	if err != nil {
		t.Fatal(err)
	}
	defer env.Close()
	good := Run(context.Background(), env, env.Handler(Selftest(s)), "selftest", s, nil)
	if good.Summary.Pass != 4 || good.Summary.TokensIn == 0 {
		t.Fatalf("selftest: %+v %+v", good.Summary, good.Results)
	}
	bad := Selftest(s)
	bad.ModelName = "bad"
	sp := bad.Scripts["Why is ora-prod-db71 slow?"]
	sp.Answer = "ora-prod-db71: {diagnose_vm.Name} writes take 48.2 ms."
	bad.Scripts["Why is ora-prod-db71 slow?"] = sp
	sp = bad.Scripts["List orphan LUNs over 1 TB"]
	sp.Extract = map[string]any{"kind": "table", "list": "luns", "filters": map[string]any{"kind": "orphan"}}
	bad.Scripts["List orphan LUNs over 1 TB"] = sp
	rep := Run(context.Background(), env, env.Handler(bad), "bad", s, nil)
	byID := map[string]Result{}
	for _, r := range rep.Results {
		byID[r.ID] = r
	}
	r0, r1 := byID["why-ora-prod-db71"], byID["table-orphan-luns-1tb"]
	if r0.Pass || r0.Cause != "miss" || len(r0.Unsupported) != 1 || r0.Unsupported[0].Text != "48.2 ms" {
		t.Errorf("made-up number: %+v", r0)
	}
	if r1.Pass || r1.Table != "miss" {
		t.Errorf("wrong filters: %+v", r1)
	}
	var b bytes.Buffer
	Scorecard(&b, []Report{good, rep})
	if out := b.String(); !strings.Contains(out, "selftest: 4/4 pass") || !strings.Contains(out, "bad: 2/4 pass") || !strings.Contains(out, "48.2 ms") {
		t.Errorf("scorecard:\n%s", out)
	}
}
