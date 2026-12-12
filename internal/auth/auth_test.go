package auth

import (
	"context"
	"errors"
	"fmt"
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
	alice := ldap.NewEntry("CN=Alice,DC=corp,DC=local", map[string][]string{"displayName": {"Alice Levi"}, "sAMAccountName": {"alice"}, "userPrincipalName": {"alice@corp.local"}})
	if r.Scope == ldap.ScopeBaseObject && r.BaseDN == alice.DN { // membership of the account found by name
		if strings.Contains(r.Filter, "1.2.840.113556.1.4.1941:=CN=SANset Users,OU=Groups,DC=corp,DC=local") {
			return &ldap.SearchResult{Entries: []*ldap.Entry{alice}}, nil
		}
		return &ldap.SearchResult{}, nil
	}
	if !strings.Contains(r.Filter, "memberOf") && (strings.Contains(r.Filter, "(sAMAccountName=alice)") || strings.Contains(r.Filter, "(userPrincipalName=alice@corp.local)")) {
		return &ldap.SearchResult{Entries: []*ldap.Entry{alice}}, nil // the account alone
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
		// <name>@<domain> is also the implicit UPN of sAMAccountName <name>
		{"alice@corp.local", "alice@corp.local", "(|(userPrincipalName=alice@corp.local)(sAMAccountName=alice))", true},
		{"Alice@CORP.Local", "Alice@CORP.Local", "(|(userPrincipalName=Alice@CORP.Local)(sAMAccountName=Alice))", true},
		{"alice@other.example", "alice@other.example", "(userPrincipalName=alice@other.example)", true},
		{" alice ", "alice@corp.local", "(sAMAccountName=alice)", true},
		{"", "", "", false},
		{"@corp.local", "", "", false},
		{"alice@", "", "", false},
		{"a@b@c", "", "", false},
		{"a)(cn=*", "", "", false},
		{"j doe", "j doe@corp.local", "(sAMAccountName=j doe)", true}, // AD allows a space in a sAMAccountName
		// Hebrew: bound as typed; the filter escapes the UTF-8 bytes (RFC 4515), which AD matches
		{`CORP\יוסי`, "יוסי@corp.local", `(sAMAccountName=\d7\99\d7\95\d7\a1\d7\99)`, true},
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
		// A bind sent and not answered may have reached AD: another DC
		// could count the same wrong password twice (lockout at 5).
		{"timeout", ldap.NewError(ldap.ErrorNetwork, errors.New("ldap: connection timed out")), false},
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

// sizeLimitDC answers the group search like AD when more groups match than asked for.
type sizeLimitDC struct{ fakeDC }

func (f *sizeLimitDC) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	if strings.Contains(r.Filter, "objectClass=group") {
		return &ldap.SearchResult{}, ldap.NewError(ldap.LDAPResultSizeLimitExceeded, errors.New("size limit exceeded"))
	}
	return f.fakeDC.Search(r)
}

func TestGroupErrors(t *testing.T) {
	// Three or more groups with the name: AD stops at the size limit. That is
	// an ambiguous name to fix in api.auth, not "cannot reach AD".
	l := checker(nil, "SANset Users")
	l.dial = func(context.Context, string) (conn, error) { return &sizeLimitDC{}, nil }
	if _, err := l.Check(context.Background(), "alice", "pw"); !errors.Is(err, ErrGroupAmbiguous) {
		t.Errorf("size limit: %v", err)
	}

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
	case "locked":
		return "", &AccountError{Code: "775", Msg: adAccountCodes["775"]}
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
		{"locked or expired account says so and does not count", 0, 0,
			[][3]string{{"a", "locked", "1.1.1.1"}, {"a", "locked", "1.1.1.1"}, {"a", "pw", "1.1.1.1"}},
			[]int{403, 403, 200}},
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
		{"rotated: old cookie lives through the overlap", strings.Repeat("b", 40), true},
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

func TestLoginNotSentNotCounted(t *testing.T) {
	// An empty password or a name SANset cannot parse never reaches AD, so it
	// must not lock the person out of SANset for 30 minutes.
	rs := &roleStub{}
	h := &Handler{Check: rs, Sessions: sessions(t)}
	login := func(user, pw string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"`+user+`","password":"`+pw+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		h.Login(rec, req)
		return rec
	}
	for _, in := range [][2]string{{"a", ""}, {"", "pw"}, {"a)(cn=*", "x"}} {
		if rec := login(in[0], in[1]); rec.Code != 401 {
			t.Errorf("%v: %d", in, rec.Code)
		}
	}
	if rs.calls != 0 {
		t.Errorf("%d calls to AD", rs.calls)
	}
	if rec := login("a", "pw"); rec.Code != 200 {
		t.Errorf("right password after empty ones: %d %s", rec.Code, rec.Body)
	}
	if rec := login("b", "x"); rec.Code != 401 {
		t.Fatalf("wrong: %d", rec.Code)
	}
	if rec := login("b", "x"); rec.Code != 429 || !strings.Contains(rec.Body.String(), "30 minutes") {
		t.Errorf("locked: %d %s (the lock lasts 30 minutes)", rec.Code, rec.Body)
	}
}

func TestBrowserTriesAcrossPods(t *testing.T) {
	// Each pod counts wrong passwords in memory, lost at a restart. The
	// browser carries its own count, so retrying through a rolling upgrade
	// (fresh pods) cannot reach AD's lockout of 5.
	var jar []*http.Cookie
	rs := &roleStub{}
	login := func(h *Handler, user, pw string) int {
		req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"`+user+`","password":"`+pw+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-Proto", "https")
		for _, c := range jar {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.Login(rec, req)
		for _, c := range rec.Result().Cookies() {
			if c.Name != triesCookie {
				continue
			}
			if c.Path != "/api/login" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
				t.Errorf("tries cookie flags: %+v", c)
			}
			jar = nil
			if c.MaxAge > 0 {
				jar = []*http.Cookie{c}
			}
		}
		return rec.Code
	}
	pod := func() *Handler { return &Handler{Check: rs, Sessions: sessions(t)} }
	sent := 0
	for i := 0; i < 10; i++ { // a new pod every time: the worst rolling upgrade
		if login(pod(), `CORP\\Alice`, "wrong") == 401 {
			sent++
		}
	}
	if sent != BrowserMaxFailures || rs.calls != BrowserMaxFailures {
		t.Fatalf("wrong passwords sent to AD: %d (%d calls), want %d", sent, rs.calls, BrowserMaxFailures)
	}
	// Another user from the same browser is not affected; a right password clears the user's count.
	if got := login(pod(), "bob", "pw"); got != 200 {
		t.Errorf("bob: %d", got)
	}
	jar = nil
	login(pod(), "carol", "wrong")
	if got := login(pod(), "carol", "pw"); got != 200 {
		t.Errorf("carol right password: %d", got)
	}
	if len(jar) != 0 {
		t.Errorf("tries cookie kept after a good sign-in: %+v", jar)
	}
}

// timeoutDC takes the bind and never answers in time.
type timeoutDC struct{ binds *int }

func (d timeoutDC) Bind(string, string) error {
	*d.binds++
	return ldap.NewError(ldap.ErrorNetwork, errors.New("ldap: connection timed out"))
}
func (d timeoutDC) Search(*ldap.SearchRequest) (*ldap.SearchResult, error) { return nil, nil }
func (d timeoutDC) Close() error                                           { return nil }

// TestFailoverNoDoubleCount: dc1 takes binds and times out. One sign-in
// sends the password to one DC only; the next sign-in starts at dc2, and dc1
// is tried first again after 5 minutes.
func TestFailoverNoDoubleCount(t *testing.T) {
	f := &fakeDC{groups: 1}
	dc1 := 0
	now := time.Unix(1_800_000_000, 0)
	l, _ := NewLDAP(config.Auth{LDAPURLs: []string{"ldaps://dc1:636", "ldaps://dc2:636"}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "SANset Users"})
	l.now = func() time.Time { return now }
	l.dial = func(ctx context.Context, url string) (conn, error) {
		if url == "ldaps://dc1:636" {
			return timeoutDC{&dc1}, nil
		}
		return f, nil
	}
	if _, err := l.Check(context.Background(), "alice", "wrong"); err == nil || errors.Is(err, ErrBadCredentials) {
		t.Fatalf("first: %v", err)
	}
	if dc1 != 1 || len(f.binds) != 0 {
		t.Fatalf("one sign-in reached dc1 %d times and dc2 %d times; want 1 and 0", dc1, len(f.binds))
	}
	if _, err := l.Check(context.Background(), "alice", "pw"); err != nil || dc1 != 1 || len(f.binds) != 1 {
		t.Fatalf("second sign-in should start at dc2: err %v, dc1 %d, dc2 %d", err, dc1, len(f.binds))
	}
	now = now.Add(sickFor + time.Second)
	l.Check(context.Background(), "alice", "pw")
	if dc1 != 2 {
		t.Errorf("dc1 not tried first again after %v", sickFor)
	}
}

// implicitUPNDC is AD for an account whose sAMAccountName is "jdoe" and
// whose userPrincipalName has another suffix (jdoe@corp.com): AD still
// accepts the bind name jdoe@corp.local (the implicit UPN).
type implicitUPNDC struct{ fakeDC }

func (f *implicitUPNDC) Bind(user, pw string) error {
	f.binds = append(f.binds, user)
	if (strings.EqualFold(user, "jdoe@corp.local") || strings.EqualFold(user, "jdoe@corp.com")) && pw == "pw" {
		return nil
	}
	return ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("80090308: LdapErr: DSID-0C09044E, comment: AcceptSecurityContext error, data 52e, v4563"))
}

