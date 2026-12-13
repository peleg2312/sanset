package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

// pwServer is settingsServer with the secrets folder in a temp dir and
// typed passwords written there (one-process mode, FileCredStore).
func pwServer(t *testing.T, creds bool) (*Server, string, string) {
	t.Helper()
	dir := t.TempDir()
	sec := filepath.Join(dir, "secrets")
	cfgPath := filepath.Join(dir, "config.yaml")
	base := strings.ReplaceAll(settingsBase, "/etc/sanset/secrets", sec) +
		"  - {name: unis02, type: unisphere, url: https://unis2.local, username: ro, password_file: " + sec + "/shared}\n" +
		"  - {name: unis03, type: unisphere, url: https://unis3.local, username: ro, password_file: " + sec + "/shared}\n"
	os.WriteFile(cfgPath, []byte(base), 0o644)
	ovPath := filepath.Join(dir, "settings.yaml")
	s := &Server{}
	s.Settings = &SettingsConf{Store: &FileStore{Path: ovPath}, Editors: "everyone", Apply: s.ApplyConfig,
		Base: func() (*config.Config, error) {
			st, err := config.LoadState(cfgPath)
			if err != nil {
				return nil, err
			}
			return st.Base, nil
		}}
	if creds {
		s.Settings.Creds = &FileCredStore{Dir: sec}
	}
	t.Cleanup(func() { SetThresholds(config.DefaultThresholds) })
	return s, sec, ovPath
}

