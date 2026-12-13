package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// aiDemo is a small demo estate (with the planted slow VMs) behind a Server.
func aiDemo(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	vm := httptest.NewServer(dm)
	t.Cleanup(vm.Close)
	col := httptest.NewServer(&demo.OnDemand{M: dm})
	t.Cleanup(col.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	tok := filepath.Join(t.TempDir(), "tokens")
	os.WriteFile(tok, []byte("# brain clients\nbrain-san 0123456789abcdef0123\n"), 0o600)
	s := &Server{Snaps: snaps, UI: fstest.MapFS{"index.html": {Data: []byte("<html>ui</html>")}}, Metrics: &VMClient{URL: vm.URL}, CollectorURL: col.URL, MCP: &MCPConfig{TokensFile: tok, Version: "test"}}
	return s, s.Handler()
}

func rpc(t *testing.T, h http.Handler, token, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func toolText(t *testing.T, res map[string]any) (string, bool) {
	t.Helper()
	r, _ := res["result"].(map[string]any)
	c, _ := r["content"].([]any)
	if len(c) != 1 {
		t.Fatalf("tool result: %+v", res)
	}
	isErr, _ := r["isError"].(bool)
	return c[0].(map[string]any)["text"].(string), isErr
}

func TestMCP(t *testing.T) {
	_, h := aiDemo(t)
	const tok = "0123456789abcdef0123"
	if code, _ := rpc(t, h, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := rpc(t, h, "wrong-token-wrong-token", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`); code != 401 {
		t.Fatalf("wrong token: %d", code)
	}
	_, res := rpc(t, h, tok, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"claude-code","version":"2"}}}`)
	r := res["result"].(map[string]any)
	if r["protocolVersion"] != "2025-06-18" || r["serverInfo"].(map[string]any)["name"] != "sanset" {
		t.Fatalf("initialize: %+v", res)
	}
	if code, _ := rpc(t, h, tok, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != 202 {
		t.Fatalf("notification: %d", code)
	}
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := res["result"].(map[string]any)["tools"].([]any)
	if len(tools) != len(Tools()) {
		t.Fatalf("tools/list: %d", len(tools))
	}
	for _, x := range tools {
		if x.(map[string]any)["annotations"].(map[string]any)["readOnlyHint"] != true {
			t.Errorf("%v not read-only", x.(map[string]any)["name"])
		}
	}

	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"query":"ora-prod-db7"}}}`)
	if txt, isErr := toolText(t, res); isErr || !strings.Contains(txt, "ora-prod-db71") {
		t.Fatalf("search: %s", txt)
	}
	// A VM by name alone: the tool finds its vCenter.
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"diagnose_vm","arguments":{"name":"ora-prod-db71"}}}`)
	txt, isErr := toolText(t, res)
	var d Diagnosis
	if json.Unmarshal([]byte(txt), &d); isErr || d.Verdict.Case != "pmax-fe-director" {
		t.Fatalf("diagnose_vm: %s", txt[:min(len(txt), 400)])
	}
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"vm_latency","arguments":{"name":"ora-prod-db71","range":"6h"}}}`)
	if txt, isErr := toolText(t, res); isErr || !strings.Contains(txt, `"write_latency_ms":{"avg"`) {
		t.Fatalf("vm_latency: %s", txt)
	}
	// Bad input is an answer the model reads, not a protocol error.
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"vm","arguments":{"name":"no-such-vm-anywhere"}}}`)
	if txt, isErr := toolText(t, res); !isErr || !strings.Contains(txt, "no vm named") {
		t.Fatalf("missing vm: %v %s", isErr, txt)
	}
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"drop_table","arguments":{}}}`)
	if _, isErr := toolText(t, res); !isErr {
		t.Fatal("unknown tool answered")
	}
	_, res = rpc(t, h, tok, `{"jsonrpc":"2.0","id":8,"method":"completion/complete"}`)
	if res["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("unknown method: %+v", res)
	}
	// Every tool answers on the demo estate (no tool should fail on good input).
	for _, c := range []struct{ tool, args string }{
		{"estate_summary", `{}`}, {"slow_now", `{"limit":5}`}, {"insights", `{}`}, {"vm", `{"name":"ora-prod-db71"}`},
		{"list_vms", `{"sort":"-lat","limit":5}`}, {"list_luns", `{"kind":"orphan","limit":5}`}, {"fabric_health", `{}`},
		{"impact", `{"kind":"fabric","value":"B","limit":5}`}, {"capacity", `{"limit":5}`}, {"capacity_by_owner", `{"limit":5}`},
		{"capacity_by_owner", `{"view":"groups","limit":5}`}, {"reclaim", `{"limit":5}`}, {"openshift_volumes", `{}`}, {"sources", `{}`}, {"problems", `{}`},
	} {
		_, res := rpc(t, h, tok, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"`+c.tool+`","arguments":`+c.args+`}}`)
		if txt, isErr := toolText(t, res); isErr || len(txt) < 10 || len(txt) > maxToolBytes+200 {
			t.Errorf("%s %s: error=%v %d bytes: %s", c.tool, c.args, isErr, len(txt), txt[:min(len(txt), 300)])
		}
	}
}