func (f *implicitUPNDC) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	f.searches = append(f.searches, r.Filter)
	if strings.Contains(r.Filter, "objectClass=group") {
		return &ldap.SearchResult{Entries: []*ldap.Entry{ldap.NewEntry("CN=SANset Users,OU=Groups,DC=corp,DC=local", nil)}}, nil
	}
	fl := strings.ToLower(r.Filter) // AD compares these names without case
	john := ldap.NewEntry("CN=John Doe,DC=corp,DC=local", map[string][]string{"displayName": {"John Doe"}, "sAMAccountName": {"jdoe"}, "userPrincipalName": {"jdoe@corp.com"}})
	if r.Scope == ldap.ScopeBaseObject && r.BaseDN == john.DN { // membership of the account found by name
		return &ldap.SearchResult{Entries: []*ldap.Entry{john}}, nil
	}
	if strings.Contains(fl, "(samaccountname=jdoe)") || strings.Contains(fl, "(userprincipalname=jdoe@corp.com)") {
		return &ldap.SearchResult{Entries: []*ldap.Entry{john}}, nil
	}
	return &ldap.SearchResult{}, nil
}

func TestImplicitUPN(t *testing.T) {
	for _, typed := range []string{"jdoe", `CORP\jdoe`, "jdoe@corp.local", "JDoe@CORP.LOCAL", "jdoe@corp.com"} {
		f := &implicitUPNDC{}
		l, _ := NewLDAP(config.Auth{LDAPURLs: []string{"ldaps://dc1:636"}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "SANset Users"})
		l.dial = func(context.Context, string) (conn, error) { return f, nil }
		if name, err := l.Check(context.Background(), typed, "pw"); err != nil || name != "John Doe" {
			t.Errorf("%q: %q %v (searches %v)", typed, name, err, f.searches)
		}
	}
	// Another suffix is never matched by sAMAccountName (a forest can hold
	// another jdoe in another domain).
	lg, _ := parseLogin("jdoe@child.corp.local", "corp.local")
	if strings.Contains(lg.filter, "sAMAccountName") {
		t.Errorf("filter %s", lg.filter)
	}
}

