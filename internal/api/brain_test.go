package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/brain"
	"github.com/peleg2312/sanset/internal/config"
)

func TestBrainSettings(t *testing.T) {
	s, ovPath := settingsServer(t, "everyone")
	tokPath := filepath.Join(t.TempDir(), "brain", "gitlab-token")
	rt := brain.NewRuntime(config.Brain{}, "test")
	s.Brain = &BrainConf{Runtime: rt, TokenStore: &FileTokenStore{Path: tokPath}, Token: func() string { b, _ := os.ReadFile(tokPath); return strings.TrimSpace(string(b)) }}
	s.Settings.Apply = s.ApplyLive
	h := s.Handler()
	var cur settingsResp
	get(t, h, "/api/settings", &cur)
	if cur.Brain.Ref != "main" || cur.Brain.Servers == nil {
		t.Fatalf("brain view: %+v", cur.Brain)
	}
	// A pasted project URL is split; a token never goes into the overlay.
	val := map[string]any{"gitlab_url": "https://gitlab.corp.local/storage/brain-san.git", "project": "", "ref": "main",
		"servers": []map[string]any{{"name": "mds", "disabled": true}, {"name": "powermax"}}}
	b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": val})
	rec, got := put(t, h, "PUT", "/api/settings/brain", string(b))
	if rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if got.Brain.GitLabURL != "https://gitlab.corp.local" || got.Brain.Project != "storage/brain-san" || len(got.Brain.Servers) != 1 {
		t.Fatalf("saved: %+v", got.Brain)
	}
	if !strings.Contains(got.History[0].What, "servers off: mds") {
		t.Fatalf("history: %+v", got.History)
	}
	if c := rt.Config(); c.Project != "storage/brain-san" || !c.Server("mds").Disabled {
		t.Fatalf("not applied live: %+v", c)
	}
	// Bad values are refused.
	b, _ = json.Marshal(map[string]any{"version": got.Version, "value": map[string]any{"gitlab_url": "ftp://x", "project": "a/b"}})
	if rec, _ := put(t, h, "PUT", "/api/settings/brain", string(b)); rec.Code != 400 {
		t.Fatalf("bad url: %d", rec.Code)
	}
	b, _ = json.Marshal(map[string]any{"version": got.Version, "value": map[string]any{"gitlab_url": "https://g", "project": "a/b", "ca_file": "/etc/passwd"}})
	if rec, _ := put(t, h, "PUT", "/api/settings/brain", string(b)); rec.Code != 400 {
		t.Fatalf("CA outside the allowed folders: %d", rec.Code)
	}
	// The token goes to its file (the Secret in Kubernetes), never the overlay.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("PUT", "/api/brain/token", strings.NewReader(`{"Token":"glpat-abc123"}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("token: %d %s", rec.Code, rec.Body)
	}
	if b, _ := os.ReadFile(tokPath); strings.TrimSpace(string(b)) != "glpat-abc123" {
		t.Fatal("token not written")
	}
	if ov, _ := os.ReadFile(ovPath); strings.Contains(string(ov), "glpat") {
		t.Fatal("token in the overlay")
	}
	var bv brainView
	get(t, h, "/api/brain", &bv)
	if !bv.On || !bv.Token || bv.Bundle != nil {
		t.Fatalf("brain view: %+v", bv)
	}
	// Back to config.yaml.
	get(t, h, "/api/settings", &cur)
	if rec, _ := put(t, h, "DELETE", "/api/settings/brain?version="+cur.Version, ""); rec.Code != 200 || rt.Config().On() {
		t.Fatalf("reset: %d on=%v", rec.Code, rt.Config().On())
	}
}

