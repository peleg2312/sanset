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
	if (strings.Contains(r.Filter, "(sAMAccountName=alice)") || strings.Contains(r.Filter, "(userPrincipalName=alice@corp.local)")) && strings.Contains(r.Filter, "1.2.840.113556.1.4.1941:=CN=SANset Users,OU=Groups,DC=corp,DC=local") {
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
	h := &Handler{Check: stub{}, Sessions: sessions(t), AllowInsecureLogin: true}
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
	// One failure per replica (default) locks the name for 30 minutes, even with the right password.
	for i := 0; i < defaultMaxFailures; i++ {
		if r := login(`{"username":"alice","password":"x"}`, "application/json"); r.StatusCode != 401 {
			t.Fatalf("wrong password %d: %d", i, r.StatusCode)
		}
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

func TestParseLogin(t *testing.T) {
	for _, tc := range []struct {
		in, bind, filter string
		ok               bool
	}{
		{"alice", "alice@corp.local", "(sAMAccountName=alice)", true},
		{`CORP\alice`, "alice@corp.local", "(sAMAccountName=alice)", true},
		{"alice@corp.local", "alice@corp.local", "(userPrincipalName=alice@corp.local)", true},
		{"alice@other.example", "alice@other.example", "(userPrincipalName=alice@other.example)", true},
		{" alice ", "alice@corp.local", "(sAMAccountName=alice)", true},
		{"", "", "", false},
		{"@corp.local", "", "", false},
		{"alice@", "", "", false},
		{"a@b@c", "", "", false},
		{"a)(cn=*", "", "", false},
		{"*", "", "", false},
	} {
		lg, ok := parseLogin(tc.in, "corp.local")
		if ok != tc.ok || lg.bind != tc.bind || lg.filter != tc.filter {
			t.Errorf("%q: %+v %v", tc.in, lg, ok)
		}
	}
}

// dcErr fails every bind with err (a DC that is busy, down or slow).
type dcErr struct{ err error }

func (d dcErr) Bind(string, string) error                              { return d.err }
func (d dcErr) Search(*ldap.SearchRequest) (*ldap.SearchResult, error) { return nil, d.err }
func (d dcErr) Close() error                                           { return nil }

func TestFailover(t *testing.T) {
	for _, tc := range []struct {
		name     string
		first    error
		wantNext bool
	}{
		{"busy", ldap.NewError(ldap.LDAPResultBusy, errors.New("busy")), true},
		{"unavailable", ldap.NewError(ldap.LDAPResultUnavailable, errors.New("unavailable")), true},
		{"timeout", ldap.NewError(ldap.ErrorNetwork, errors.New("ldap: connection timed out")), true},
		{"wrong password", ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("49")), false},
		{"other", ldap.NewError(ldap.LDAPResultConstraintViolation, errors.New("x")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDC{groups: 1}
			l, _ := NewLDAP(config.Auth{LDAPURLs: []string{"ldaps://dc1:636", "ldaps://dc2:636"}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "SANset Users"})
			l.dial = func(ctx context.Context, url string) (conn, error) {
				if url == "ldaps://dc1:636" {
					return dcErr{tc.first}, nil
				}
				return f, nil
			}
			_, err := l.Check(context.Background(), "alice", "pw")
			if got := len(f.binds) == 1; got != tc.wantNext {
				t.Errorf("next DC asked: %v, err %v", got, err)
			}
			if tc.wantNext && err != nil {
				t.Errorf("err %v", err)
			}
		})
	}
}

func TestUPNSearch(t *testing.T) {
	f := &fakeDC{groups: 1}
	l := checker(f, "SANset Users")
	l.Check(context.Background(), "alice@corp.local", "pw")
	l.Check(context.Background(), `CORP\alice`, "pw")
	var upn, sam bool
	for _, s := range f.searches {
		upn = upn || strings.Contains(s, "(userPrincipalName=alice@corp.local)")
		sam = sam || strings.Contains(s, "(sAMAccountName=alice)(memberOf")
	}
	if !upn || !sam {
		t.Errorf("searches %v", f.searches)
	}
}

func TestGroupErrors(t *testing.T) {
	for _, tc := range []struct {
		groups int
		want   error
	}{{0, ErrGroupNotFound}, {2, ErrGroupAmbiguous}} {
		_, err := checker(&fakeDC{groups: tc.groups}, "SANset Users").Check(context.Background(), "alice", "pw")
		if !errors.Is(err, tc.want) {
			t.Errorf("%d groups: %v", tc.groups, err)
		}
	}
}

// roleStub answers by password: pw ok, bad wrong, nogroup not in group, down AD down.
type roleStub struct{ calls int }

func (s *roleStub) Check(ctx context.Context, u, p string) (string, error) {
	s.calls++
	switch p {
	case "pw":
		return "Alice", nil
	case "nogroup":
		return "", ErrNotInGroup
	case "down":
		return "", errors.New("dial tcp: i/o timeout")
	case "grp":
		return "", ErrGroupAmbiguous
	}
	return "", ErrBadCredentials
}

func TestLockout(t *testing.T) {
	do := func(h *Handler, user, pw, ip string, https bool) int {
		req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"`+user+`","password":"`+pw+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":5555"
		if https {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		rec := httptest.NewRecorder()
		h.Login(rec, req)
		return rec.Code
	}
	for _, tc := range []struct {
		name  string
		max   int
		maxIP int
		steps [][3]string // user, password, ip
		want  []int
	}{
		{"user locked after 1 (default: 3 replicas stay under AD's 5)", 0, 0,
			[][3]string{{"a", "x", "1.1.1.1"}, {"a", "x", "1.1.1.2"}, {"a", "pw", "1.1.1.4"}, {"b", "pw", "1.1.1.1"}},
			[]int{401, 429, 429, 200}},
		{"configurable limit", 2, 0,
			[][3]string{{"a", "x", "1.1.1.1"}, {"a", "x", "1.1.1.1"}, {"a", "pw", "1.1.1.1"}},
			[]int{401, 401, 429}},
		{"not in group and AD down do not count", 0, 0,
			[][3]string{{"a", "nogroup", "1.1.1.1"}, {"a", "nogroup", "1.1.1.1"}, {"a", "down", "1.1.1.1"}, {"a", "nogroup", "1.1.1.1"}, {"a", "pw", "1.1.1.1"}},
			[]int{401, 401, 503, 401, 200}},
		{"group misconfigured", 0, 0, [][3]string{{"a", "grp", "1.1.1.1"}}, []int{503}},
		{"per address", 0, 2,
			[][3]string{{"a", "x", "9.9.9.9"}, {"b", "x", "9.9.9.9"}, {"c", "pw", "9.9.9.9"}, {"c", "pw", "8.8.8.8"}},
			[]int{401, 401, 429, 200}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{Check: &roleStub{}, Sessions: sessions(t), MaxFailures: tc.max, MaxFailuresPerIP: tc.maxIP}
			for i, st := range tc.steps {
				if got := do(h, st[0], st[1], st[2], true); got != tc.want[i] {
					t.Errorf("step %d %v: %d, want %d", i, st, got, tc.want[i])
				}
			}
		})
	}
	// Plain HTTP: refused before AD is asked, unless allowed.
	rs := &roleStub{}
	h := &Handler{Check: rs, Sessions: sessions(t)}
	if got := do(h, "a", "pw", "1.1.1.1", false); got != 403 || rs.calls != 0 {
		t.Errorf("plain HTTP: %d, %d calls", got, rs.calls)
	}
	h.AllowInsecureLogin = true
	if got := do(h, "a", "pw", "1.1.1.1", false); got != 200 {
		t.Errorf("plain HTTP allowed: %d", got)
	}
}

func TestSessionKeyReload(t *testing.T) {
	p := filepath.Join(t.TempDir(), "key")
	os.WriteFile(p, []byte(strings.Repeat("a", 40)), 0o600)
	s, err := NewSessions(p, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := s.Issue("alice", "Alice")
	for _, tc := range []struct {
		name    string
		content string
		valid   bool
	}{
		{"too short: old key kept", "short", true},
		{"rotated: old cookie ends", strings.Repeat("b", 40), false},
	} {
		os.WriteFile(p, []byte(tc.content), 0o600)
		later := time.Now().Add(time.Duration(len(tc.content)) * time.Second)
		os.Chtimes(p, later, later)
		s.mu.Lock()
		s.checked = time.Time{}
		s.mu.Unlock()
		if _, ok := s.Parse(v); ok != tc.valid {
			t.Errorf("%s: valid %v", tc.name, ok)
		}
	}
	v2, _ := s.Issue("alice", "Alice")
	if _, ok := s.Parse(v2); !ok {
		t.Error("new key cookie refused")
	}
}
