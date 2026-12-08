package brain

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestSampleBundle(t *testing.T) {
	b, err := ReadArchive(bytes.NewReader(Archive(SampleFiles(), "storage-brain-san-main-abc")), "")
	if err != nil {
		t.Fatal(err)
	}
	if b.Plugin != "paas-brain-san" || b.Name != "paas-brain-san" {
		t.Fatalf("plugin %q name %q", b.Plugin, b.Name)
	}
	if n := b.Count("skill"); n != 5 {
		t.Errorf("skills %d", n)
	}
	if n := b.Count("agent"); n != 2 {
		t.Errorf("agents %d", n)
	}
	if f := b.Skill("morning-check"); f == nil || !f.Off {
		t.Errorf("morning-check should be marked person-only: %+v", f)
	}
	if b.Count("skill-file") != 1 || b.Count("knowledge") < 6 || b.Count("rules") != 2 {
		t.Errorf("files: skill-file %d knowledge %d rules %d", b.Count("skill-file"), b.Count("knowledge"), b.Count("rules"))
	}
	why := map[string]string{}
	for _, s := range b.Servers {
		why[s.Name] = s.Unusable
	}
	if why["powermax"] != "" || why["mds"] != "" || why["docs-search"] != "" {
		t.Errorf("usable servers marked unusable: %v", why)
	}
	if !strings.Contains(why["docs-local"], "runs a program") || !strings.Contains(why["ontap"], "placeholder") {
		t.Errorf("unusable reasons: %v", why)
	}
	if len(b.Hooks) != 5 || b.Layout.MCPJSON != "paas-brain-san/.mcp.json" || len(b.Pending) != 1 {
		t.Errorf("hooks %d layout %+v pending %v", len(b.Hooks), b.Layout, b.Pending)
	}
}