func TestBrainAsk(t *testing.T) {
	s := &Server{Snaps: &Snapshots{}}
	rt := brain.NewRuntime(config.Brain{Demo: true}, "test")
	s.Brain = &BrainConf{Runtime: rt}
	h := s.Handler()
	names := map[string]bool{}
	for _, t := range s.aiTools() {
		names[t.Name] = true
	}
	if !names["brain_skill"] || !names["brain_call"] || !names["diagnose_vm"] {
		t.Fatalf("tools: %v", names)
	}
	if p := s.brainPrompt(); !strings.Contains(p, "trace-path") {
		t.Fatal("prompt lacks the skills")
	}
	ctx := context.Background()
	text, isErr, err := s.runAITool(ctx, "brain_skill", map[string]any{"name": "powermax-performance"})
	if err != nil || isErr || !strings.Contains(text, "references/thresholds.md") {
		t.Fatalf("skill: %q %v %v", text, isErr, err)
	}
	text, isErr, _ = s.runAITool(ctx, "brain_tools", map[string]any{"server": "powermax"})
	if isErr || strings.Contains(text, "delete_volume") || !strings.Contains(text, "get_storage_group") {
		t.Fatalf("tools: %s", text)
	}
	text, isErr, _ = s.runAITool(ctx, "brain_call", map[string]any{"server": "powermax", "tool": "get_storage_group", "arguments": map[string]any{"storage_group": "SG_OCP_PROD02"}})
	if isErr || !strings.Contains(text, "From brain server powermax") || !strings.Contains(text, "6.8") {
		t.Fatalf("call: %s", text)
	}
	if text, isErr, _ = s.runAITool(ctx, "brain_call", map[string]any{"server": "mds", "tool": "run_command", "arguments": map[string]any{"command": "show ver"}}); !isErr {
		t.Fatalf("run_command must be refused: %s", text)
	}
	if _, isErr, _ = s.runAITool(ctx, "brain_call", map[string]any{"server": "sanset", "tool": "vm"}); !isErr {
		t.Fatal("SANset must not call itself")
	}
	// Without a model, Ask answers note questions from the brain.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, jsonReq("POST", "/api/ai/ask", strings.NewReader(`{"Question":"What did we learn about the uni02 failover?"}`)))
	var ans askResp
	json.Unmarshal(rec.Body.Bytes(), &ans)
	if !strings.Contains(ans.Answer, "uni02-failover") || ans.Steps[0].Tool != "brain_search" {
		t.Fatalf("plain ask: %d %+v", rec.Code, ans)
	}
	// Ask may be told not to use the brain.
	off := false
	rt.Apply(config.Brain{Demo: true, Ask: &off})
	if len(s.aiTools()) != len(toolList) || s.brainPrompt() != "" {
		t.Fatal("brain still used with ask: false")
	}
}

func TestBrainRelatedAndLive(t *testing.T) {
	s := &Server{Snaps: &Snapshots{}}
	s.Brain = &BrainConf{Runtime: brain.NewRuntime(config.Brain{Demo: true}, "test")}
	h := s.Handler()
	var rel struct{ Hits []brain.Hit }
	get(t, h, "/api/brain/related?q="+strings.ReplaceAll("slow drain esx-r07-15 mds-b-03 fabric B", " ", "+"), &rel)
	if len(rel.Hits) == 0 || !strings.Contains(rel.Hits[0].Path, "incidents/2026-11-20") {
		t.Fatalf("related: %+v", rel.Hits)
	}
	var kinds struct{ Kinds map[string]string }
	get(t, h, "/api/brain/live", &kinds)
	if kinds.Kinds["sg"] != "powermax get_storage_group" || kinds.Kinds["switch_port"] == "" || kinds.Kinds["wwpn"] != "" {
		t.Fatalf("kinds: %v", kinds.Kinds)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, jsonReq("POST", "/api/brain/live", strings.NewReader(`{"Kind":"sg","Name":"SG_OCP_PROD02","Array":"000197900198"}`)))
	var live map[string]any
	json.Unmarshal(rec.Body.Bytes(), &live)
	if !strings.Contains(fmt.Sprint(live["Text"]), `"response_time_ms":6.8`) || fmt.Sprint(live["Args"]) != "map[array_id:000197900198 include_volumes:false storage_group:SG_OCP_PROD02]" {
		t.Fatalf("live: %d %v", rec.Code, live)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, jsonReq("POST", "/api/brain/live", strings.NewReader(`{"Kind":"wwpn","WWPN":"x"}`)))
	if rec.Code != 404 {
		t.Fatalf("wwpn without a tool: %d", rec.Code)
	}
}