// accountDC refuses every bind with AD's account-state sub-code.
type accountDC struct {
	fakeDC
	data string
}

func (f *accountDC) Bind(user, pw string) error {
	f.binds = append(f.binds, user)
	return ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("80090308: LdapErr: DSID-0C09044E, comment: AcceptSecurityContext error, data "+f.data+", v4563\x00"))
}

func TestAccountState(t *testing.T) {
	for _, tc := range []struct {
		data    string
		bad     bool
		contain string
	}{
		{"52e", true, ""},
		{"525", true, ""}, // no such user: same as a wrong password
		{"775", false, "locked"},
		{"532", false, "expired"},
		{"773", false, "change your password"},
		{"533", false, "disabled"},
		{"701", false, "expired"},
	} {
		f := &accountDC{data: tc.data}
		l, _ := NewLDAP(config.Auth{LDAPURLs: []string{"ldaps://dc1:636", "ldaps://dc2:636"}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "SANset Users"})
		l.dial = func(context.Context, string) (conn, error) { return f, nil }
		_, err := l.Check(context.Background(), "alice", "pw")
		var ae *AccountError
		if tc.bad {
			if !errors.Is(err, ErrBadCredentials) {
				t.Errorf("data %s: %v", tc.data, err)
			}
		} else if !errors.As(err, &ae) || !strings.Contains(ae.Error(), tc.contain) {
			t.Errorf("data %s: %v", tc.data, err)
		}
		if len(f.binds) != 1 {
			t.Errorf("data %s: %d binds, want 1", tc.data, len(f.binds))
		}
	}
}