// The site's repository may not look like the seed: no plugin.json, skills
// under another folder, .mcp.json at the root.
func TestOtherLayouts(t *testing.T) {
	files := map[string][]byte{
		".mcp.json":                     []byte(`{"mcpServers":{"powermax":{"type":"http","url":"https://pmax.corp/mcp","headers":{"Authorization":"Bearer x"}},"mds":{"url":"http://mds/mcp","headers":{"Authorization":"Bearer ${MDS_TOKEN}"}}}}`),
		"claude/skills/zoning/SKILL.md": []byte("---\nname: zoning-audit\ndescription: Audit zoning\n---\nsteps"),
		"claude/skills/zoning/ref/a.md": []byte("# ref"),
		"claude/agents/pm.md":           []byte("---\nname: pm\ndescription: PowerMax\n---\nbody"),
		"claude/agents/README.md":       []byte("# agents"),
		"memory/learned/2026-12-01.md":  []byte("# learned\nFA 1D:4 busy"),
		"memory/CLAUDE.md":              []byte("# rules"),
		"hooks/hooks.json":              []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"learn.py"}]}]}}`),
		"tools/huge.whl":                []byte("binary"),
	}
	b, err := FromFiles(files, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if b.Skill("zoning-audit") == nil || b.Count("agent") != 1 || b.Count("skill-file") != 1 {
		t.Errorf("skills %d agents %d", b.Count("skill"), b.Count("agent"))
	}
	if b.Count("knowledge") != 2 || b.Count("rules") != 1 {
		t.Errorf("knowledge %d rules %d", b.Count("knowledge"), b.Count("rules"))
	}
	if len(b.Hooks) != 1 || b.Layout.MCPJSON != ".mcp.json" || b.Layout.PluginJSON != "" || len(b.Layout.Notes) == 0 {
		t.Errorf("layout %+v hooks %v", b.Layout, b.Hooks)
	}
	if b.Servers[0].Name != "mds" || !strings.Contains(b.Servers[0].Unusable, "VARIABLE") || b.Servers[1].Unusable != "" {
		t.Errorf("servers %+v", b.Servers)
	}
	// docs limited to one folder
	b, _ = FromFiles(files, "", 0, "memory/learned")
	if b.Count("knowledge") != 1 || b.Count("rules") != 0 {
		t.Errorf("docs filter: knowledge %d rules %d", b.Count("knowledge"), b.Count("rules"))
	}
	if _, err := FromFiles(files, "nope", 0); err == nil {
		t.Error("a missing plugin folder must fail")
	}
}

func TestArchiveRefusesEscapes(t *testing.T) {
	files := SampleFiles()
	files["../../etc/x.md"] = []byte("x")
	b, err := ReadArchive(bytes.NewReader(Archive(files, "top")), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range b.Files {
		if strings.Contains(f.Path, "..") {
			t.Fatalf("kept %s", f.Path)
		}
	}
}

func TestGuard(t *testing.T) {
	ro := true
	for name, want := range map[string]bool{
		"list_arrays": true, "get_snapshot_restores": true, "show_flogi": true, "zone_check": true,
		"delete_volume": false, "set_host_flags": false, "run_command": false, "get_and_delete": false, "createSnapshot": false,
	} {
		if got := WhyNotReadOnly(name, ToolAnnotations{ReadOnlyHint: &ro}) == ""; got != want {
			t.Errorf("%s: reads=%v want %v", name, got, want)
		}
	}
	if WhyNotReadOnly("volumes", ToolAnnotations{}) == "" {
		t.Error("no hint and no read verb must be hidden")
	}
	if WhyNotReadOnly("get_volumes", ToolAnnotations{}) != "" {
		t.Error("read verb without hints is fine")
	}
	for _, a := range []map[string]any{{"method": "POST"}, {"sql": "select 1; delete from x"}, {"command": "show int; conf t"}, {"opts": map[string]any{"cmd": "reload"}},
		{"requests": []any{map[string]any{"path": "/x"}, map[string]any{"method": "DELETE"}}}, {"batch": []any{[]any{map[string]any{"command": "reload"}}}}} {
		if WhyRefuseCall(a) == "" {
			t.Errorf("call %v must be refused", a)
		}
	}
	if WhyRefuseCall(map[string]any{"command": "show interface fc1/1 counters", "method": "GET"}) != "" {
		t.Error("a show is fine")
	}
	if !Denied("get_perf_raw", []string{"get_perf_*"}) || Denied("get_x", []string{"get_perf_*"}) {
		t.Error("deny globs")
	}
}

func TestMCPClient(t *testing.T) {
	f := NewFakeMCP("powermax", "tok-0123456789")
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := NewMCPClient(Server{Name: "powermax", URL: srv.URL + "/mcp", Headers: map[string]string{"Authorization": "Bearer tok-0123456789"}},
		config.Brain{}.Server("powermax"), 3, srv.Client(), "test")
	ctx := context.Background()
	tools, err := c.Tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hidden := map[string]bool{}
	for _, tl := range tools {
		hidden[tl.Name] = tl.Hidden != ""
	}
	if hidden["list_arrays"] || !hidden["delete_volume"] || !hidden["set_host_flags"] {
		t.Fatalf("hidden: %v", hidden)
	}
	text, isErr, err := c.Call(ctx, "get_storage_group", map[string]any{"storage_group": "SG_OCP_PROD02"})
	if err != nil || isErr || !strings.Contains(text, `"response_time_ms":6.8`) {
		t.Fatalf("call: %q %v %v", text, isErr, err)
	}
	if _, _, err := c.Call(ctx, "delete_volume", map[string]any{"volume_id": "001"}); err == nil {
		t.Fatal("delete_volume must be refused")
	}
	if f.CallCount("delete_volume") != 0 || f.CallCount("set_host_flags") != 0 {
		t.Fatal("a write tool reached the server")
	}
	// The server forgot the session (restart): the client opens a new one.
	f.mu.Lock()
	f.sessions = map[string]bool{}
	f.mu.Unlock()
	if _, _, err := c.Call(ctx, "list_arrays", nil); err != nil {
		t.Fatalf("after session loss: %v", err)
	}
	// Budget: 30 a minute for SANset, 3 replicas -> 10 here. Used so far: list, call, call(session) = 3.
	n := 0
	for i := 0; i < 20; i++ {
		if _, _, err := c.Call(ctx, "list_arrays", nil); err != nil {
			if !strings.Contains(err.Error(), "budget") {
				t.Fatalf("unexpected: %v", err)
			}
			break
		}
		n++
	}
	if got := f.CallCount("list_arrays"); got > 10 {
		t.Fatalf("budget let %d calls through", got)
	}
	// Busy: one 429 pauses the server; nothing more is sent.
	c2 := NewMCPClient(Server{Name: "powermax", URL: srv.URL, Headers: map[string]string{"Authorization": "Bearer tok-0123456789"}}, config.Brain{}.Server("powermax"), 1, srv.Client(), "test")
	f.Busy.Store(true)
	before := f.Requests.Load()
	if _, _, err := c2.Call(ctx, "list_arrays", nil); err == nil {
		t.Fatal("busy server must fail")
	}
	if _, _, err := c2.Call(ctx, "list_arrays", nil); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("second call should be refused locally: %v", err)
	}
	if got := f.Requests.Load() - before; got != 1 {
		t.Fatalf("%d requests reached a busy server, want 1", got)
	}
	f.Busy.Store(false)
	// Wrong token.
	c3 := NewMCPClient(Server{Name: "powermax", URL: srv.URL}, config.Brain{}.Server("powermax"), 1, srv.Client(), "test")
	if _, err := c3.Tools(ctx); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("no token: %v", err)
	}
}

func TestSyncer(t *testing.T) {
	g := &FakeGitLab{Project: "storage/brain-san", Ref: "main", Token: "glpat-sample"}
	g.SetRepo("c1", SampleFiles())
	srv := httptest.NewServer(g)
	defer srv.Close()
	dir := t.TempDir()
	cfg := config.Brain{GitLabURL: srv.URL, Project: "storage/brain-san"}
	s := NewSyncer(filepath.Join(dir, "brain.json"), cfg)
	s.HTTP = srv.Client()
	tok := "glpat-sample"
	s.ReadToken = func(string) (string, error) { return tok, nil }
	ctx := context.Background()
	if err := s.Once(ctx); err != nil {
		t.Fatal(err)
	}
	st := s.State()
	if st.Bundle == nil || st.Bundle.Commit != "c1" || st.Status.Error != "" || g.Archives.Load() != 1 {
		t.Fatalf("first sync: %+v archives %d", st.Status, g.Archives.Load())
	}
	// No new commit: one call, no archive.
	s.Once(ctx)
	if g.Heads.Load() != 2 || g.Archives.Load() != 1 {
		t.Fatalf("heads %d archives %d", g.Heads.Load(), g.Archives.Load())
	}
	// Bad token: the error shows, the last brain stays.
	tok = "wrong"
	if err := s.Once(ctx); err == nil {
		t.Fatal("bad token must fail")
	}
	st = s.State()
	if st.Bundle == nil || !strings.Contains(st.Status.Error, "token") {
		t.Fatalf("after bad token: %+v", st.Status)
	}
	tok = "glpat-sample"
	// Sync now within a minute is refused.
	if err := s.Kick(false); err == nil {
		t.Fatal("kick within a minute must be refused")
	}
	// The served state needs the access key.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/brain.json", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no key: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/brain.json", nil)
	req.Header.Set("Authorization", "Bearer "+AccessKey(tok))
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("with key: %d", rec.Code)
	}
	// An api replica follows it.
	cs := httptest.NewServer(s)
	defer cs.Close()
	r := NewRuntime(cfg, "test")
	r.fetch(ctx, cs.Client(), cs.URL, AccessKey(tok))
	if r.Bundle() == nil || r.Bundle().Commit != "c1" {
		t.Fatal("runtime did not load the brain")
	}
	etag := r.etag
	r.fetch(ctx, cs.Client(), cs.URL, AccessKey(tok))
	if r.etag != etag {
		t.Fatal("etag changed without a change")
	}
	// A restart keeps the last brain from disk.
	if raw, _ := os.ReadFile(filepath.Join(dir, "brain.json")); bytes.Contains(raw, []byte("sample-powermax-token")) || bytes.Contains(raw, []byte("Bearer")) {
		t.Fatal("MCP tokens written to disk")
	}
	s2 := NewSyncer(filepath.Join(dir, "brain.json"), cfg)
	if s2.State().Bundle == nil {
		t.Fatal("restart lost the brain")
	}
	// The first check after a restart reads the archive again for the tokens.
	s2.HTTP, s2.ReadToken = srv.Client(), s.ReadToken
	before := g.Archives.Load()
	if err := s2.Once(ctx); err != nil || g.Archives.Load() != before+1 {
		t.Fatalf("restart: archive not read again (%v)", err)
	}
	if h := s2.State().Bundle.Servers; !strings.Contains(fmt.Sprint(h), "Bearer") {
		t.Fatal("tokens not back in memory after the restart")
	}
	// Another repository in Settings drops the old brain at once.
	s2.SetConfig(config.Brain{GitLabURL: srv.URL, Project: "storage/brain-nas"})
	if s2.State().Bundle != nil {
		t.Fatal("old brain kept after a repository change")
	}
}

func TestRuntimeDemo(t *testing.T) {
	r := NewRuntime(config.Brain{Demo: true}, "test")
	if !r.Ready() {
		t.Fatal("demo brain not ready")
	}
	p := r.Prompt()
	for _, want := range []string{"trace-path", "fabric-investigator", "R4 LUN removal", "powermax", "mds", "docs-search"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(p, "morning-check:") || strings.Contains(p, "sample-powermax-token") {
		t.Error("prompt has a person-only skill or a token")
	}
	use := map[string]string{}
	for _, v := range r.Servers() {
		use[v.Name] = v.Why
	}
	if use["powermax"] != "" || use["sanset"] == "" || use["docs-local"] == "" || use["ontap"] == "" {
		t.Fatalf("servers: %v", use)
	}
	hits := r.Search("slow drain fabric B", []string{"knowledge"}, 5)
	if len(hits) == 0 || !strings.Contains(hits[0].Path, "incidents/2026-11-20") {
		t.Fatalf("search: %+v", hits)
	}
	c, err := r.Client("mds")
	if err != nil {
		t.Fatal(err)
	}
	text, _, err := c.Call(context.Background(), "show_interface_for", map[string]any{"switch": "mds-b-03", "interface": "fc1/17"})
	if err != nil || !strings.Contains(text, "txwait_pct") {
		t.Fatalf("demo call: %q %v", text, err)
	}
	if _, err := r.Client("sanset"); err == nil {
		t.Fatal("SANset must not call itself")
	}
	r.Apply(config.Brain{Demo: true, Servers: []config.BrainServer{{Name: "mds", Disabled: true}}})
	if _, err := r.Client("mds"); err == nil {
		t.Fatal("a server switched off in Settings is still used")
	}
	_ = time.Now
}

// A hanging brain server: callers that give up do not leave their cancel
// cached as the server's answer, and concurrent callers share one list.
func TestMCPToolsSharedAndDetached(t *testing.T) {
	f := NewFakeMCP("powermax", "tok-0123456789")
	release := make(chan struct{})
	var lists atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"tools/list"`) {
			lists.Add(1)
			<-release
		}
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	c := NewMCPClient(Server{Name: "powermax", URL: srv.URL, Headers: map[string]string{"Authorization": "Bearer tok-0123456789"}},
		config.Brain{}.Server("powermax"), 1, srv.Client(), "test")
	// Five pages ask at once and leave after 50 ms.
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			if _, err := c.Tools(ctx); err == nil {
				t.Error("a hanging list must not answer")
			}
		}()
	}
	wg.Wait()
	close(release)
	// The list kept loading: the next ask gets it, not a cached cancel.
	tools, err := c.Tools(context.Background())
	if err != nil || len(tools) == 0 {
		t.Fatalf("after the callers left: %v %d", err, len(tools))
	}
	if n := lists.Load(); n != 1 {
		t.Fatalf("%d tools/list calls reached the server, want 1", n)
	}
}