// jsonReq is a write the way the UI sends it (JSON, so the same-origin guard lets it in).
func jsonReq(method, path string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Content-Type", "application/json")
	return req
}

// A live read names its array (or switch): SG names repeat across arrays.
// A value is filled in once: "{array}" typed as a name stays as typed.
func TestBrainLiveNeedsWhich(t *testing.T) {
	s := &Server{Snaps: &Snapshots{}}
	s.Brain = &BrainConf{Runtime: brain.NewRuntime(config.Brain{Demo: true}, "test")}
	h := s.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, jsonReq("POST", "/api/brain/live", strings.NewReader(`{"Kind":"sg","Name":"SG_OCP_PROD02"}`)))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "array") {
		t.Fatalf("sg without array: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, jsonReq("POST", "/api/brain/live", strings.NewReader(`{"Kind":"sg","Name":"{array}","Array":"000197900198"}`)))
	var live map[string]any
	json.Unmarshal(rec.Body.Bytes(), &live)
	if args, _ := live["Args"].(map[string]any); args["storage_group"] != "{array}" || args["array_id"] != "000197900198" {
		t.Fatalf("args: %d %v", rec.Code, live)
	}
}

// A brain server that hangs must not hold every page's GET /api/brain/live.
func TestBrainLiveKindsDoNotHang(t *testing.T) {
	old := liveListWait
	liveListWait = 300 * time.Millisecond
	defer func() { liveListWait = old }()
	stop := make(chan struct{})
	defer close(stop)
	rt := brain.NewRuntime(config.Brain{GitLabURL: "https://gitlab.corp.local", Project: "storage/brain-san"}, "test")
	rt.Transport = rtFunc(func(r *http.Request) (*http.Response, error) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
		return nil, errors.New("hung")
	})
	rt.Set(&brain.State{Bundle: &brain.Bundle{Servers: []brain.Server{
		{Name: "powermax", Type: "http", URL: "http://pm.corp.local/mcp"}, {Name: "mds", Type: "http", URL: "http://mds.corp.local/mcp"}}}})
	s := &Server{Snaps: &Snapshots{}, Brain: &BrainConf{Runtime: rt}}
	h := s.Handler()
	t0 := time.Now()
	var kinds struct{ Kinds map[string]string }
	get(t, h, "/api/brain/live", &kinds)
	if d := time.Since(t0); d > 2*time.Second || len(kinds.Kinds) != 0 {
		t.Fatalf("took %v, kinds %v", d, kinds.Kinds)
	}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Test connection with a GitLab address typed on the screen and no token:
// the saved token is sent only to the saved GitLab, never to another host.
func TestBrainTestKeepsTokenHome(t *testing.T) {
	var seen []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("PRIVATE-TOKEN"))
		http.Error(w, "no", http.StatusNotFound)
	}))
	defer srv.Close()
	s, _ := settingsServer(t, "everyone")
	rt := brain.NewRuntime(config.Brain{GitLabURL: "https://gitlab.corp.local", Project: "storage/brain-san"}, "test")
	s.Brain = &BrainConf{Runtime: rt, Token: func() string { return "glpat-saved" }}
	h := s.Handler()
	test := func(url, token string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"brain": map[string]any{"gitlab_url": url, "project": "storage/brain-san", "insecure_skip_verify": true}, "token": token})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/brain/test", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := test(srv.URL, ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "type the token") {
		t.Fatalf("another host with the saved token: %d %s", rec.Code, rec.Body)
	}
	if len(seen) != 0 {
		t.Fatalf("the other host was called: %q", seen)
	}
	// A token typed for the test may go to the typed address.
	test(srv.URL, "glpat-typed")
	if len(seen) == 0 || seen[0] != "glpat-typed" {
		t.Fatalf("typed token: %q", seen)
	}
	// The saved GitLab itself still gets the saved token.
	rt.Apply(config.Brain{GitLabURL: srv.URL, Project: "storage/brain-san", Insecure: true})
	seen = nil
	test(srv.URL, "")
	if len(seen) == 0 || seen[0] != "glpat-saved" {
		t.Fatalf("saved host, saved token: %q", seen)
	}
}
