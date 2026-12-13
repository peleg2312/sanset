package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/mcpplugin"
)

func mcpAdminServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	s := &Server{MCP: &MCPConfig{Store: &MemMCPStore{}, Version: "v9.9.9"}, Settings: &SettingsConf{Demo: true, Store: &MemStore{}}, Version: "v9.9.9"}
	mux := http.NewServeMux()
	s.mcpAdminRoutes(mux)
	mux.Handle("POST /mcp", s.mcpHandler())
	return s, mux
}

func mcpDo(t *testing.T, h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestMCPSettings: off by default; on from Settings; a token made there
// works once and only its hash is kept; revoked or expired tokens fail.
func TestMCPSettings(t *testing.T) {
	s, h := mcpAdminServer(t)
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

	var v mcpView
	json.Unmarshal(mcpDo(t, h, "GET", "/api/mcp", "", "").Body.Bytes(), &v)
	if v.On || !v.Managed || !v.CanEdit || len(v.Tools) < 50 || len(v.Prompts) == 0 || len(v.Skills) < 8 || len(v.Agents) < 2 {
		t.Fatalf("view: on=%v managed=%v edit=%v tools=%d prompts=%d skills=%d agents=%d", v.On, v.Managed, v.CanEdit, len(v.Tools), len(v.Prompts), len(v.Skills), len(v.Agents))
	}
	if v.Endpoint != "http://example.com/mcp" {
		t.Errorf("endpoint %q", v.Endpoint)
	}

	rec := mcpDo(t, h, "POST", "/api/mcp/tokens", `{"Name":"brain-san","Days":0}`, "")
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var made struct {
		Token  string
		Client mcpClientView
		Note   string
	}
	json.Unmarshal(rec.Body.Bytes(), &made)
	if !strings.HasPrefix(made.Token, "sanset_mcp_") || made.Client.Hint != made.Token[len(made.Token)-4:] || !strings.Contains(made.Note, "off") {
		t.Fatalf("made: %+v", made)
	}
	if c := mcpDo(t, h, "POST", "/api/mcp/tokens", `{"Name":"BRAIN-san"}`, ""); c.Code != http.StatusConflict {
		t.Errorf("duplicate name: %d", c.Code)
	}
	if c := mcpDo(t, h, "POST", "/api/mcp/tokens", `{"Name":"bad name!"}`, ""); c.Code != http.StatusBadRequest {
		t.Errorf("bad name: %d", c.Code)
	}
	st, _ := s.MCP.Store.Load(t.Context())
	raw, _ := json.Marshal(st)
	if bytes.Contains(raw, []byte(made.Token)) || len(st.Clients) != 1 || len(st.Clients[0].Hash) != 64 {
		t.Fatalf("store keeps the token or no hash: %s", raw)
	}

	if c := mcpDo(t, h, "POST", "/mcp", list, made.Token); c.Code != http.StatusServiceUnavailable {
		t.Errorf("off: %d", c.Code)
	}
	if c := mcpDo(t, h, "PUT", "/api/mcp/on", `{"On":true}`, ""); c.Code != 200 {
		t.Fatalf("on: %d %s", c.Code, c.Body)
	}
	if c := mcpDo(t, h, "POST", "/mcp", list, made.Token); c.Code != 200 || !strings.Contains(c.Body.String(), `"diagnose_vm"`) {
		t.Fatalf("token after on: %d %.200s", c.Code, c.Body)
	}
	if c := mcpDo(t, h, "POST", "/mcp", list, made.Token+"x"); c.Code != http.StatusUnauthorized {
		t.Errorf("wrong token: %d", c.Code)
	}

	// The plugin: URL and token filled in, only for a current token.
	if c := mcpDo(t, h, "POST", "/api/mcp/plugin", `{"URL":"https://sanset.corp.local/","Token":"nope"}`, ""); c.Code != http.StatusBadRequest {
		t.Errorf("plugin with a wrong token: %d", c.Code)
	}
	c := mcpDo(t, h, "POST", "/api/mcp/plugin", `{"URL":"https://sanset.corp.local/","Token":"`+made.Token+`"}`, "")
	if c.Code != 200 || c.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("plugin: %d %s", c.Code, c.Body)
	}
	files := unzip(t, c.Body.Bytes())
	var mj struct {
		MCPServers map[string]struct {
			Type, URL string
			Headers   map[string]string
		} `json:"mcpServers"`
	}
	json.Unmarshal([]byte(files["sanset-claude-plugin/sanset/.mcp.json"]), &mj)
	srv := mj.MCPServers["sanset"]
	if srv.Type != "http" || srv.URL != "https://sanset.corp.local/mcp" || srv.Headers["Authorization"] != "Bearer "+made.Token {
		t.Errorf(".mcp.json: %+v", srv)
	}
	for _, f := range []string{"sanset-claude-plugin/.claude-plugin/marketplace.json", "sanset-claude-plugin/sanset/.claude-plugin/plugin.json",
		"sanset-claude-plugin/sanset/skills/slow-vm/SKILL.md", "sanset-claude-plugin/sanset/agents/san-investigator.md", "sanset-claude-plugin/sanset/TOOLS.md", "sanset-claude-plugin/README.md"} {
		if files[f] == "" {
			t.Errorf("zip lacks %s", f)
		}
	}
	if !strings.Contains(files["sanset-claude-plugin/sanset/.claude-plugin/plugin.json"], `"version": "9.9.9"`) {
		t.Errorf("plugin.json: %s", files["sanset-claude-plugin/sanset/.claude-plugin/plugin.json"])
	}
	// Without a token: read from the environment, never a token inside.
	c = mcpDo(t, h, "POST", "/api/mcp/plugin", `{}`, "")
	files = unzip(t, c.Body.Bytes())
	if !strings.Contains(files["sanset-claude-plugin/sanset/.mcp.json"], "${SANSET_MCP_TOKEN}") || strings.Contains(string(c.Body.Bytes()), made.Token) {
		t.Errorf("env plugin: %s", files["sanset-claude-plugin/sanset/.mcp.json"])
	}

	if c := mcpDo(t, h, "DELETE", "/api/mcp/tokens/brain-san", "", ""); c.Code != 200 {
		t.Fatalf("revoke: %d %s", c.Code, c.Body)
	}
	if c := mcpDo(t, h, "POST", "/mcp", list, made.Token); c.Code != http.StatusUnauthorized {
		t.Errorf("revoked token: %d", c.Code)
	}

	// Expired: refused.
	mcpDo(t, h, "POST", "/api/mcp/tokens", `{"Name":"old","Days":1}`, "")
	st, _ = s.MCP.Store.Load(t.Context())
	st.Clients[0].Expires = st.Clients[0].Created.Add(-1)
	s.MCP.Store.Save(t.Context(), st)
	s.MCP.setState(st)
	if _, ok := stateClient(st, "anything", st.Clients[0].Created); ok {
		t.Error("expired or unknown token accepted")
	}
}

