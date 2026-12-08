package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigCheck(t *testing.T) {
	dir := t.TempDir()
	ov := filepath.Join(dir, "settings.yaml")
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte("api: {settings: {file: "+ov+"}}\nsources:\n"+
		"  - {name: a, type: aria, url: https://a, username: ro, password_env: X}\n"+
		"  - {name: m, type: mds, url: https://m, username: ro, password_env: X, mds: {fabric: A}}\n"), 0o644)
	other := filepath.Join(dir, "other.yaml")
	os.WriteFile(other, []byte("thresholds: {slow_ms: 9}\n"), 0o644)
	for _, c := range []struct {
		name    string
		overlay string // written to the overlay named in config ("" = none)
		args    []string
		code    int
		out     string
	}{
		{"no overlay", "", []string{"check", "-config", cfg}, 0, "sources: 2 (0 paused), aria 1, mds 1"},
		{"overlay sections", "sources: [{name: b, type: aria, url: https://b, username: ro, password_env: X, disabled: true}]\nowners: [{match: '^SG_(.*)'}]\n",
			[]string{"check", "-config", cfg}, 0, "sections sources, owners"},
		{"unknown overlay key fails, no fallback", "bogus: 1\n", []string{"check", "-config", cfg}, 1, "INVALID"},
		{"overlay that does not validate", "thresholds: {port_warn: 95}\n", []string{"check", "-config", cfg}, 1, "port"},
		{"-settings overrides", "bogus: 1\n", []string{"check", "-config", cfg, "-settings", other}, 0, "sections thresholds"},
		{"-settings missing", "", []string{"check", "-config", cfg, "-settings", filepath.Join(dir, "nope.yaml")}, 1, "INVALID"},
		{"missing config", "", []string{"check", "-config", filepath.Join(dir, "nope.yaml")}, 1, "INVALID"},
		{"no subcommand", "", nil, 2, "usage"},
		{"unknown subcommand", "", []string{"lint"}, 2, "usage"},
		{"bad flag", "", []string{"check", "-nope"}, 2, ""},
		{"extra argument", "", []string{"check", "-config", cfg, "x"}, 2, "unexpected"},
	} {
		os.Remove(ov)
		if c.overlay != "" {
			os.WriteFile(ov, []byte(c.overlay), 0o644)
		}
		var out, errOut bytes.Buffer
		code := runConfig(c.args, &out, &errOut)
		if code != c.code || !strings.Contains(out.String()+errOut.String(), c.out) {
			t.Errorf("%s: exit %d (want %d)\nout: %s\nerr: %s", c.name, code, c.code, out.String(), errOut.String())
		}
	}
}

// The committed example passes the check (the chart's config is built from it).
func TestConfigCheckExample(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := runConfig([]string{"check", "-config", "../../deploy/config.example.yaml", "-settings",
		"../../internal/config/testdata/overlays/2026-12-topology-schema-11.yaml"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	t.Log(out.String())
}