func TestSafeURL(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "https://u:p@mcp.corp.local:8001/mcp?team=san&token=x": "https://mcp.corp.local:8001/mcp?…",
		"http://pm.corp.local/mcp": "http://pm.corp.local/mcp",
	} {
		if got := SafeURL(in); got != want {
			t.Errorf("SafeURL(%q) = %q, want %q", in, got, want)
		}
	}
	// Settings and /api/brain show the server's address without the token in it.
	r := NewRuntime(config.Brain{GitLabURL: "https://gitlab.corp.local", Project: "storage/brain-san"}, "test")
	r.Set(&State{Bundle: &Bundle{Servers: []Server{{Name: "pm", Type: "http", URL: "https://pm.corp.local/mcp?api_key=SECRET123"}}}})
	for _, v := range r.Servers() {
		if strings.Contains(v.URL, "SECRET123") {
			t.Fatalf("token in the address shown: %s", v.URL)
		}
	}
	// A failed call's error (shown to the model and on Settings) carries no token either.
	c := NewMCPClient(Server{Name: "pm", URL: "http://user:SECRET123@127.0.0.1:1/mcp?api_key=SECRET123"}, config.Brain{}.Server("pm"), 1, &http.Client{Timeout: time.Second}, "test")
	if _, err := c.Tools(context.Background()); err == nil || strings.Contains(err.Error(), "SECRET123") {
		t.Fatalf("error: %v", err)
	}
}