func TestInsights(t *testing.T) {
	_, h := aiDemo(t)
	var in insightsResp
	if code := get(t, h, "/api/insights?days=3650", &in); code != 200 {
		t.Fatalf("insights: %d", code)
	}
	if in.BaselineFrom != "stored" || in.OffNormalTotal == 0 { // the demo serves stored baselines
		t.Fatalf("insights: %+v", in)
	}
	kinds := map[string]bool{}
	for _, o := range in.OffNormal {
		kinds[o.Kind] = true
		if o.NowMs < lim().SlowMs || o.NowMs < lim().SlowRatio*o.NormalMs {
			t.Errorf("not off normal: %+v", o)
		}
	}
	for _, k := range []string{"sg", "pflex"} { // the small estate has no NetApp cases
		if !kinds[k] {
			t.Errorf("no %s off normal in the demo: %+v", k, in.OffNormal)
		}
	}
	if len(in.FillingUp) == 0 {
		t.Errorf("no pool filling up within 10 years")
	}
}

func post(t *testing.T, h http.Handler, path string, body any, out any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if out != nil && rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	return rec.Code
}

func TestAssistantWithoutModel(t *testing.T) {
	_, h := aiDemo(t)
	for _, c := range []struct{ q, tool, want string }{
		{"Why is ora-prod-db71 slow?", "diagnose_vm", "ora-prod-db71"},
		{"What is slow right now?", "slow_now", "VMs are slow now"},
		{"What is off normal right now?", "insights", "normal"},
		{"What breaks if I reboot fabric B?", "impact", "fabric B"},
		{"Which pools fill up soon?", "capacity", "pool"},
		{"Can I remove LUNs nobody uses?", "reclaim", "Reclaim page"},
		{"What is wrong right now?", "slow_now", "worst first (as on Home)"},
		{"Is the fabric ok?", "fabric_congestion", "The fabric is not OK"},
	} {
		var a askResp
		if code := post(t, h, "/api/ai/ask", askReq{Question: c.q}, &a); code != 200 || a.By != "sanset" ||
			len(a.Steps) == 0 || a.Steps[0].Tool != c.tool || !strings.Contains(a.Answer, c.want) {
			t.Errorf("%q: %d %+v", c.q, code, a)
		}
	}
}

// fakeModel asks for one tool, then answers with what the tool said.
type fakeModel struct {
	asked  []string
	system string
}

func (f *fakeModel) Name() string { return "fake" }
func (f *fakeModel) Extract(ctx context.Context, system, prompt string, tool Tool) (map[string]any, error) {
	return map[string]any{"steps": []any{
		map[string]any{"text": "reboot both", "action": "down", "targets": []any{
			map[string]any{"kind": "host", "name": "esx-r07-15"}, map[string]any{"kind": "host", "name": "no-such-host"}}},
	}}, nil
}
func (f *fakeModel) Agent(ctx context.Context, system string, turns []ChatTurn, tools []Tool, run ToolRunner) (string, []Step, error) {
	f.asked = append(f.asked, turns[len(turns)-1].Text)
	f.system = system
	txt, isErr := run(ctx, "diagnose_vm", map[string]any{"name": "ora-prod-db71"})
	var d Diagnosis
	json.Unmarshal([]byte(txt), &d)
	return "Verdict: " + d.Verdict.Case, []Step{{Tool: "diagnose_vm", Error: isErr}}, nil
}