// TestGroupWindowsForm: api.auth.group written as Windows shows it
// ("CORP\SANset Users") is looked up by its name.
func TestGroupWindowsForm(t *testing.T) {
	for _, g := range []string{`CORP\SANset Users`, ` SANset Users `} {
		f := &fakeDC{groups: 1}
		if _, err := checker(f, g).Check(context.Background(), "alice", "pw"); err != nil {
			t.Errorf("%q: %v (searches %v)", g, err, f.searches)
		}
		if !strings.Contains(f.searches[0], "(cn=SANset Users)") {
			t.Errorf("%q: group search %s", g, f.searches[0])
		}
	}
}

// After a rotation the pods disagree for up to ~90 s: a pod that saw the new
// key signs with the old one for keyGrace and verifies both for 2*keyGrace.
func TestKeyRotationOverlap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "key")
	write := func(c string, at time.Time) {
		os.WriteFile(p, []byte(strings.Repeat(c, 40)), 0o600)
		os.Chtimes(p, at, at)
	}
	t0 := time.Unix(1_800_000_000, 0)
	write("a", t0)
	now := t0
	mk := func() *Sessions {
		s, err := NewSessions(p, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return now }
		return s
	}
	podOld, podNew := mk(), mk() // two pods, both on key a
	old, _ := podOld.Issue("alice", "Alice")
	write("b", t0.Add(time.Second))
	podNew.mu.Lock()
	podNew.checked = time.Time{}
	podNew.mu.Unlock()
	if _, ok := podNew.Parse(old); !ok {
		t.Error("new pod refuses a cookie signed before the rotation")
	}
	// A fresh login on the new pod must be accepted by the pod that has not
	// looked at the file yet (it still holds key a).
	fresh, _ := podNew.Issue("bob", "Bob")
	podOld.mu.Lock()
	podOld.checked = time.Now() // not due: the 30 s check has not come
	podOld.mu.Unlock()
	if _, ok := podOld.Parse(fresh); !ok {
		t.Error("fresh login bounces on the pod that is behind")
	}
	// The pod that is behind catches up on the first cookie it cannot read,
	// and from then on both pods agree on key b.
	podOld.mu.Lock()
	podOld.checked = time.Time{}
	podOld.mu.Unlock()
	now = t0.Add(keyGrace + time.Minute) // past the signing grace: new cookies use key b
	late, _ := podNew.Issue("carol", "Carol")
	if _, ok := podOld.Parse(late); !ok {
		t.Error("pod that is behind did not catch up")
	}
	if _, ok := podNew.Parse(old); !ok {
		t.Error("old cookie ended before the overlap did")
	}
	now = t0.Add(2*keyGrace + time.Minute)
	if _, ok := podNew.Parse(old); ok {
		t.Error("old key still accepted after the overlap")
	}
	if _, ok := podNew.Parse(late); !ok {
		t.Error("new key cookie refused")
	}
}

// collisionDC: account "first" has the UPN jdoe@corp.local, account "jdoe" has
// the sAMAccountName jdoe. AD binds jdoe@corp.local as the UPN match (first).
type collisionDC struct {
	fakeDC
	inGroup map[string]bool // DN -> member of SANset Users
}

var (
	accFirst = ldap.NewEntry("CN=First,DC=corp,DC=local", map[string][]string{"displayName": {"First Person"}, "sAMAccountName": {"first"}, "userPrincipalName": {"jdoe@corp.local"}})
	accJdoe  = ldap.NewEntry("CN=Jdoe,DC=corp,DC=local", map[string][]string{"displayName": {"John Doe"}, "sAMAccountName": {"jdoe"}, "userPrincipalName": {"jdoe@corp.com"}})
)

