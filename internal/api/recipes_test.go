package api

import (
	"encoding/json"
	"flag"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

var updateCauses = flag.Bool("update", false, "rewrite mcpres/causes.md from docs/diagnosis.md")

var (
	reTick  = regexp.MustCompile("`([^`]+)`")
	reCheck = regexp.MustCompile(`check=([a-z_]+)`)
	reHole  = regexp.MustCompile(`\{\{([a-z_]+)\}\}`)
)

// Every tool a recipe names exists, every check id exists, every
// placeholder is an argument and every argument is used.
func TestRecipesReferenceRealTools(t *testing.T) {
	tools := map[string]bool{}
	for _, x := range Tools() {
		tools[x.Name] = true
	}
	checks := map[string]bool{}
	for _, c := range topology.Checks {
		checks[c.ID] = true
	}
	seen := map[string]bool{}
	for _, r := range Recipes() {
		if seen[r.Name] || r.Name == "" || r.Title == "" || r.Description == "" || r.Ask == nil {
			t.Errorf("%q: duplicate or missing name, title, description or Ask pattern", r.Name)
		}
		seen[r.Name] = true
		used := map[string]bool{}
		for _, m := range reTick.FindAllStringSubmatch(r.Plan, -1) {
			if !tools[m[1]] {
				t.Errorf("%s: `%s` is not a SANset tool", r.Name, m[1])
			}
			used[m[1]] = true
		}
		if len(used) < 3 {
			t.Errorf("%s: names only %d tools", r.Name, len(used))
		}
		for _, m := range reCheck.FindAllStringSubmatch(r.Plan, -1) {
			if !checks[m[1]] {
				t.Errorf("%s: check=%s is not a health check", r.Name, m[1])
			}
		}
		args := map[string]bool{}
		for _, a := range r.Args {
			args[a.Name] = true
			if !strings.Contains(r.Plan, "{{"+a.Name+"}}") {
				t.Errorf("%s: argument %s not used in the plan", r.Name, a.Name)
			}
			if a.Default == "" {
				t.Errorf("%s: argument %s has no default", r.Name, a.Name)
			}
		}
		for _, m := range reHole.FindAllStringSubmatch(r.Plan, -1) {
			if !args[m[1]] {
				t.Errorf("%s: {{%s}} is not an argument", r.Name, m[1])
			}
		}
		if !strings.Contains(r.Plan, "A good answer") || !strings.Contains(r.Plan, "uled out") && r.Name != "month_end_capacity" && r.Name != "lun_removal_check" {
			t.Errorf("%s: plan does not say what a good answer is or what was ruled out", r.Name)
		}
		plan, _ := r.render(nil, false)
		if strings.Contains(plan, "{{") {
			t.Errorf("%s: unfilled placeholder: %s", r.Name, plan)
		}
	}
	for _, want := range []string{"slow_application", "before_fabric_window", "array_upgrade_readiness", "month_end_capacity",
		"lun_removal_check", "morning_check", "after_change_verify", "openshift_volume_slow"} {
		if !seen[want] {
			t.Errorf("recipe %s missing", want)
		}
	}
}

func TestRecipeFor(t *testing.T) {
	for _, c := range []struct{ q, want string }{
		{"Is it safe to upgrade array 000120000001?", "array_upgrade_readiness"},
		{"Can we do the NDU on ontap-c03 tonight", "array_upgrade_readiness"},
		{"We reboot switch mds-a-01 on Sunday, what should I check?", "before_fabric_window"},
		{"maintenance window for fabric B next week", "before_fabric_window"},
		{"Can I remove naa.60000970000197900123533030304132 and 6000097000019790012353303030413A?", "lun_removal_check"},
		{"month-end capacity please", "month_end_capacity"},
		{"morning check", "morning_check"},
		{"verify the change CHG0042 we did tonight", "after_change_verify"},
		{"anything broken after the maintenance?", "after_change_verify"},
		{"PVC data-pg-0 in namespace etl is slow", "openshift_volume_slow"},
		{"why is ora-prod-db71 slow", "slow_application"},
		{"the billing application is slow since 10:00", "slow_application"},
		{"which pools fill up in 90 days", ""},
		{"list orphan luns over 1 TB", ""},
		{"what is slow right now?", ""},
	} {
		got := ""
		if r := recipeFor(c.q); r != nil {
			got = r.Name
		}
		if got != c.want {
			t.Errorf("%q: %q, want %q", c.q, got, c.want)
		}
	}
}

func TestRecipeRender(t *testing.T) {
	r := recipe("lun_removal_check")
	if _, err := r.render(map[string]string{}, true); err == nil {
		t.Fatal("missing required argument accepted")
	}
	txt, err := r.render(map[string]string{"naa": "naa.600a\nnaa.600b"}, true)
	if err != nil || !strings.Contains(txt, "naa.600a\nnaa.600b") {
		t.Fatalf("multiline: %v %s", err, txt)
	}
	txt, _ = recipe("slow_application").render(map[string]string{"vm": "ora\n  db"}, true)
	if !strings.Contains(txt, "why ora db is slow (look back 3h)") {
		t.Fatalf("one line and default window: %s", txt[:120])
	}
}

// The prompts and resources answer without an estate (and in -short).
func TestMCPPromptsDirect(t *testing.T) {
	s := &Server{MCP: &MCPConfig{Open: true}}
	call := func(method, params string) (map[string]any, *rpcErr) {
		res, e := s.mcpCall(nil, "test", rpcReq{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: method, Params: json.RawMessage(params)})
		b, _ := json.Marshal(res)
		var m map[string]any
		json.Unmarshal(b, &m)
		return m, e
	}
	if _, e := call("prompts/get", `{"name":"no_such"}`); e == nil || e.Code != -32602 {
		t.Fatalf("unknown prompt: %+v", e)
	}
	if _, e := call("prompts/get", `{"name":"array_upgrade_readiness","arguments":{}}`); e == nil || e.Code != -32602 {
		t.Fatalf("missing argument: %+v", e)
	}
	if _, e := call("resources/read", `{"uri":"sanset://nope"}`); e == nil || e.Code != -32002 {
		t.Fatalf("unknown resource: %+v", e)
	}
	m, e := call("resources/read", `{"uri":"sanset://thresholds"}`)
	if e != nil || !strings.Contains(m["contents"].([]any)[0].(map[string]any)["text"].(string), `"slow_ms": 5`) {
		t.Fatalf("thresholds: %+v %+v", m, e)
	}
}

// End to end over /mcp: initialize advertises prompts and resources, and a
// prompt and a resource round-trip.
func TestMCPPromptsAndResources(t *testing.T) {
	_, h := aiDemo(t)
	const tok = "0123456789abcdef0123"
	_, res := rpc(t, h, tok, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	caps := res["result"].(map[string]any)["capabilities"].(map[string]any)
	if caps["prompts"] == nil || caps["resources"] == nil || caps["tools"] == nil {
		t.Fatalf("capabilities: %+v", caps)
	}
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":2,"method":"prompts/list"}`)
	ps := res["result"].(map[string]any)["prompts"].([]any)
	if len(ps) != len(Recipes()) {
		t.Fatalf("prompts/list: %d", len(ps))
	}
	var names []string
	for _, p := range ps {
		names = append(names, p.(map[string]any)["name"].(string))
	}
	if !slices.Contains(names, "array_upgrade_readiness") {
		t.Fatalf("prompts: %v", names)
	}
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":3,"method":"prompts/get","params":{"name":"array_upgrade_readiness","arguments":{"array":"000120000001"}}}`)
	msgs := res["result"].(map[string]any)["messages"].([]any)
	m := msgs[0].(map[string]any)
	text := m["content"].(map[string]any)["text"].(string)
	if m["role"] != "user" || !strings.Contains(text, "000120000001 is ready for a code upgrade") || !strings.Contains(text, "`check_change`") {
		t.Fatalf("prompts/get: %+v", res)
	}
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":4,"method":"prompts/get","params":{"name":"lun_removal_check"}}`)
	if res["error"].(map[string]any)["code"].(float64) != -32602 {
		t.Fatalf("missing argument: %+v", res)
	}
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":5,"method":"resources/list"}`)
	if rs := res["result"].(map[string]any)["resources"].([]any); len(rs) != len(mcpResourceList) {
		t.Fatalf("resources/list: %+v", res)
	}
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":6,"method":"resources/read","params":{"uri":"sanset://docs/diagnosis"}}`)
	c := res["result"].(map[string]any)["contents"].([]any)[0].(map[string]any)
	if c["mimeType"] != "text/markdown" || !strings.Contains(c["text"].(string), "pmax-fe-director") {
		t.Fatalf("resources/read: %+v", res)
	}
}

// Ask gives the model the matching recipe as its plan, and says which.
func TestAskUsesRecipe(t *testing.T) {
	s, h := aiDemo(t)
	fm := &fakeModel{}
	s.AI = NewAssistant(fm)
	var a askResp
	post(t, h, "/api/ai/ask", askReq{Question: "Is it safe to upgrade array 000120000001 on Sunday?"}, &a)
	if a.Recipe != "array_upgrade_readiness" || !strings.Contains(fm.system, "health_scores") || !strings.Contains(fm.system, "Is this array ready") {
		t.Fatalf("recipe %q, system: %s", a.Recipe, fm.system[max(0, len(fm.system)-600):])
	}
	a = askResp{}
	post(t, h, "/api/ai/ask", askReq{Question: "Which pools fill up in the next 90 days?"}, &a)
	if a.Recipe != "" || strings.Contains(fm.system, "recipe") {
		t.Fatalf("no recipe expected: %q", a.Recipe)
	}
}

// mcpres/causes.md is the "Causes" section of docs/diagnosis.md.
func TestCausesDocSync(t *testing.T) {
	b, err := os.ReadFile("../../docs/diagnosis.md")
	if err != nil {
		t.Skip("docs not here:", err)
	}
	doc := string(b)
	i := strings.Index(doc, "## Causes, in the order they are ruled in")
	if i < 0 {
		t.Fatal("docs/diagnosis.md has no Causes section")
	}
	sec := doc[i:]
	if j := strings.Index(sec[3:], "\n## "); j >= 0 {
		sec = sec[:j+4]
	}
	if *updateCauses {
		os.WriteFile("mcpres/causes.md", []byte(sec), 0o644)
		return
	}
	if sec != causesDoc {
		t.Fatal("internal/api/mcpres/causes.md differs from docs/diagnosis.md: go test ./internal/api -run TestCausesDocSync -update")
	}
}