func TestTypedSourcePasswords(t *testing.T) {
	s, sec, ovPath := pwServer(t, true)
	h := s.Handler()
	var cur settingsResp
	if code := get(t, h, "/api/settings", &cur); code != 200 || cur.Creds == "" || cur.SecretsDir != sec {
		t.Fatalf("get: %d creds %q dir %q", code, cur.Creds, cur.SecretsDir)
	}
	save := func(srcs []SourceSetting) (*httptest.ResponseRecorder, settingsResp) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": srcs})
		rec, got := put(t, h, "PUT", "/api/settings/sources", string(b))
		if rec.Code == 200 {
			cur = got
		}
		return rec, got
	}
	find := func(r settingsResp, name string) SourceSetting {
		for _, x := range r.Sources {
			if x.Name == name {
				return x
			}
		}
		t.Fatalf("no source %s", name)
		return SourceSetting{}
	}
	read := func(key string) string {
		b, err := os.ReadFile(filepath.Join(sec, key))
		if err != nil {
			return "<" + err.Error() + ">"
		}
		return string(b)
	}
	const pw1, pw2 = "S3cret!pw one", "s3cond-Pässword"

	// A new source with a typed password: a src- key, password_file set by SANset.
	srcs := append([]SourceSetting{}, cur.Sources...)
	srcs = append(srcs, SourceSetting{Name: "Aria 02", Type: "aria", URL: "https://aria2.local", Username: "svc-ro", Password: pw1})
	rec, got := save(srcs)
	if rec.Code != 200 {
		t.Fatalf("save new: %d %s", rec.Code, rec.Body)
	}
	if a := find(got, "Aria 02"); a.PasswordFile != filepath.Join(sec, "src-aria-02") || a.Password != "" {
		t.Fatalf("new source: %+v", a)
	}
	if v := read("src-aria-02"); v != pw1+"\n" {
		t.Fatalf("secret file: %q", v)
	}
	if !strings.Contains(got.History[0].What, "Password typed for Aria 02") {
		t.Fatalf("history: %+v", got.History)
	}
	// The password is nowhere but the secret: not the overlay, not the answer.
	ov, _ := os.ReadFile(ovPath)
	if strings.Contains(string(ov), pw1) || strings.Contains(rec.Body.String(), pw1) || strings.Contains(rec.Body.String(), `"password":`) {
		t.Fatalf("password leaked: overlay %s / answer %s", ov, rec.Body)
	}
	if lc := s.labCfg(); lc.Enabled { // ApplyConfig ran without trouble
		t.Fatal("lab on?")
	}

	// Replace it: the same key, the new password, the path unchanged.
	srcs = append([]SourceSetting{}, cur.Sources...)
	for i := range srcs {
		if srcs[i].Name == "Aria 02" {
			srcs[i].Password = pw2
		}
	}
	if rec, got = save(srcs); rec.Code != 200 || find(got, "Aria 02").PasswordFile != filepath.Join(sec, "src-aria-02") || read("src-aria-02") != pw2+"\n" {
		t.Fatalf("replace: %d %s / %q", rec.Code, rec.Body, read("src-aria-02"))
	}
	if !strings.Contains(got.History[0].What, "Password typed for Aria 02") {
		t.Fatalf("replace history: %+v", got.History[0])
	}

	// A source on a key it shares with another one gets its own key: the
	// other source keeps its password.
	os.MkdirAll(sec, 0o700)
	os.WriteFile(filepath.Join(sec, "shared"), []byte("old\n"), 0o600)
	srcs = append([]SourceSetting{}, cur.Sources...)
	for i := range srcs {
		if srcs[i].Name == "unis02" {
			srcs[i].Password = pw1
		}
	}
	if rec, got = save(srcs); rec.Code != 200 || find(got, "unis02").PasswordFile != filepath.Join(sec, "src-unis02") || find(got, "unis03").PasswordFile != filepath.Join(sec, "shared") || read("shared") != "old\n" {
		t.Fatalf("shared: %d %s", rec.Code, rec.Body)
	}
	// A source with its own (hand-made) key: typed in place.
	srcs = append([]SourceSetting{}, cur.Sources...)
	for i := range srcs {
		if srcs[i].Name == "unis01" {
			srcs[i].Password = pw2
		}
	}
	if rec, got = save(srcs); rec.Code != 200 || find(got, "unis01").PasswordFile != filepath.Join(sec, "u") || read("u") != pw2+"\n" {
		t.Fatalf("own key: %d %s", rec.Code, rec.Body)
	}
	// A password_env source typed: the env is dropped for the file.
	srcs = append([]SourceSetting{}, cur.Sources...)
	for i := range srcs {
		if srcs[i].Name == "mds-a-01" {
			srcs[i].Password = pw1
		}
	}
	if rec, got = save(srcs); rec.Code != 200 || find(got, "mds-a-01").PasswordEnv != "" || find(got, "mds-a-01").PasswordFile != filepath.Join(sec, "src-mds-a-01") {
		t.Fatalf("env: %d %s", rec.Code, rec.Body)
	}

	// Bad input changes nothing.
	for _, bad := range []string{"two\nlines", "   ", strings.Repeat("x", MaxTypedPassword+1)} {
		srcs = append([]SourceSetting{}, cur.Sources...)
		srcs[0].Password = bad
		if rec, _ := save(srcs); rec.Code != http.StatusBadRequest {
			t.Errorf("bad password %q: %d %s", bad[:min(len(bad), 10)], rec.Code, rec.Body)
		}
	}

	// Removing the source removes its src- key; a hand-made key stays.
	srcs = nil
	for _, x := range cur.Sources {
		if x.Name != "Aria 02" && x.Name != "unis01" {
			srcs = append(srcs, x)
		}
	}
	if rec, _ = save(srcs); rec.Code != 200 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(sec, "src-aria-02")); !os.IsNotExist(err) {
		t.Fatalf("src key left: %v", err)
	}
	if read("u") != pw2+"\n" {
		t.Fatal("a hand-made key was removed")
	}
}

func TestTypedPasswordKuparashitToken(t *testing.T) {
	s, sec, _ := pwServer(t, true)
	h := s.Handler()
	var cur settingsResp
	get(t, h, "/api/settings", &cur)
	srcs := append(cur.Sources, SourceSetting{Name: "kup-vc1", Type: "kuparashit", URL: "https://kup.local", Password: "tok-123"})
	b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": srcs})
	rec, got := put(t, h, "PUT", "/api/settings/sources", string(b))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, x := range got.Sources {
		if x.Name == "kup-vc1" && (x.TokenFile != filepath.Join(sec, "src-kup-vc1") || x.PasswordFile != "") {
			t.Fatalf("kuparashit: %+v", x)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(sec, "src-kup-vc1")); string(b) != "tok-123\n" {
		t.Fatalf("token file %q", b)
	}
}

func TestTypedPasswordNeedsSecret(t *testing.T) {
	s, _, _ := pwServer(t, false)
	h := s.Handler()
	var cur settingsResp
	get(t, h, "/api/settings", &cur)
	if cur.Creds != "" {
		t.Fatalf("creds %q", cur.Creds)
	}
	srcs := append([]SourceSetting{}, cur.Sources...)
	srcs[0].Password = "x"
	b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": srcs})
	if rec, _ := put(t, h, "PUT", "/api/settings/sources", string(b)); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "typedPasswords") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// The file-path way still works.
	srcs[0].Password = ""
	srcs[0].PasswordFile = "/etc/sanset/secrets/other"
	b, _ = json.Marshal(map[string]any{"version": cur.Version, "value": srcs})
	if rec, _ := put(t, h, "PUT", "/api/settings/sources", string(b)); rec.Code != http.StatusBadRequest { // outside this test's secrets dir
		t.Fatalf("outside: %d %s", rec.Code, rec.Body)
	}
}