func TestAssistantWithModel(t *testing.T) {
	s, h := aiDemo(t)
	fm := &fakeModel{}
	s.AI = NewAssistant(fm)
	var st struct{ Model string }
	if get(t, h, "/api/ai", &st); st.Model != "fake" {
		t.Fatalf("status: %+v", st)
	}
	var a askResp
	if post(t, h, "/api/ai/ask", askReq{Question: "why is ora-prod-db71 slow", History: []ChatTurn{{"user", "hi"}, {"assistant", "hello"}}}, &a); a.Answer != "Verdict: pmax-fe-director" || a.By != "fake" {
		t.Fatalf("ask: %+v", a)
	}
}

// "Nothing is wrong" only when every check answered.
func TestNowPlainNoFalseGreen(t *testing.T) {
	ok := func(tool string, _ map[string]any) (map[string]any, bool) { return map[string]any{}, true }
	for _, c := range []struct {
		name string
		call askCall
		want string
	}{
		{"all read", ok, "Nothing is wrong right now"},
		{"latency down", func(tool string, a map[string]any) (map[string]any, bool) {
			if tool == "slow_now" {
				return nil, false
			}
			return ok(tool, a)
		}, "could not read storage latency"},
		{"latency partial", func(tool string, a map[string]any) (map[string]any, bool) {
			if tool == "slow_now" {
				return map[string]any{"Errors": []any{"aria-01: timeout"}}, true
			}
			return ok(tool, a)
		}, "part of storage latency (aria-01: timeout)"},
		{"problem and sources down", func(tool string, a map[string]any) (map[string]any, bool) {
			switch tool {
			case "sources":
				return nil, false
			case "problems":
				return map[string]any{"Problems": []any{map[string]any{"Title": "Array port down"}}}, true
			}
			return ok(tool, a)
		}, "Not read: source freshness"},
		{"write pending", func(tool string, a map[string]any) (map[string]any, bool) {
			if tool == "slow_now" {
				return map[string]any{"Causes": []any{map[string]any{"Kind": "writepend", "Array": "000120001234", "Pending": 82.0, "Objects": 3.0, "Count": 40.0},
					map[string]any{"Kind": "srdf", "Array": "000120001234", "Group": "11", "Remote": "000120009999", "RDFTime": 4.2, "Objects": 1.0, "Count": 5.0}}}, true
			}
			return ok(tool, a)
		}, "PowerMax 000120001234 cache write pending 82%: 3 groups, 40 VMs slow on writes"},
		{"srdf", func(tool string, a map[string]any) (map[string]any, bool) {
			if tool == "slow_now" {
				return map[string]any{"Causes": []any{map[string]any{"Kind": "srdf", "Array": "000120001234", "Group": "11", "Remote": "000120009999", "RDFTime": 4.2, "Objects": 1.0, "Count": 5.0}}}, true
			}
			return ok(tool, a)
		}, "SRDF/S RDF group 11 on PowerMax 000120001234 to PowerMax 000120009999, remote write time 4.2 ms: 1 group, 5 VMs slow on writes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := nowPlain(c.call); !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q in it", got, c.want)
			}
		})
	}
}

// hungModel never answers in time (a gateway that hangs).
type hungModel struct{ fakeModel }

func (h *hungModel) Agent(ctx context.Context, system string, turns []ChatTurn, tools []Tool, run ToolRunner) (string, []Step, error) {
	<-ctx.Done()
	return "", nil, errors.New("the model took too long")
}

// The model used up all its time: the basic answer still comes, from live
// tools, not "context deadline exceeded".
func TestAskFallbackAfterModelTimeout(t *testing.T) {
	s, h := aiDemo(t)
	s.AI = NewAssistant(&hungModel{})
	old := askTimeout
	askTimeout = 200 * time.Millisecond
	defer func() { askTimeout = old }()
	var a askResp
	if code := post(t, h, "/api/ai/ask", askReq{Question: "Why is ora-prod-db71 slow?"}, &a); code != 200 || a.By != "sanset" ||
		!strings.Contains(a.Answer, "ora-prod-db71") || strings.Contains(a.Answer, "deadline") || !strings.Contains(a.Note, "took too long") {
		t.Fatalf("fallback: %d %+v", code, a)
	}
}