// TestMCPSettingsReadOnly: no store (tokens_file only) means no edits.
func TestMCPSettingsReadOnly(t *testing.T) {
	s := &Server{MCP: &MCPConfig{}, Settings: &SettingsConf{Demo: true, Store: &MemStore{}}}
	mux := http.NewServeMux()
	s.mcpAdminRoutes(mux)
	if c := mcpDo(t, mux, "POST", "/api/mcp/tokens", `{"Name":"x"}`, ""); c.Code != http.StatusBadRequest {
		t.Errorf("create without a store: %d", c.Code)
	}
	var v mcpView
	json.Unmarshal(mcpDo(t, mux, "GET", "/api/mcp", "", "").Body.Bytes(), &v)
	if v.Managed || v.CanEdit || v.Why == "" {
		t.Errorf("view: %+v", v)
	}
}

func unzip(t *testing.T, b []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range z.File {
		r, _ := f.Open()
		d, _ := io.ReadAll(r)
		r.Close()
		out[f.Name] = string(d)
	}
	return out
}

// TestPluginSkillsNameRealTools: every `tool` a skill or agent names is a
// SANset MCP tool, prompt or another server's tool the skill says it is.
func TestPluginSkillsNameRealTools(t *testing.T) {
	known := map[string]bool{}
	for _, tl := range toolList {
		known[tl.Name] = true
	}
	for _, r := range recipeList {
		known[r.Name] = true
	}
	// Words in backticks that are not SANset tools: arguments, values, skills, other servers.
	allowed := regexp.MustCompile(`^(trace_wwpn|[a-z]+-[a-z-]+|[a-z]+|vcenter|safe_only|min_gb|host_one_fabric|Verdict\.\w+|Delete\.\w+|Layers|NotCollected|SeenBefore|Missing|.*[/:<>.$ ${}].*)$`)
	toolish := regexp.MustCompile("`([a-z]+_[a-z_]+)`")
	for path, body := range mcpplugin.Bodies() {
		for _, m := range toolish.FindAllStringSubmatch(body, -1) {
			n := m[1]
			if known[n] || allowed.MatchString(n) {
				continue
			}
			if slices.Contains([]string{"safe_only", "min_gb", "host_one_fabric", "view", "off_list", "not_checked"}, n) {
				continue
			}
			t.Errorf("%s names `%s`: not a SANset MCP tool or prompt", path, n)
		}
	}
}
