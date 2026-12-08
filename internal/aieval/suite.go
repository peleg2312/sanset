// Package aieval scores the configured model on known questions.
//
// A suite (YAML) lists questions about the demo estate whose answers are
// known: the cause SANset's diagnosis plants on a demo VM, the exact filters
// a list question must compile to, the tools an answer must use. Run puts
// each question to Ask SANset (the real handler, over the demo estate and
// its fake metrics, in process) with a given model, and scores: correct
// cause, correct filters, guard violations (internal/aiguard), tool calls,
// tokens and latency. `sanset ai-eval` prints the scorecard and writes JSON;
// with two models it prints them side by side (run it when the gateway's
// model changes). docs/ai-guardrails.md.
package aieval

import (
	_ "embed"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Suite is a scenario file.
type Suite struct {
	Version int `yaml:"version"`
	// Estate is the demo estate's size; the demo plants every cause from
	// about 600 hosts up (docs/diagnosis.md, Demo VMs).
	Estate    Scale      `yaml:"estate"`
	Scenarios []Scenario `yaml:"scenarios"`
}

// Scale of the demo estate.
type Scale struct {
	VCenters int `yaml:"vcenters"`
	Hosts    int `yaml:"hosts"`
	VMs      int `yaml:"vms"`
}

// Scenario is one question with what a right answer must have.
type Scenario struct {
	ID       string `yaml:"id"`
	Question string `yaml:"question"`
	Expect   Expect `yaml:"expect"`
	// Selftest is what the built-in scripted model does for this question
	// (`-model selftest`, and the harness's own tests); by default it is
	// made from Expect.
	Selftest *Script `yaml:"selftest"`
}

// Script is a scripted model's answer to one question.
type Script struct {
	Tools   []ToolCall     `yaml:"tools"`   // called in order
	Answer  string         `yaml:"answer"`  // the final text
	Extract map[string]any `yaml:"extract"` // the compile_question arguments (lists and charts)
}

// ToolCall is one scripted tool call.
type ToolCall struct {
	Name string         `yaml:"name"`
	Args map[string]any `yaml:"args"`
}

// Expect: every field set is scored; unset fields are not.
type Expect struct {
	// VM and Cause: the diagnosis code the answer must name (or its title).
	// "clean" means healthy. SANset's own diagnosis of VM is checked first:
	// a scenario the estate no longer plants is marked, not failed on the model.
	VM    string `yaml:"vm"`
	Cause string `yaml:"cause"`
	// Table: the list and exact filters the question must compile to.
	Table *Table `yaml:"table"`
	// Chart: the question must become a metrics chart.
	Chart bool `yaml:"chart"`
	// Tools: each must be called (the model's own tool calls).
	Tools []string `yaml:"tools"`
	// AnyTool: at least one of these must be called.
	AnyTool []string `yaml:"any_tool"`
	// AnswerHas: each must appear in the answer (case ignored); a "a|b" entry needs one of them.
	AnswerHas []string `yaml:"answer_has"`
	// MaxTools: at most this many tool calls (0: no limit).
	MaxTools int `yaml:"max_tools"`
	// MaxUnsupported: guard violations allowed (default 0).
	MaxUnsupported int `yaml:"max_unsupported"`
}

// Table is a list answer.
type Table struct {
	List    string            `yaml:"list"`
	Filters map[string]string `yaml:"filters"`
}

//go:embed scenarios.yaml
var defaultSuite []byte

// Default is the suite shipped with SANset.
func Default() (*Suite, error) { return Parse(defaultSuite) }

// Load reads a suite file ("" = the shipped one).
func Load(path string) (*Suite, error) {
	if path == "" {
		return Default()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse reads and checks a suite.
func Parse(b []byte) (*Suite, error) {
	var s Suite
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("scenarios: %w", err)
	}
	if s.Estate.Hosts == 0 {
		s.Estate = Scale{VCenters: 14, Hosts: 600, VMs: 8000}
	}
	seen := map[string]bool{}
	for i, sc := range s.Scenarios {
		switch {
		case sc.ID == "" || sc.Question == "":
			return nil, fmt.Errorf("scenario %d: id and question are required", i+1)
		case seen[sc.ID]:
			return nil, fmt.Errorf("scenario %s: id used twice", sc.ID)
		case sc.Expect.Cause != "" && sc.Expect.VM == "":
			return nil, fmt.Errorf("scenario %s: cause needs vm", sc.ID)
		case sc.Expect.Table != nil && sc.Expect.Table.List == "":
			return nil, fmt.Errorf("scenario %s: table needs list", sc.ID)
		}
		seen[sc.ID] = true
	}
	return &s, nil
}

// Only keeps the scenarios named (comma-separated ids; "" keeps all).
func (s *Suite) Only(ids string) error {
	if ids == "" {
		return nil
	}
	want := map[string]bool{}
	for _, id := range strings.Split(ids, ",") {
		want[strings.TrimSpace(id)] = true
	}
	var out []Scenario
	for _, sc := range s.Scenarios {
		if want[sc.ID] {
			out = append(out, sc)
			delete(want, sc.ID)
		}
	}
	for id := range want {
		return fmt.Errorf("no scenario %q", id)
	}
	s.Scenarios = out
	return nil
}
