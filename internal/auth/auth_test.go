package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"

	"github.com/peleg2312/sanset/internal/config"
)

// fakeDC answers like AD: alice (password "pw") is in SANset Users through a nested group.
type fakeDC struct {
	binds    []string
	searches []string
	groups   int // matches for the group-name search
}

func (f *fakeDC) Bind(user, pw string) error {
	f.binds = append(f.binds, user)
	if pw != "pw" {
		return ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("80090308: AcceptSecurityContext error"))
	}
	return nil
}

func (f *fakeDC) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	f.searches = append(f.searches, r.Filter)
	if strings.Contains(r.Filter, "objectClass=group") {
		var es []*ldap.Entry
		for i := 0; i < f.groups; i++ {
			es = append(es, ldap.NewEntry("CN=SANset Users,OU=Groups,DC=corp,DC=local", nil))
		}
		return &ldap.SearchResult{Entries: es}, nil
	}
	if strings.Contains(r.Filter, "sAMAccountName=alice") && strings.Contains(r.Filter, "1.2.840.113556.1.4.1941:=CN=SANset Users,OU=Groups,DC=corp,DC=local") {
		return &ldap.SearchResult{Entries: []*ldap.Entry{ldap.NewEntry("CN=Alice,DC=corp,DC=local", map[string][]string{"displayName": {"Alice Levi"}})}}, nil
	}
	return &ldap.SearchResult{}, nil
}

func (f *fakeDC) Close() error { return nil }

func checker(f *fakeDC, group string) *LDAP {
	cfg := config.Auth{LDAPURLs: []string{"ldaps://dc1:636", "ldaps://dc2:636"}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: group}
	l, _ := NewLDAP(cfg)
	l.dial = func(ctx context.Context, url string) (conn, error) {
		if url == "ldaps://dc1:636" {
			return nil, errors.New("connection refused") // first DC down: use the next
		}
		return f, nil
	}
	return l
}

func TestCheck(t *testing.T) {
	f := &fakeDC{groups: 1}
	l := checker(f, "SANset Users")
	for _, u := range []string{"alice", `CORP\alice`, "alice@corp.local"} {
		name, err := l.Check(context.Background(), u, "pw")
		if err != nil || name != "Alice Levi" {
			t.Errorf("%s: %q %v", u, name, err)
		}
	}
	if f.binds[0] != "alice@corp.local" {
		t.Errorf("bind as %q", f.binds[0])
	}
	if _, err := l.Check(context.Background(), "alice", "nope"); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("wrong password: %v", err)
	}
	if _, err := l.Check(context.Background(), "bob", "pw"); !errors.Is(err, ErrNotInGroup) {
		t.Errorf("not in group: %v", err)
	}
	n := len(f.binds)
	// AD accepts an empty password as an unauthenticated bind: never send one.
	for _, u := range []string{"alice", "*", "a)(cn=*"} {
		pw := ""
		if u != "alice" {
			pw = "pw"
		}
		if _, err := l.Check(context.Background(), u, pw); !errors.Is(err, ErrBadCredentials) {
			t.Errorf("%q: %v", u, err)
		}
	}
	if len(f.binds) != n {
		t.Error("bind sent for an empty password or a filter-like name")
	}
}

func TestGroupByDNAndAmbiguousName(t *testing.T) {
	f := &fakeDC{}
	l := checker(f, "CN=SANset Users,OU=Groups,DC=corp,DC=local")
	if _, err := l.Check(context.Background(), "alice", "pw"); err != nil {
		t.Fatal(err)
	}
	for _, s := range f.searches {
		if strings.Contains(s, "objectClass=group") {
			t.Error("looked the group up although a DN was given")
		}
	}
	f2 := &fakeDC{groups: 2}
	if _, err := checker(f2, "SANset Users").Check(context.Background(), "alice", "pw"); err == nil || !strings.Contains(err.Error(), "full DN") {
		t.Errorf("ambiguous group: %v", err)
	}
}

func sessions(t *testing.T) *Sessions {
	p := filepath.Join(t.TempDir(), "key")
	os.WriteFile(p, []byte(strings.Repeat("k", 40)+"\n"), 0o600)
	s, err := NewSessions(p, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSessions(t *testing.T) {
	s := sessions(t)
	v, _ := s.Issue("alice", "Alice")
	if ss, ok := s.Parse(v); !ok || ss.User != "alice" {
		t.Fatalf("parse %v %v", ss, ok)
	}
	body, sig, _ := strings.Cut(v, ".")
	if _, ok := s.Parse(body + "x." + sig); ok {
		t.Error("tampered cookie accepted")
	}
	s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, ok := s.Parse(v); ok {
		t.Error("expired cookie accepted")
	}
	short := filepath.Join(t.TempDir(), "short")
	os.WriteFile(short, []byte("abc"), 0o600)
	if _, err := NewSessions(short, time.Hour); err == nil {
		t.Error("short key accepted")
	}
}

type stub struct{}

func (stub) Check(ctx context.Context, u, p string) (string, error) {
	switch {
	case u == "alice" && p == "pw":
		return "Alice", nil
	case u == "down":
		return "", errors.New("dial tcp: timeout")
	}
	return "", ErrBadCredentials
}

func TestHTTP(t *testing.T) {
	h := &Handler{Check: stub{}, Sessions: sessions(t)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", h.Login)
	mux.HandleFunc("GET /api/me", h.Me)
	mux.HandleFunc("GET /api/vms", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("[]")) })
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ui")) })
	srv := httptest.NewServer(h.Guard(mux))
	defer srv.Close()

	get := func(path string, c *http.Cookie) int {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		if c != nil {
			req.AddCookie(c)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	login := func(body, ctype string) *http.Response {
		r, err := http.Post(srv.URL+"/api/login", ctype, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r
	}
	if get("/api/vms", nil) != 401 || get("/", nil) != 200 || get("/api/me", nil) != 401 {
		t.Error("guard")
	}
	if r := login(`{"username":"alice","password":"pw"}`, "text/plain"); r.StatusCode != 415 {
		t.Errorf("non-JSON login: %d", r.StatusCode)
	}
	r := login(`{"username":"alice","password":"pw"}`, "application/json")
	if r.StatusCode != 200 || len(r.Cookies()) != 1 {
		t.Fatalf("login %d", r.StatusCode)
	}
	c := r.Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie flags %+v", c)
	}
	if get("/api/vms", c) != 200 || get("/api/me", c) != 200 {
		t.Error("session not accepted")
	}
	if r := login(`{"username":"down","password":"x"}`, "application/json"); r.StatusCode != 503 {
		t.Errorf("AD down: %d", r.StatusCode)
	}
	// Five failures lock the name for 15 minutes, even with the right password.
	for i := 0; i < maxFailures; i++ {
		h.locked("alice", true)
	}
	if r := login(`{"username":"ALICE","password":"pw"}`, "application/json"); r.StatusCode != 429 {
		t.Errorf("locked: %d", r.StatusCode)
	}
}

func TestUsername(t *testing.T) {
	for in, want := range map[string]string{`CORP\alice`: "alice", "alice@corp.local": "alice", " alice ": "alice"} {
		if got := Username(in); got != want {
			t.Errorf("%q -> %q", in, got)
		}
	}
}