// A GitLab project that needs no token gave no access key, so /brain.json
// (with the MCP servers' tokens) was open to anyone reaching the collector.
// The session key both pods have now makes the key.
func TestBrainJSONNeedsKeyWithoutGitLabToken(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "session-key")
	os.WriteFile(shared, []byte("0123456789abcdef0123456789abcdef!!\n"), 0o600)
	s := NewSyncer(filepath.Join(dir, "brain.json"), config.Brain{GitLabURL: "http://gitlab.invalid", Project: "storage/brain-san"})
	s.ReadToken = func(string) (string, error) { return "", nil }
	s.SharedKeyFile = shared
	serve := func(key string) int {
		req := httptest.NewRequest("GET", "/brain.json", nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := serve(""); c != http.StatusForbidden {
		t.Fatalf("no key: %d, want 403", c)
	}
	if c := serve(AccessKey("x")); c != http.StatusForbidden {
		t.Fatalf("wrong key: %d", c)
	}
	k := Key("", shared)
	if k == "" || serve(k) != 200 {
		t.Fatalf("with the shared key: %q", k)
	}
	if Key("glpat-1", shared) != AccessKey("glpat-1") {
		t.Fatal("a GitLab token keeps its key (mixed versions during an upgrade)")
	}
	s.SharedKeyFile = ""
	if c := serve(""); c != 200 {
		t.Fatalf("dev, no secret at all: %d", c)
	}
}
