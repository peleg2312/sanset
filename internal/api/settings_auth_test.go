package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/auth"
	"github.com/peleg2312/sanset/internal/auth/ldaptest"
	"github.com/peleg2312/sanset/internal/config"
)

func TestNormAuth(t *testing.T) {
	before := config.Auth{LDAPURLs: []string{"ldaps://dc1:636"}, Domain: "corp.local", Group: "Users", AdminGroup: "Admins"}
	ok := config.AuthOverlay{LDAPURLs: []string{" ldaps://dc1:636/ ", ""}, Domain: "corp.local ", Group: "Users", AdminGroup: "Admins"}
	for _, tc := range []struct {
		name string
		edit func(*config.AuthOverlay)
		what string // "" = no change
		err  string
	}{
		{name: "same after trim", edit: func(*config.AuthOverlay) {}},
		{name: "new group", edit: func(a *config.AuthOverlay) { a.Group = "SANset Users" }, what: "Sign-in: ldaps://dc1:636, groups SANset Users, admins Admins"},
		{name: "more groups", edit: func(a *config.AuthOverlay) { a.Groups = []string{"Users", " DBA ", "users", ""} }, what: "Sign-in: ldaps://dc1:636, groups Users; DBA, admins Admins"},
		{name: "same groups as list", edit: func(a *config.AuthOverlay) { a.Group, a.Groups = "", []string{"Users"} }},
		{name: "admin groups list", edit: func(a *config.AuthOverlay) { a.AdminGroup, a.AdminGroups = "", []string{"Admins", "Ops Admins"} }, what: "Sign-in: ldaps://dc1:636, groups Users, admins Admins; Ops Admins"},
		{name: "short domain", edit: func(a *config.AuthOverlay) { a.NetBIOS = `CORP\` }, what: "Sign-in:"},
		{name: "no groups in list", edit: func(a *config.AuthOverlay) { a.Group, a.Groups = "", []string{" "} }, err: "allowed group"},
		{name: "start_tls", edit: func(a *config.AuthOverlay) { a.StartTLS = true }, what: "Sign-in:"},
		{name: "no url", edit: func(a *config.AuthOverlay) { a.LDAPURLs = []string{" "} }, err: "at least one LDAP URL"},
		{name: "no domain", edit: func(a *config.AuthOverlay) { a.Domain = "" }, err: "domain"},
		{name: "no group", edit: func(a *config.AuthOverlay) { a.Group = "" }, err: "allowed group"},
		{name: "no admin group", edit: func(a *config.AuthOverlay) { a.AdminGroup = " " }, err: "admin group"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := ok
			in.LDAPURLs = append([]string(nil), ok.LDAPURLs...)
			tc.edit(&in)
			out, what, err := normAuth(in, before)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err %v, want %q", err, tc.err)
				}
				return
			}
			if tc.name == "more groups" && (out.Group != "Users" || strings.Join(out.Groups, ",") != "DBA") {
				t.Errorf("stored as %q %q", out.Group, out.Groups)
			}
			if tc.name == "short domain" && out.NetBIOS != "CORP" {
				t.Errorf("netbios %q", out.NetBIOS)
			}
			if err != nil || !strings.HasPrefix(what, tc.what) || (tc.what == "") != (what == "") || out.LDAPURLs[0] != "ldaps://dc1:636" || len(out.LDAPURLs) != 1 {
				t.Fatalf("got %q %+v %v", what, out, err)
			}
		})
	}
}

// A fresh install has no sign-in. Saving it needs a test sign-in by a
// member of the new admin group; then it applies at once and the password
// is nowhere on disk.
func TestSignInSettings(t *testing.T) {
	signInFailDelay = 0
	dc := ldaptest.Start(t, map[string]ldaptest.User{
		"gilad": {Password: "Secr3t!", Groups: []string{"SANset Users", "SANset Admins"}},
		"dana":  {Password: "pw2", Groups: []string{"SANset Users"}},
	})
	dir := t.TempDir()
	secrets := filepath.Join(dir, "secrets")
	os.Mkdir(secrets, 0o700)
	ca, key := filepath.Join(secrets, "ad-ca.pem"), filepath.Join(dir, "session-key")
	os.WriteFile(ca, dc.CAPEM, 0o600)
	os.WriteFile(key, []byte("0123456789abcdef0123456789abcdef!!"), 0o600)
	cfgPath, ovPath := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "settings.yaml")
	os.WriteFile(cfgPath, []byte(`
api:
  listen: ":0"
  topology_path: /x
  auth: {session_key_file: `+key+`}
  settings: {secrets_dir: `+secrets+`}
`), 0o644)
	s := &Server{Auth: &auth.Handler{}}
	s.Settings = &SettingsConf{Store: &FileStore{Path: ovPath}, Editors: config.EditorsAdmins, Apply: s.ApplyLive,
		Base: func() (*config.Config, error) {
			st, err := config.LoadState(cfgPath)
			if err != nil {
				return nil, err
			}
			return st.Base, nil
		}}
	h := s.Handler()

	var cur settingsResp
	if code := get(t, h, "/api/settings", &cur); code != 200 || cur.Auth.On || !cur.Auth.CanEdit || cur.CanEdit {
		t.Fatalf("fresh: %d %+v", code, cur.Auth)
	}
	form := func(user, pw string) string {
		b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": map[string]any{
			"ldap_urls": []string{dc.URL}, "domain": "corp.local", "group": "SANset Users", "admin_group": "SANset Admins",
			"ca_file": ca, "test_user": user, "test_password": pw}})
		return string(b)
	}
	for _, tc := range []struct {
		name, user, pw, want string
	}{
		{"no test", "", "", "wrong username or password"},
		{"not an admin: would lock admins out", "dana", "pw2", "lock admins out"},
		// the save after the test is refused by the per-user count the test shares with sign-in
		{"wrong password", "dana", "nope", "wrong"},
	} {
		s.Settings.tests = signInTests{} // one wrong password per 30 min: start each case fresh
		if rec, _ := put(t, h, "POST", "/api/settings/auth/test", form(tc.user, tc.pw)); rec.Code != 400 || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("test %s: %d %s", tc.name, rec.Code, rec.Body)
		}
		s.Settings.tests = signInTests{}
		if rec, _ := put(t, h, "PUT", "/api/settings/auth", form(tc.user, tc.pw)); rec.Code != 400 || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("save %s: %d %s", tc.name, rec.Code, rec.Body)
		}
		if _, err := os.Stat(ovPath); err == nil {
			t.Fatalf("%s: saved anyway", tc.name)
		}
	}
	if rec, _ := put(t, h, "DELETE", "/api/settings/auth?version="+cur.Version, ""); rec.Code != 400 {
		t.Fatalf("reset: %d", rec.Code)
	}
	if rec, _ := put(t, h, "POST", "/api/settings/auth/test", form(`CORP\gilad`, "Secr3t!")); rec.Code != 200 {
		t.Fatalf("test ok: %d %s", rec.Code, rec.Body)
	}
	rec, got := put(t, h, "PUT", "/api/settings/auth", form("gilad@corp.local", "Secr3t!"))
	if rec.Code != 200 || !got.Auth.On || len(got.History) != 1 || got.History[0].User != "gilad" {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if b, _ := os.ReadFile(ovPath); strings.Contains(string(b), "Secr3t") || !strings.Contains(string(b), "SANset Admins") {
		t.Fatalf("overlay: %s", b)
	}

	// Live: the API now needs a session; gilad signs in as an admin.
	if code := get(t, h, "/api/settings", nil); code != 401 {
		t.Fatalf("after save, no session: %d", code)
	}
	lrec := httptest.NewRecorder()
	lreq := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"gilad","password":"Secr3t!"}`))
	lreq.Header.Set("Content-Type", "application/json")
	lreq.Header.Set("X-Forwarded-Proto", "https") // sign-in needs HTTPS
	h.ServeHTTP(lrec, lreq)
	if lrec.Code != 200 {
		t.Fatalf("login: %d %s", lrec.Code, lrec.Body)
	}
	srec := httptest.NewRecorder()
	sreq := httptest.NewRequest("GET", "/api/settings", nil)
	for _, c := range lrec.Result().Cookies() {
		sreq.AddCookie(c)
	}
	h.ServeHTTP(srec, sreq)
	var signed settingsResp
	json.Unmarshal(srec.Body.Bytes(), &signed)
	if srec.Code != http.StatusOK || !signed.CanEdit || !signed.Auth.CanEdit || signed.Auth.Group != "SANset Users" {
		t.Fatalf("signed in: %d %+v", srec.Code, signed.Auth)
	}
	// An admin can edit for the whole session: no end shown.
	if signed.EditUntil != 0 {
		t.Fatalf("edit_until %d, want 0", signed.EditUntil)
	}

	// The test sign-in shares this pod's per-user count with sign-in: after
	// a wrong password at sign-in, a test for the same account does not
	// reach AD again (a third pod-local failure would add up to AD's 5).
	s.Settings.tests = signInTests{}
	bad := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"CORP\\Rachel","password":"nope"}`))
	bad.Header.Set("Content-Type", "application/json")
	bad.Header.Set("X-Forwarded-Proto", "https")
	h.ServeHTTP(httptest.NewRecorder(), bad)
	binds := len(dc.Binds())
	b, _ := json.Marshal(map[string]any{"version": signed.Version, "value": map[string]any{
		"ldap_urls": []string{dc.URL}, "domain": "corp.local", "group": "SANset Users", "admin_group": "SANset Admins",
		"ca_file": ca, "test_user": "rachel@corp.local", "test_password": "nope"}})
	treq := httptest.NewRequest("POST", "/api/settings/auth/test", strings.NewReader(string(b)))
	treq.Header.Set("Content-Type", "application/json")
	for _, c := range lrec.Result().Cookies() {
		treq.AddCookie(c)
	}
	trec := httptest.NewRecorder()
	h.ServeHTTP(trec, treq)
	if trec.Code != 400 || !strings.Contains(trec.Body.String(), "Too many wrong passwords") || len(dc.Binds()) != binds {
		t.Fatalf("test after a wrong sign-in: %d %s, %d new binds", trec.Code, trec.Body, len(dc.Binds())-binds)
	}
}
