package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadWithOverlay(t *testing.T) {
	dir := t.TempDir()
	ov := filepath.Join(dir, "settings.yaml")
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte(`
api: {settings: {file: `+ov+`}}
sources:
  - {name: a, type: aria, url: https://a, username: ro, password_env: X}
`), 0o644)
	c, err := Load(cfg)
	if err != nil || len(c.Sources) != 1 || c.API.Thresholds.SlowMs != 5 {
		t.Fatalf("no overlay: %v %+v", err, c)
	}
	os.WriteFile(ov, []byte("thresholds: {slow_ms: 7}\nsources:\n  - {name: b, type: aria, url: https://b, username: ro, password_env: X, disabled: true}\n"), 0o644)
	c, err = Load(cfg)
	if err != nil || c.Sources[0].Name != "b" || c.API.Thresholds.SlowMs != 7 || c.API.Thresholds.SlowRatio != 2 || len(Enabled(c.Sources)) != 0 {
		t.Fatalf("overlay: %v %+v", err, c)
	}
	// A broken overlay never stops a pod: it starts from config.yaml alone.
	os.WriteFile(ov, []byte("sources: [{name: b, type: nope, url: https://b, username: ro, password_env: X}]\n"), 0o644)
	if c, err = Load(cfg); err != nil || c.Sources[0].Name != "a" {
		t.Fatalf("bad overlay: %v %+v", err, c)
	}
	os.WriteFile(ov, []byte("bogus: 1\n"), 0o644)
	if c, err = Load(cfg); err != nil || c.Sources[0].Name != "a" {
		t.Fatalf("unknown key overlay: %v", err)
	}
}

func TestThresholdsValidate(t *testing.T) {
	th := DefaultThresholds
	th.PortWarn = 95
	if len(th.validate()) == 0 {
		t.Fatal("warn above bad accepted")
	}
}
