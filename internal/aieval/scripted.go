package aieval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/peleg2312/sanset/internal/api"
)

// Scripted is a model that plays scripts: no network, same answers every
// time. `sanset ai-eval -model selftest` uses it to check the harness and
// the estate on site without the gateway; tests use it in CI.
type Scripted struct {
	ModelName string
	Scripts   map[string]Script // by question
}

// Selftest is a scripted model that answers every scenario as a right
// answer would: the scenario's Selftest script, or one made from Expect.
func Selftest(s *Suite) *Scripted {
	m := &Scripted{ModelName: "selftest", Scripts: map[string]Script{}}
	for _, sc := range s.Scenarios {
		if sc.Selftest != nil {
			m.Scripts[sc.Question] = *sc.Selftest
			continue
		}
		x := sc.Expect
		var sp Script
		if x.Table != nil {
			f := map[string]any{}
			for k, v := range x.Table.Filters {
				f[k] = v
			}
			sp.Extract = map[string]any{"kind": "table", "list": x.Table.List, "filters": f}
		}
		if x.VM != "" {
			sp.Tools = append(sp.Tools, ToolCall{Name: "diagnose_vm", Args: map[string]any{"name": x.VM}})
		}
		for _, t := range x.Tools {
			if t != "diagnose_vm" {
				sp.Tools = append(sp.Tools, ToolCall{Name: t, Args: map[string]any{}})
			}
		}
		var words []string
		if x.Cause != "" {
			words = append(words, x.VM+": "+x.Cause+".")
		}
		for _, w := range x.AnswerHas {
			words = append(words, strings.Split(w, "|")[0]+".")
		}
		sp.Answer = strings.Join(words, " ")
		m.Scripts[sc.Question] = sp
	}
	return m
}

// Name is the model's name in the report.
func (m *Scripted) Name() string { return m.ModelName }

// Extract returns the script's compile_question arguments ("other" when it has none).
func (m *Scripted) Extract(ctx context.Context, system, prompt string, tool api.Tool) (map[string]any, error) {
	api.AddUsage(ctx, int64(len(system)+len(prompt))/4, 40) // made-up but plausible: the audit's token path is tested too
	for q, sp := range m.Scripts {
		if strings.HasSuffix(prompt, "Question: "+q) {
			if sp.Extract != nil {
				return sp.Extract, nil
			}
			return map[string]any{"kind": "other"}, nil
		}
	}
	return map[string]any{"kind": "other"}, nil
}

// Agent calls the script's tools, then gives its answer.
func (m *Scripted) Agent(ctx context.Context, system string, turns []api.ChatTurn, tools []api.Tool, run api.ToolRunner) (string, []api.Step, error) {
	q := turns[len(turns)-1].Text
	sp, ok := m.Scripts[q]
	if !ok {
		return "", nil, errors.New("no script for this question")
	}
	var steps []api.Step
	for _, t := range sp.Tools {
		out, isErr := run(ctx, t.Name, t.Args)
		steps = append(steps, api.Step{Tool: t.Name, Args: t.Args, Error: isErr})
		// "{tool.Field}" in the answer takes a top-level field of that tool's JSON.
		var v map[string]any
		if json.Unmarshal([]byte(out), &v) == nil {
			for k, x := range v {
				if s, ok := x.(string); ok {
					sp.Answer = strings.ReplaceAll(sp.Answer, "{"+t.Name+"."+k+"}", s)
				}
			}
		}
	}
	api.AddUsage(ctx, int64(len(system)+len(q))/4, int64(len(sp.Answer))/4)
	return sp.Answer, steps, nil
}
