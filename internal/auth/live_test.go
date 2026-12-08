package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/auth/ldaptest"
	"github.com/peleg2312/sanset/internal/config"
)

// Configure turns sign-in on while running; a session issued before a
// change of groups stays valid (same key).
func TestConfigureLive(t *testing.T) {
	dc := ldaptest.Start(t, map[string]ldaptest.User{"gilad": {Password: "pw", Groups: []string{"Users", "Admins"}}})
	dir := t.TempDir()
	ca, key := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "key")
	os.WriteFile(ca, dc.CAPEM, 0o600)
	os.WriteFile(key, []byte("0123456789abcdef0123456789abcdef"), 0o600)
	h := &Handler{}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	call := func(c *http.Cookie) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/vms", nil)
		if c != nil {
			req.AddCookie(c)
		}
		h.Guard(ok).ServeHTTP(rec, req)
		return rec.Code
	}
	if h.On() || call(nil) != 200 {
		t.Fatal("off: open")
	}
	a := config.Auth{LDAPURLs: []string{dc.URL}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "Users", AdminGroup: "Admins", CAFile: ca, SessionKeyFile: key}
	a.SessionTTL.Duration = 3600e9
	if err := h.Configure(a); err != nil {
		t.Fatal(err)
	}
	if !h.On() || call(nil) != 401 {
		t.Fatal("on: guarded")
	}
	name, admin, err := h.Check.(RoleChecker).CheckRoles(context.Background(), "gilad", "pw")
	if err != nil || !admin || name != "gilad" {
		t.Fatalf("check: %q %v %v", name, admin, err)
	}
	v, _ := h.Sessions.IssueRole("gilad", name, admin)
	a.Group = "Others"
	if err := h.Configure(a); err != nil {
		t.Fatal(err)
	}
	if call(&http.Cookie{Name: CookieName, Value: v}) != 200 {
		t.Fatal("session lost on reload")
	}
	if _, _, err := h.Check.(RoleChecker).CheckRoles(context.Background(), "gilad", "pw"); err == nil {
		t.Fatalf("new group not applied: %v", err)
	}
}

// Sites with no CA file: ldaps:// with the certificate check off, or plain
// ldap:// without TLS. Both sign in; ldaps:// with no CA and no skip does not.
func TestNoCA(t *testing.T) {
	users := map[string]ldaptest.User{"gilad": {Password: "pw", Groups: []string{"Users"}}}
	for name, tc := range map[string]struct {
		dc   *ldaptest.Server
		cfg  config.Auth
		fail bool
	}{
		"ldaps, skip check": {dc: ldaptest.Start(t, users), cfg: config.Auth{InsecureSkipVerify: true}},
		"ldaps, no CA":      {dc: ldaptest.Start(t, users), fail: true},
		"plain ldap":        {dc: ldaptest.StartPlain(t, users), cfg: config.Auth{AllowPlainLDAP: true}},
	} {
		t.Run(name, func(t *testing.T) {
			c := tc.cfg
			c.LDAPURLs, c.Domain, c.BaseDN, c.Group = []string{tc.dc.URL}, "corp.local", "DC=corp,DC=local", "Users"
			l, err := NewLDAP(c)
			if err != nil {
				t.Fatal(err)
			}
			_, err = l.Check(context.Background(), "gilad", "pw")
			if (err != nil) != tc.fail {
				t.Fatalf("err %v, want fail %v", err, tc.fail)
			}
		})
	}
}
