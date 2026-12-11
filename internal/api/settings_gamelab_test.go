package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/gamelab"
	"github.com/peleg2312/sanset/internal/sim"
)

// Settings > Game lab: lab systems added, changed and removed on the screen,
// with the same rules as config.yaml (lab-only account, password from the
// secrets folder, never a source's), and the read-only connection test.
func TestSettingsGameLab(t *testing.T) {
	s, _ := settingsServer(t, "everyone")
	h := s.Handler()
	var cur settingsResp
	if code := get(t, h, "/api/settings", &cur); code != 200 || len(cur.GameLab.Systems) != 0 || len(cur.GameLab.Kinds) != 8 || cur.GameLab.SecretsDir != "/etc/sanset/secrets" || len(cur.GameLab.Sources) != 3 {
		t.Fatalf("get: %d %+v", code, cur.GameLab)
	}
	save := func(v any) (*httptest.ResponseRecorder, settingsResp) {
		b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": v})
		rec, got := put(t, h, "PUT", "/api/settings/game_lab", string(b))
		if rec.Code == 200 {
			cur = got
		}
		return rec, got
	}
	if rec, _ := save(map[string]any{"enabled": true, "auto_undo_minutes": 60}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "add a lab system") {
		t.Fatalf("on with no systems: %d %s", rec.Code, rec.Body)
	}
	good := config.LabSystem{Name: "lab-ntap-01", Type: "ontap", URL: "https://lab-ntap.local", Username: "gamelab", PasswordFile: "/etc/sanset/secrets/lab-ntap-01"}
	for _, tc := range []struct {
		name string
		edit func(*config.LabSystem)
		want string
	}{
		{"file outside the secrets folder", func(l *config.LabSystem) { l.PasswordFile = "/tmp/pw" }, "must be under /etc/sanset/secrets"},
		{"a source's password", func(l *config.LabSystem) { l.PasswordFile = "/etc/sanset/secrets/aria" }, "uses the password of source aria-01"},
		{"a source's variable", func(l *config.LabSystem) { l.PasswordFile, l.PasswordEnv = "", "MDS_PW" }, "password_env MDS_PW"},
		{"a source's account", func(l *config.LabSystem) { l.URL, l.Username = "https://unis.local:8443", "ro" }, "is source unis01's account"},
		{"http", func(l *config.LabSystem) { l.URL = "http://lab-ntap.local" }, "url must be https"},
		{"no type", func(l *config.LabSystem) { l.Type = "powermax" }, "type must be"},
	} {
		l := good
		tc.edit(&l)
		if rec, _ := save(map[string]any{"enabled": true, "systems": []config.LabSystem{l}}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	rec, got := save(map[string]any{"enabled": true, "auto_undo_minutes": 30, "systems": []config.LabSystem{good}})
	if rec.Code != 200 || len(got.GameLab.Systems) != 1 || !got.GameLab.Enabled || got.GameLab.AutoUndoMinutes != 30 || !strings.Contains(got.History[0].What, "lab system lab-ntap-01 added") {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if lc := s.labCfg(); !lc.Enabled || len(lc.Systems) != 1 || lc.AutoUndo() != 30 {
		t.Fatalf("not applied: %+v", lc)
	}
	// Off, with no systems sent: the systems stay.
	if rec, got := save(map[string]any{"enabled": false, "auto_undo_minutes": 30}); rec.Code != 200 || len(got.GameLab.Systems) != 1 || got.GameLab.Enabled {
		t.Fatalf("off: %d %s", rec.Code, rec.Body)
	}
	// Removed.
	if rec, got := save(map[string]any{"enabled": false, "auto_undo_minutes": 30, "systems": []config.LabSystem{}}); rec.Code != 200 || len(got.GameLab.Systems) != 0 || !strings.Contains(got.History[0].What, "removed") {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}

	// The connection test, against the sansim lab gear, with a typed password.
	gear, err := sim.StartLabGear("", "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gear.Close()
	NewLabExecutor = gamelab.New
	t.Cleanup(func() { NewLabExecutor = nil })
	test := func(l config.LabSystem, pw string) (int, map[string]any) {
		var out map[string]any
		b, _ := json.Marshal(map[string]any{"system": l, "password": pw})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/settings/game_lab/test", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	for _, tc := range []struct {
		l    config.LabSystem
		want string
	}{
		{config.LabSystem{Name: "lab-ntap-01", Type: "ontap", URL: gear.ONTAPURL, Username: sim.LabUser, Insecure: true}, "version 9.14.1"},
		{config.LabSystem{Name: "lab-mds-01", Type: "mds", URL: gear.MDSURL, Username: sim.LabUser, Insecure: true}, "NX-OS 9.4(1a)"},
		{config.LabSystem{Name: "lab-vc-01", Type: "vcenter", URL: gear.VC.URL(), Username: sim.LabUser, Insecure: true}, "signed in as gamelab"},
	} {
		if code, out := test(tc.l, sim.LabPassword); code != 200 || out["ok"] != true || !strings.Contains(out["detail"].(string), tc.want) {
			t.Errorf("%s: %d %v", tc.l.Type, code, out)
		}
		if code, out := test(tc.l, "wrong"); code != 200 || out["ok"] != false {
			t.Errorf("%s wrong password: %d %v", tc.l.Type, code, out)
		}
	}
	src := config.LabSystem{Name: "x", Type: "ontap", URL: gear.ONTAPURL, Username: "gamelab", PasswordFile: "/etc/sanset/secrets/aria", Insecure: true}
	if code, out := test(src, ""); code != http.StatusBadRequest {
		t.Errorf("test with a source's password file: %d %v", code, out)
	}
	src.PasswordFile = "/etc/passwd"
	if code, out := test(src, ""); code != http.StatusBadRequest {
		t.Errorf("test with a file outside the secrets folder: %d %v", code, out)
	}
}