func (f *collisionDC) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	f.searches = append(f.searches, r.Filter)
	if strings.Contains(r.Filter, "objectClass=group") {
		return &ldap.SearchResult{Entries: []*ldap.Entry{ldap.NewEntry("CN=SANset Users,OU=Groups,DC=corp,DC=local", nil)}}, nil
	}
	memb := strings.Contains(r.Filter, "memberOf")
	if r.Scope == ldap.ScopeBaseObject {
		if memb && f.inGroup[r.BaseDN] {
			for _, e := range []*ldap.Entry{accFirst, accJdoe} {
				if e.DN == r.BaseDN {
					return &ldap.SearchResult{Entries: []*ldap.Entry{e}}, nil
				}
			}
		}
		return &ldap.SearchResult{}, nil
	}
	var out []*ldap.Entry
	for _, e := range []*ldap.Entry{accFirst, accJdoe} {
		fl := strings.ToLower(r.Filter)
		if (strings.Contains(fl, "(userprincipalname="+strings.ToLower(e.GetAttributeValue("userPrincipalName"))+")") ||
			strings.Contains(fl, "(samaccountname="+strings.ToLower(e.GetAttributeValue("sAMAccountName"))+")")) && (!memb || f.inGroup[e.DN]) {
			out = append(out, e)
		}
	}
	return &ldap.SearchResult{Entries: out}, nil
}

// The groups checked are the groups of the account that was bound, never of
// another account that matches the same typed name.
func TestBoundIdentityGroups(t *testing.T) {
	for _, tc := range []struct {
		name    string
		inGroup map[string]bool
		want    string // display name; "" = refused
	}{
		{"bound account not in group, the other is", map[string]bool{accJdoe.DN: true}, ""},
		{"bound account in group", map[string]bool{accFirst.DN: true}, "First Person"},
		{"both in group", map[string]bool{accFirst.DN: true, accJdoe.DN: true}, "First Person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &collisionDC{inGroup: tc.inGroup}
			l, _ := NewLDAP(config.Auth{LDAPURLs: []string{"ldaps://dc1:636"}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "SANset Users"})
			l.dial = func(context.Context, string) (conn, error) { return f, nil }
			name, err := l.Check(context.Background(), "jdoe@corp.local", "pw")
			if tc.want == "" && !errors.Is(err, ErrNotInGroup) || tc.want != "" && (err != nil || name != tc.want) {
				t.Errorf("%q %v", name, err)
			}
		})
	}
}

// One account, every way to type it: one lockout key, so retries under other
// spellings cannot reach AD more often than the configured tries.
func TestLockKeyCanonical(t *testing.T) {
	for _, in := range []string{"jdoe", "JDOE", "JDoe", `CORP\jdoe`, `corp\JDoe`, "jdoe@corp.local", "JDoe@CORP.LOCAL", "jdoe@corp.com", "  jdoe ", `CORP\jdoe@corp.local`} {
		if got := LockKey(in); got != "jdoe" {
			t.Errorf("LockKey(%q) = %q", in, got)
		}
	}
	h := &Handler{MaxFailures: 1}
	if ok, _ := h.Attempt("jdoe", "1.1.1.1"); !ok {
		t.Fatal("first try refused")
	}
	for _, in := range []string{`CORP\jdoe`, "jdoe@corp.local", "JDOE"} {
		if ok, _ := h.Attempt(in, "1.1.1.2"); ok {
			t.Errorf("%q reached AD past the limit", in)
		}
	}
}

// hangDC takes the bind and then never answers a search (the client's own
// timeout turns that into a network error).
type hangDC struct{ fakeDC }

func (f *hangDC) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	f.searches = append(f.searches, r.Filter)
	return nil, ldap.NewError(ldap.ErrorNetwork, errors.New("ldap: connection timed out"))
}

