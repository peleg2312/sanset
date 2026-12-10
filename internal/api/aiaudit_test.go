package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

// inventingModel answers from diagnose_vm with one made-up number, and
// reports tokens as internal/ai does.
type inventingModel struct{ extract map[string]any }

func (m *inventingModel) Name() string { return "inventing" }
func (m *inventingModel) Extract(ctx context.Context, system, prompt string, tool Tool) (map[string]any, error) {
	AddUsage(ctx, 100, 20)
	return m.extract, nil
}
func (m *inventingModel) Agent(ctx context.Context, system string, turns []ChatTurn, tools []Tool, run ToolRunner) (string, []Step, error) {
	AddUsage(ctx, 1000, 50)
	txt, _ := run(ctx, "diagnose_vm", map[string]any{"name": "ora-prod-db71"})
	AddUsage(ctx, 3000, 80)
	var d Diagnosis
	json.Unmarshal([]byte(txt), &d)
	return "ora-prod-db71 writes take " + strings.TrimRight(strings.TrimRight(jsonNum(*d.VM.WriteNow), "0"), ".") + " ms. Cause " + d.Verdict.Case +
		". The director runs at 4,321 MB/s on esx-zz-999.", []Step{{Tool: "diagnose_vm"}}, nil
}

func jsonNum(v float64) string { b, _ := json.Marshal(v); return string(b) }

func TestAskGuardAndAudit(t *testing.T) {
	s, h := aiDemo(t)
	s.AI = NewAssistant(&inventingModel{})
	var a askResp
	if code := post(t, h, "/api/ai/ask", askReq{Question: "why is ora-prod-db71 slow"}, &a); code != 200 || a.Guard == nil {
		t.Fatalf("ask: %d %+v", code, a)
	}
	var got []string
	for _, u := range a.Guard.Unsupported {
		got = append(got, u.Text+"/"+u.Why)
	}
	want := []string{"esx-zz-999/not a known object", "4,321 MB/s/not found in the data"}
	if !slices.Equal(got, want) {
		t.Fatalf("guard: %q, want %q (answer %q)", got, want, a.Answer)
	}
	var act aiActivityResp
	get(t, h, "/api/ai/activity?feature=ask", &act)
	if len(act.Runs) == 0 {
		t.Fatal("no run recorded")
	}
	r := act.Runs[0]
	if r.Feature != FeatAsk || r.Model != "inventing" || r.TokensIn != 4000 || r.TokensOut != 130 || r.Calls != 2 ||
		!slices.Equal(r.Tools, []string{"diagnose_vm"}) || r.Guard == nil || len(r.Guard.Unsupported) != 2 || !strings.HasPrefix(r.Replay, "/ask?q=") {
		t.Fatalf("run: %+v", r)
	}
}

func TestAIOffSwitches(t *testing.T) {
	s, h := aiDemo(t)
	s.NewAI = func(config.AI) (*Assistant, error) { return NewAssistant(&inventingModel{}), nil }
	s.applyAI(config.AI{BaseURL: "http://gw", Off: true})
	var a askResp
	if post(t, h, "/api/ai/ask", askReq{Question: "why is ora-prod-db71 slow"}, &a); a.By != "sanset" {
		t.Fatalf("AI off still used the model: %+v", a)
	}
	if s.assistant() != nil {
		t.Error("AI off: assistant() must be nil (nothing reaches the gateway)")
	}
	s.aiMu.RLock()
	asst := s.AI // the built client, kept while off
	s.aiMu.RUnlock()
	s.applyAI(config.AI{BaseURL: "http://gw", DisabledFeatures: []string{FeatAlertDrafts}})
	if asst == nil || s.assistant() != asst {
		t.Error("a switch rebuilt the client")
	}
	if !s.aiOn(FeatAsk) || s.aiOn(FeatAlertDrafts) || s.aiModelFor(FeatAlertDrafts) != nil {
		t.Error("per-feature switch")
	}
	if post(t, h, "/api/ai/ask", askReq{Question: "why is ora-prod-db71 slow"}, &a); a.By != "inventing" {
		t.Fatalf("AI on: %+v", a)
	}
}

// The browser demo's canned answer shows the guard with no model.
func TestDemoAIFixture(t *testing.T) {
	s, h := aiDemo(t)
	s.Settings = &SettingsConf{Demo: true, Store: &MemStore{}, Base: func() (*config.Config, error) { return &config.Config{}, nil }}
	var st struct{ Examples []string }
	if get(t, h, "/api/ai", &st); len(st.Examples) == 0 || st.Examples[0] != demoAIQuestion {
		t.Fatalf("examples: %q", st.Examples)
	}
	var a askResp
	post(t, h, "/api/ai/ask", askReq{Question: demoAIQuestion}, &a)
	if a.Guard == nil || len(a.Guard.Unsupported) != 1 || a.Guard.Unsupported[0].Text != "2,317 MB/s" || a.By != "demo fixture" {
		t.Fatalf("fixture: %+v %+v", a, a.Guard)
	}
}
