package api

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

// Renaming a source on the screen keeps what only config.yaml sets (MDS
// commands, TLS server name, budget retries): before, the renamed source
// was rebuilt from the screen's fields alone and lost them.
func TestSettingsRenameKeepsHiddenFields(t *testing.T) {
	s, ovPath := settingsServer(t, "everyone")
	dir := strings.TrimSuffix(ovPath, "settings.yaml")
	os.WriteFile(dir+"config.yaml", []byte(strings.Replace(settingsBase,
		"mds: {fabric: A}}", "tls_server_name: mds-a-01.corp.local, budget: {retries: 4}, mds: {fabric: A, counter_commands: [show interface]}}", 1)), 0o644)
	h := s.Handler()
	var cur settingsResp
	if code := get(t, h, "/api/settings", &cur); code != 200 {
		t.Fatalf("get: %d", code)
	}
	for i := range cur.Sources {
		if cur.Sources[i].Was != cur.Sources[i].Name {
			t.Fatalf("was not set: %+v", cur.Sources[i])
		}
		if cur.Sources[i].Name == "mds-a-01" {
			cur.Sources[i].Name = "mds-a01"
		}
	}
	// A new source that takes a removed name starts clean.
	cur.Sources = append(cur.Sources[:1], cur.Sources[2:]...) // drop unis01
	cur.Sources = append(cur.Sources, SourceSetting{Name: "unis01", Type: "unisphere", URL: "https://unis2.local", Username: "ro", PasswordFile: "/etc/sanset/secrets/u2"})
	b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": cur.Sources})
	rec, got := put(t, h, "PUT", "/api/settings/sources", string(b))
	if rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if w := got.History[0].What; !strings.Contains(w, "renamed mds-a-01 to mds-a01") || strings.Contains(w, "added mds") || strings.Contains(w, "removed mds") {
		t.Fatalf("history: %q", w)
	}
	ov, _ := os.ReadFile(ovPath)
	for _, want := range []string{"name: mds-a01", "show interface", "mds-a-01.corp.local", "retries: 4"} {
		if !strings.Contains(string(ov), want) {
			t.Fatalf("overlay lost %q:\n%s", want, ov)
		}
	}
	if strings.Contains(string(ov), "/etc/sanset/secrets/u\n") {
		t.Fatalf("new unis01 took the old one's fields:\n%s", ov)
	}
}

// The AI gateway saved on Settings applies without a restart: ApplyLive
// builds the assistant again when api.ai changed, and only then.
func TestApplyAILive(t *testing.T) {
	var built []config.AI
	s := &Server{NewAI: func(a config.AI) (*Assistant, error) {
		built = append(built, a)
		if a.Model == "broken" {
			return nil, errors.New("api.ai.key_file: no such file")
		}
		return NewAssistant(&fakeModel{}), nil
	}}
	apply := func(a config.AI) {
		c := &config.Config{}
		c.API.Thresholds = config.DefaultThresholds
		c.API.AI = a
		s.ApplyLive(c)
	}
	t.Cleanup(func() { SetThresholds(config.DefaultThresholds) })
	apply(config.AI{})
	if s.assistant() != nil || len(built) != 0 {
		t.Fatalf("no gateway: %v %v", s.assistant(), built)
	}
	gw := config.AI{BaseURL: "https://gw.corp.local", Model: "m1"}
	apply(gw)
	first := s.assistant()
	if first == nil || len(built) != 1 {
		t.Fatalf("gateway set: %v %v", first, built)
	}
	apply(gw) // the same config again (any other section saved): kept
	if s.assistant() != first || len(built) != 1 {
		t.Fatal("rebuilt without a change")
	}
	gw.Model = "m2"
	apply(gw)
	if s.assistant() == first || len(built) != 2 {
		t.Fatal("model change not applied")
	}
	gw.Model = "broken"
	apply(gw)
	if s.assistant() != nil {
		t.Fatal("a gateway that cannot be built must fall back to SANset's own answers")
	}
	apply(config.AI{})
	if s.assistant() != nil {
		t.Fatal("gateway off not applied")
	}
}

// The AI key file (a Secret) is rotated with api.ai unchanged: the
// assistant is built again with the new key (it reads the file once).
func TestApplyAIKeyRotation(t *testing.T) {
	builds := 0
	s := &Server{NewAI: func(a config.AI) (*Assistant, error) {
		builds++
		return NewAssistant(&fakeModel{}), nil
	}}
	t.Cleanup(func() { SetThresholds(config.DefaultThresholds) })
	key := filepath.Join(t.TempDir(), "ai-key")
	os.WriteFile(key, []byte("k1"), 0o600)
	c := &config.Config{}
	c.API.Thresholds = config.DefaultThresholds
	c.API.AI = config.AI{BaseURL: "https://gw.corp.local", KeyFile: key}
	s.ApplyLive(c)
	s.ApplyLive(c)
	if builds != 1 {
		t.Fatalf("built %d times with nothing changed", builds)
	}
	os.WriteFile(key, []byte("k2"), 0o600)
	s.ApplyLive(c)
	if builds != 2 {
		t.Fatalf("rotated key file: built %d times, want 2", builds)
	}
}
