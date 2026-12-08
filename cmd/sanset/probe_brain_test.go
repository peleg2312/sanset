package main

import (
	"bytes"
	"context"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/brain"
)

// sanset probe brain against a fake GitLab (TLS, the CA from ca_file) and
// fake MCP servers: the layout, the servers and the hidden write tools,
// no token in the output, no write tool called.
func TestProbeBrain(t *testing.T) {
	tokens := map[string]string{"powermax": "pmax-token-0123456789", "mds": "mds-token-0123456789ab", "docs-search": "docs-token-0123456789a"}
	urls := map[string]string{}
	fakes := map[string]*brain.FakeMCP{}
	for name, tok := range tokens {
		f := brain.NewFakeMCP(name, tok)
		srv := httptest.NewServer(f)
		defer srv.Close()
		fakes[name], urls[name] = f, srv.URL+"/mcp"
	}
	files := brain.SampleFiles()
	files["paas-brain-san/.mcp.json"] = brain.SampleMCPJSON(urls, tokens)
	g := &brain.FakeGitLab{Project: "storage/brain-san", Ref: "main", Token: "glpat-probe-0123456789"}
	g.SetRepo("c0ffee", files)
	gs := httptest.NewTLSServer(g)
	defer gs.Close()

	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gs.Certificate().Raw}), 0o644)
	tok := filepath.Join(dir, "gitlab-token")
	os.WriteFile(tok, []byte("glpat-probe-0123456789\n"), 0o600)
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte("brain: {gitlab_url: \""+gs.URL+"\", project: storage/brain-san, ref: main, token_file: "+tok+", ca_file: "+ca+"}\n"), 0o644)

	var out bytes.Buffer
	if err := runProbe(context.Background(), []string{"brain", "-config", cfg}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	s := out.String()
	for _, want := range []string{"2 calls", "commit: c0ffee", "plugin folder: paas-brain-san", "plugin.json:   paas-brain-san/.claude-plugin/plugin.json",
		".mcp.json:     paas-brain-san/.mcp.json", "hooks.json:    paas-brain-san/hooks/hooks.json", "team.json:     paas-brain-san/team.json",
		"skill folders: paas-brain-san/skills", "agent folders: paas-brain-san/agents", "doc folders:   knowledge, rules", "skill 5",
		"hook SessionStart", "docs-local", "not used: runs a program", "ontap", "placeholder", "sanset ", "SANset itself",
		"offered: list_arrays, get_storage_group, get_port, get_array_health", "delete_volume (its name looks like a change", "set_host_flags (",
		"run_command (", "offered: search_docs, read_chunk"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	for _, leak := range []string{"glpat-probe", "pmax-token", "mds-token", "docs-token", "sample-sanset-token"} {
		if strings.Contains(s, leak) {
			t.Errorf("output shows a token (%s):\n%s", leak, s)
		}
	}
	if g.Heads.Load() != 1 || g.Archives.Load() != 1 {
		t.Errorf("GitLab calls: heads %d archives %d", g.Heads.Load(), g.Archives.Load())
	}
	for _, w := range [][2]string{{"powermax", "delete_volume"}, {"powermax", "set_host_flags"}, {"mds", "run_command"}} {
		if n := fakes[w[0]].CallCount(w[1]); n != 0 {
			t.Errorf("%s %s called %d times", w[0], w[1], n)
		}
	}

	if got := safeURL("https://u:p@mcp.corp.local:8001/mcp?team=san&token=x"); got != "https://mcp.corp.local:8001/mcp?…" {
		t.Errorf("safeURL: %s", got)
	}

	// GitLab only.
	out.Reset()
	before := fakes["powermax"].Requests.Load()
	if err := runProbe(context.Background(), []string{"brain", "-config", cfg, "-no-mcp"}, &out); err != nil {
		t.Fatal(err)
	}
	if fakes["powermax"].Requests.Load() != before || strings.Contains(out.String(), "offered:") {
		t.Errorf("-no-mcp asked an MCP server:\n%s", out.String())
	}

	// A wrong token: the probe fails and says why.
	os.WriteFile(tok, []byte("wrong\n"), 0o600)
	out.Reset()
	if err := runProbe(context.Background(), []string{"brain", "-config", cfg}, &out); err == nil || !strings.Contains(out.String(), "refused the token") {
		t.Errorf("wrong token: %v\n%s", err, out.String())
	}
	// No brain section.
	os.WriteFile(cfg, []byte("api: {}\n"), 0o644)
	if err := runProbe(context.Background(), []string{"brain", "-config", cfg}, &out); err == nil || !strings.Contains(err.Error(), "gitlab_url") {
		t.Errorf("no brain: %v", err)
	}
}
