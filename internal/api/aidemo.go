package api

// The browser demo has no model. To show what the guard does, one example
// question gets a canned "AI" answer: written from SANset's real
// diagnose_vm result the way a model would, with one number made up. The
// guard then marks that number, as it would a model's.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// demoAIQuestion is the example chip the demo offers.
const demoAIQuestion = "Sample AI answer: why is ora-prod-db71 slow?"

func (s *Server) demoMode() bool { return s.Settings != nil && s.Settings.Demo }

// askDemoAI answers demoAIQuestion (ok false: another question).
func (s *Server) askDemoAI(ctx context.Context, q string, run ToolRunner) (askResp, bool) {
	if !s.demoMode() || !strings.EqualFold(strings.TrimSpace(q), demoAIQuestion) {
		return askResp{}, false
	}
	out := askResp{By: "demo fixture", Steps: []Step{}}
	ctx, rec := s.startAIRun(ctx, FeatAsk, "demo fixture", q)
	defer func() { rec.finish(out.Answer, out.Steps, nil, out.Guard) }()
	a := map[string]any{"name": "ora-prod-db71"}
	text, isErr := run(ctx, "diagnose_vm", a)
	out.Steps = append(out.Steps, Step{Tool: "diagnose_vm", Args: a, Error: isErr})
	if isErr {
		out.Answer = text
		return out, true
	}
	var d Diagnosis
	if err := json.Unmarshal([]byte(text), &d); err != nil || d.VM.WriteNow == nil {
		out.Answer = "SANset has no latency for ora-prod-db71 yet."
		return out, true
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s is slow: writes take %.1f ms", d.Name, *d.VM.WriteNow)
	if n := d.VM.WriteNormal; n != nil && *n > 0 {
		fmt.Fprintf(&b, " against a normal of %.1f ms", *n)
	}
	b.WriteString(".\n")
	fmt.Fprintf(&b, "- Cause: %s (%s).\n", strings.TrimSuffix(d.Verdict.Title, "."), d.Verdict.Case)
	// The made-up number: no tool said anything about throughput.
	b.WriteString("- The RMAN backup on SG_ORA_RAC pushes the front end to 2,317 MB/s.\n")
	if len(d.Verdict.Next) > 0 {
		fmt.Fprintf(&b, "- First check: %s.", strings.TrimSuffix(d.Verdict.Next[0], "."))
	}
	out.Answer = b.String()
	out.Guard = s.guardText(ctx, FeatAsk, out.Answer, []string{q, text})
	out.Note = "Demo: no model here. This answer is canned from SANset's real diagnosis, with one number made up, to show how SANset marks what the data does not hold."
	return out, true
}