func TestSearchHangFailsOver(t *testing.T) {
	good := &fakeDC{groups: 1}
	hang := &hangDC{}
	var dc2 int
	l, _ := NewLDAP(config.Auth{LDAPURLs: []string{"ldaps://dc1:636", "ldaps://dc2:636"}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "SANset Users"})
	l.dial = func(ctx context.Context, url string) (conn, error) {
		if url == "ldaps://dc1:636" {
			return hang, nil
		}
		dc2++
		return good, nil
	}
	for i := 0; i < 2; i++ {
		if name, err := l.Check(context.Background(), "alice", "pw"); err != nil || name != "Alice Levi" {
			t.Fatalf("sign-in %d: %q %v", i, name, err)
		}
	}
	// The second sign-in starts at dc2: dc1 is sick.
	if len(hang.binds) != 1 || dc2 != 2 {
		t.Errorf("dc1 binds %d (want 1), dc2 dials %d (want 2)", len(hang.binds), dc2)
	}
	// Every DC hanging is an error, not a refusal or a loop.
	l.dial = func(context.Context, string) (conn, error) { return &hangDC{}, nil }
	if _, err := l.Check(context.Background(), "alice", "pw"); err == nil || errors.Is(err, ErrNotInGroup) || errors.Is(err, ErrBadCredentials) {
		t.Errorf("all DCs hang: %v", err)
	}
}

func TestClientIP(t *testing.T) {
	h := &Handler{}
	if err := h.Configure(config.Auth{TrustedProxies: []string{"10.0.0.0/8", "192.168.1.5"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, peer, xff, want string }{
		{"no proxy: header ignored", "203.0.113.9:1", "1.2.3.4", "203.0.113.9"},
		{"untrusted peer cannot choose its address", "203.0.113.9:1", "10.0.0.1, 1.2.3.4", "203.0.113.9"},
		{"trusted proxy: client from the header", "10.1.2.3:1", "198.51.100.7", "198.51.100.7"},
		{"client-written left part is ignored", "10.1.2.3:1", "6.6.6.6, 198.51.100.7", "198.51.100.7"},
		{"proxy chain walked from the right", "10.1.2.3:1", "198.51.100.7, 10.9.9.9", "198.51.100.7"},
		{"single trusted IP", "192.168.1.5:1", "198.51.100.8", "198.51.100.8"},
		{"trusted proxy, no header", "10.1.2.3:1", "", ""},
		{"trusted proxy, garbage header", "10.1.2.3:1", "unknown", ""},
		{"ipv6 mapped", "[::ffff:10.1.2.3]:1", "2001:db8::1", "2001:db8::1"},
	} {
		r := httptest.NewRequest("POST", "/api/login", nil)
		r.RemoteAddr = tc.peer
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := h.ClientIP(r); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if err := h.Configure(config.Auth{TrustedProxies: []string{"nonsense"}}); err == nil {
		t.Error("bad trusted_proxies accepted")
	}
	// No client address known: the per-address count is skipped, so a proxy
	// that sends no header cannot lock the whole site out.
	h2 := &Handler{MaxFailures: 1000, MaxFailuresPerIP: 2}
	for i := 0; i < 5; i++ {
		if ok, _ := h2.Attempt(fmt.Sprintf("u%d", i), ""); !ok {
			t.Fatalf("try %d refused with no client address", i)
		}
	}
	h2.Attempt("x1", "9.9.9.9")
	h2.Attempt("x2", "9.9.9.9")
	if ok, _ := h2.Attempt("x3", "9.9.9.9"); ok {
		t.Error("per-address limit not applied")
	}
}

// Three accounts with one UPN: AD stops the membership search at the size
// limit with an error. That is "ambiguous, not allowed", not a directory failure.
type dupUPNDC struct{ fakeDC }

func (f *dupUPNDC) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	if strings.Contains(r.Filter, "objectClass=user") && strings.Contains(r.Filter, "memberOf") {
		return &ldap.SearchResult{}, ldap.NewError(ldap.LDAPResultSizeLimitExceeded, errors.New("size limit exceeded"))
	}
	return f.fakeDC.Search(r)
}

func TestDuplicateUPNIsNotADirectoryError(t *testing.T) {
	l := checker(nil, "SANset Users")
	l.dial = func(context.Context, string) (conn, error) { return &dupUPNDC{fakeDC{groups: 1}}, nil }
	_, err := l.Check(context.Background(), "alice@other.com", "pw")
	if !errors.Is(err, ErrNotInGroup) {
		t.Errorf("err = %v, want ErrNotInGroup", err)
	}
}