func TestSourceTestSignIn(t *testing.T) {
	s, sec, _ := pwServer(t, true)
	h := s.Handler()
	var seen config.Source
	var seenPW string
	signInFunc = func(_ context.Context, src config.Source) (string, error) {
		seen = src
		seenPW, _ = src.Password()
		return "Aria 8.18 signed in", nil
	}
	t.Cleanup(func() { signInFunc = signIn })
	post := func(body any) (int, map[string]any) {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/settings/sources/test", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	// A new source with a typed password: used from a private temp file, gone after.
	code, out := post(map[string]any{"source": SourceSetting{Name: "aria-new", Type: "aria", URL: "https://aria9.local", Username: "ro"}, "password": "typed-pw"})
	if code != 200 || out["ok"] != true || seenPW != "typed-pw" || seen.URL != "https://aria9.local" {
		t.Fatalf("typed: %d %v pw %q src %+v", code, out, seenPW, seen)
	}
	if strings.HasPrefix(seen.PasswordFile, sec) {
		t.Fatal("test wrote into the secrets folder")
	}
	if _, err := os.Stat(seen.PasswordFile); !os.IsNotExist(err) {
		t.Fatalf("temp password file left: %v", err)
	}
	if seen.Interval.Duration == 0 || seen.Budget.MaxSessions == 0 {
		t.Fatalf("defaults not applied: %+v", seen)
	}
	// The saved password, readable here: used.
	os.MkdirAll(sec, 0o700)
	os.WriteFile(filepath.Join(sec, "aria"), []byte("saved-pw\n"), 0o600)
	var cur settingsResp
	get(t, h, "/api/settings", &cur)
	if code, out = post(map[string]any{"source": cur.Sources[0]}); code != 200 || out["ok"] != true || seenPW != "saved-pw" {
		t.Fatalf("saved: %d %v %q", code, out, seenPW)
	}
	// Not readable here (the api pod does not mount source keys): said so, nothing sent.
	seen = config.Source{}
	if code, out = post(map[string]any{"source": cur.Sources[1]}); code != 200 || out["ok"] != false || !strings.Contains(out["detail"].(string), "Type the password") || seen.Name != "" {
		t.Fatalf("unreadable: %d %v", code, out)
	}
	// A saved file outside the secrets folder is refused (no other secret to a typed URL).
	x := cur.Sources[0]
	x.PasswordFile, x.URL = "/etc/passwd", "https://evil.local"
	if code, out = post(map[string]any{"source": x}); code != http.StatusBadRequest {
		t.Fatalf("outside: %d %v", code, out)
	}
	// Failures come back with the reason, without the temp path.
	signInFunc = func(_ context.Context, src config.Source) (string, error) {
		return "", &os.PathError{Op: "open", Path: src.PasswordFile, Err: os.ErrPermission}
	}
	if code, out = post(map[string]any{"source": cur.Sources[0], "password": "p"}); code != 200 || out["ok"] != false || strings.Contains(out["detail"].(string), os.TempDir()) {
		t.Fatalf("fail: %d %v", code, out)
	}
}

func TestSourceTestAdminsOnly(t *testing.T) {
	s, _, _ := pwServer(t, true)
	s.Settings.Editors = config.EditorsNobody
	h := s.Handler()
	b, _ := json.Marshal(map[string]any{"source": SourceSetting{Name: "a", Type: "aria", URL: "https://a.local", Username: "ro"}, "password": "p"})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/settings/sources/test", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSecretKeyOf(t *testing.T) {
	for in, want := range map[string]string{"Aria 02": "src-aria-02", "vc/prod#1": "src-vc-prod-1", "": "src-source", "UNIS_01.x": "src-unis_01.x"} {
		if got := secretKeyOf(in); got != want || !validKey(got) {
			t.Errorf("%q: %q", in, got)
		}
	}
}
