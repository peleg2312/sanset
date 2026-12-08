package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

const settingsBase = `
api:
  listen: ":0"
  topology_path: /x
  settings: {editors: everyone, secrets_dir: /etc/sanset/secrets}
  owners:
    - {match: '^SG_([A-Z]+)_'}
sources:
  - {name: aria-01, type: aria, url: https://aria.local, username: ro, password_file: /etc/sanset/secrets/aria}
  - {name: unis01, type: unisphere, url: https://unis.local, username: ro, password_file: /etc/sanset/secrets/u}
  - {name: mds-a-01, type: mds, url: https://mds.local, username: ro, password_env: MDS_PW, mds: {fabric: A}}
`

func settingsServer(t *testing.T, editors string) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfgPath, []byte(strings.Replace(settingsBase, "editors: everyone", "editors: "+editors, 1)), 0o644)
	s := &Server{}
	ovPath := filepath.Join(dir, "settings.yaml")
	s.Settings = &SettingsConf{Store: &FileStore{Path: ovPath}, Editors: editors, Apply: s.ApplyConfig,
		Base: func() (*config.Config, error) {
			st, err := config.LoadState(cfgPath)
			if err != nil {
				return nil, err
			}
			return st.Base, nil
		}}
	t.Cleanup(func() { SetThresholds(config.DefaultThresholds) })
	return s, ovPath
}

func put(t *testing.T, h http.Handler, method, path, body string) (*httptest.ResponseRecorder, settingsResp) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	var out settingsResp
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestSettingsFlow(t *testing.T) {
	s, ovPath := settingsServer(t, "everyone")
	h := s.Handler()
	var cur settingsResp
	if code := get(t, h, "/api/settings", &cur); code != 200 || !cur.CanEdit || len(cur.Sources) != 3 || cur.Thresholds.SlowMs != 5 {
		t.Fatalf("get: %d %+v", code, cur)
	}

	// Saving the sources unchanged is not a change.
	b0, _ := json.Marshal(map[string]any{"version": cur.Version, "value": cur.Sources})
	if rec, got := put(t, h, "PUT", "/api/settings/sources", string(b0)); rec.Code != 200 || len(got.History) != 0 || len(got.Changed) != 0 {
		t.Fatalf("no-op save: %d %s", rec.Code, rec.Body)
	}

	// Thresholds: saved, applied in-process, recorded in history.
	th := cur.Thresholds
	th.SlowMs = 8
	b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": th})
	rec, got := put(t, h, "PUT", "/api/settings/thresholds", string(b))
	if rec.Code != 200 || got.Thresholds.SlowMs != 8 || lim().SlowMs != 8 || len(got.History) != 1 || !strings.Contains(got.History[0].What, "slow_ms 5→8") {
		t.Fatalf("put thresholds: %d %s", rec.Code, rec.Body)
	}
	// The old version is stale now.
	if rec, _ := put(t, h, "PUT", "/api/settings/thresholds", string(b)); rec.Code != http.StatusConflict {
		t.Fatalf("stale version: %d", rec.Code)
	}

	// Sources: pause one; fields the screen does not show are kept.
	srcs := got.Sources
	srcs[2].Disabled = true
	b, _ = json.Marshal(map[string]any{"version": got.Version, "value": srcs})
	rec, got = put(t, h, "PUT", "/api/settings/sources", string(b))
	if rec.Code != 200 || !got.Sources[2].Disabled || !strings.Contains(got.History[0].What, "paused mds-a-01") {
		t.Fatalf("pause: %d %s", rec.Code, rec.Body)
	}
	if len(s.sourceList()) != 2 {
		t.Fatalf("paused source still listed: %+v", s.sourceList())
	}
	ov, _ := os.ReadFile(ovPath)
	if !strings.Contains(string(ov), "disabled: true") || strings.Contains(string(ov), "stat_keys") {
		t.Fatalf("overlay:\n%s", ov)
	}

	// A source secret outside the secrets folder is refused.
	srcs = got.Sources
	srcs[0].PasswordFile = "/etc/passwd"
	b, _ = json.Marshal(map[string]any{"version": got.Version, "value": srcs})
	if rec, _ := put(t, h, "PUT", "/api/settings/sources", string(b)); rec.Code != 400 || !strings.Contains(rec.Body.String(), "under /etc/sanset/secrets") {
		t.Fatalf("secret outside dir: %d %s", rec.Code, rec.Body)
	}
	// An invalid config is refused with the reason.
	srcs[0].PasswordFile = "/etc/sanset/secrets/aria"
	srcs[0].URL = "http://aria.local"
	b, _ = json.Marshal(map[string]any{"version": got.Version, "value": srcs})
	if rec, _ := put(t, h, "PUT", "/api/settings/sources", string(b)); rec.Code != 400 || !strings.Contains(rec.Body.String(), "https://") {
		t.Fatalf("bad url: %d %s", rec.Code, rec.Body)
	}

	// Reset thresholds to config.yaml.
	rec, got = put(t, h, "DELETE", "/api/settings/thresholds?version="+got.Version, "")
	if rec.Code != 200 || got.Thresholds.SlowMs != 5 || lim().SlowMs != 5 || strings.Join(got.Changed, ",") != "sources" {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	// config.Load sees the overlay too (what the collector and other pods read).
}

func TestSettingsEditors(t *testing.T) {
	for _, ed := range []string{"admins", "nobody"} {
		s, _ := settingsServer(t, ed)
		h := s.Handler()
		var cur settingsResp
		get(t, h, "/api/settings", &cur)
		if cur.CanEdit || cur.Why == "" {
			t.Fatalf("%s: can edit without sign-in: %+v", ed, cur)
		}
		b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": cur.Thresholds})
		if rec, _ := put(t, h, "PUT", "/api/settings/thresholds", string(b)); rec.Code != http.StatusForbidden {
			t.Fatalf("%s: put allowed: %d", ed, rec.Code)
		}
	}
}

func TestKuparashitSourceSetting(t *testing.T) {
	tests := []struct {
		name string
		in   SourceSetting
		ok   func(config.Source) bool
	}{
		{"token file and paths", SourceSetting{Name: "kup", Type: config.TypeKuparashit, URL: "https://kup/ ", TokenFile: " /s/kup ", ESXPath: "/api/esx", Username: "ignored"},
			func(s config.Source) bool {
				return s.TokenFile == "/s/kup" && s.Kup.ESXPath == "/api/esx" && s.Username == "" && s.URL == "https://kup"
			}},
		{"token env and header", SourceSetting{Name: "kup", Type: config.TypeKuparashit, URL: "https://kup", TokenEnv: "KUP", TokenHeader: "X-Auth-Token"},
			func(s config.Source) bool { return s.TokenEnv == "KUP" && s.Kup.TokenHeader == "X-Auth-Token" }},
		{"token dropped on other types", SourceSetting{Name: "a", Type: config.TypeAria, URL: "https://a", TokenFile: "/x", Username: "u", PasswordEnv: "P"},
			func(s config.Source) bool { return s.TokenFile == "" && s.Username == "u" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, err := fromSetting(tc.in, nil)
			if err != nil || !tc.ok(s) {
				t.Fatalf("%+v %v", s, err)
			}
			back := toSetting(s)
			if back.TokenFile != s.TokenFile || back.TokenEnv != s.TokenEnv || back.ESXPath != s.Kup.ESXPath {
				t.Errorf("round trip %+v", back)
			}
		})
	}
}