// Reclaim without sizes: no "0 GiB provisioned", no "About 0 GiB".
func TestAskReclaimUnknownSizes(t *testing.T) {
	s, _ := aiDemo(t)
	run := func(ctx context.Context, name string, a map[string]any) (string, bool) {
		if name != "reclaim" {
			return "{}", false
		}
		return `{"Totals":{"lun":{"Count":2500,"Safe":0,"Bytes":0,"AllocBytes":0,"AllocKnown":0},"datastore":{"Count":310,"Safe":3,"Bytes":3096224743817216,"AllocBytes":0,"AllocKnown":0}}}`, false
	}
	a := s.askPlain(context.Background(), "Can I remove LUNs nobody uses?", run)
	if strings.Contains(a.Answer, "0 GB") || !strings.Contains(a.Answer, "2,500 LUNs, 310 datastores (2816.0 TB provisioned)") || !strings.Contains(a.Answer, "3 of them") {
		t.Fatalf("reclaim: %q", a.Answer)
	}
}

func TestCutUTF8(t *testing.T) {
	q := strings.Repeat("ש", 1500) // 2 bytes each
	if c := cutUTF8(q, 2001); !utf8.ValidString(c) || len(c) != 2000 {
		t.Fatalf("cut: %d valid=%v", len(c), utf8.ValidString(c))
	}
	if cutUTF8("abc", 10) != "abc" {
		t.Fatal("short string changed")
	}
}

// TestAskImpactAgrees: Ask without a model answers "what breaks if" for a
// switch and a short host name (both said "Name what goes down" before), with
// the Impact page's counts; two elements go to Change plan check.
func TestAskImpactAgrees(t *testing.T) {
	s, h := aiDemo(t)
	ref, err := s.Snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	sws, err := ref.Snap.Switches(context.Background())
	ref.Release()
	if err != nil || len(sws) < 2 {
		t.Fatalf("switches %v %v", sws, err)
	}
	var hosts struct{ Rows []struct{ VC, Name string } }
	if code := get(t, h, "/api/hosts?limit=1", &hosts); code != 200 || len(hosts.Rows) == 0 {
		t.Fatalf("hosts %d", code)
	}
	host := hosts.Rows[0]
	short, _, _ := strings.Cut(host.Name, ".")
	for _, c := range []struct{ q, kind, value string }{
		{"What breaks if I reboot " + sws[0].Name + "?", "switch", sws[0].Name},
		{"what breaks if " + short + " goes down", "host", host.VC + "/" + host.Name},
	} {
		var a askResp
		if code := post(t, h, "/api/ai/ask", askReq{Question: c.q}, &a); code != 200 || len(a.Steps) == 0 || a.Steps[len(a.Steps)-1].Tool != "impact" {
			t.Fatalf("%q: %d %+v", c.q, code, a)
		}
		var im struct{ LoseAccessCount, LoseRedundancyCount int }
		get(t, h, "/api/impact?kind="+c.kind+"&value="+url.QueryEscape(c.value), &im)
		want := fmt.Sprintf("cuts %s VMs off", commas(float64(im.LoseAccessCount)))
		if im.LoseAccessCount == 0 {
			want = "cuts no VM off"
		}
		if c.kind == "host" {
			want = fmt.Sprintf("runs %s VMs: they stop unless moved first", commas(float64(im.LoseAccessCount)))
		}
		if !strings.Contains(a.Answer, want) || (im.LoseRedundancyCount > 0 && !strings.Contains(a.Answer, commas(float64(im.LoseRedundancyCount)))) {
			t.Errorf("%q: %q, impact %+v", c.q, a.Answer, im)
		}
	}
	var a askResp
	q := "what breaks if I reboot " + sws[0].Name + " and " + sws[1].Name
	if code := post(t, h, "/api/ai/ask", askReq{Question: q}, &a); code != 200 || len(a.Steps) == 0 || a.Steps[len(a.Steps)-1].Tool != "check_change" || !strings.Contains(a.Answer, "Change plan check") {
		t.Errorf("%q: %d %+v", q, code, a)
	}
}
