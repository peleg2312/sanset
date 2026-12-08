package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/peleg2312/sanset/internal/auth"
	"github.com/peleg2312/sanset/internal/config"
)

type okChecker struct{}

func (okChecker) Check(context.Context, string, string) (string, error) { return "x", nil }

// routePatterns reads every route this package registers from its source,
// so a route added later is checked too.
func routePatterns(t *testing.T) []string {
	t.Helper()
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`mux\.HandleFunc\("([A-Z]+ /[^"]*)"`)
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			out = append(out, m[1])
		}
	}
	if len(out) < 50 {
		t.Fatalf("found only %d routes: the pattern no longer matches server.go", len(out))
	}
	return out
}

var pathVar = regexp.MustCompile(`\{[^}]+\}`)

func authServer(t *testing.T) (*Server, http.Handler, *auth.Sessions) {
	t.Helper()
	key := filepath.Join(t.TempDir(), "session-key")
	os.WriteFile(key, []byte("0123456789abcdef0123456789abcdef!!"), 0o600)
	sess, err := auth.NewSessions(key, 3600e9)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := settingsServer(t, config.EditorsAdmins)
	s.Snaps = &Snapshots{}
	s.Auth = &auth.Handler{Check: okChecker{}, Sessions: sess}
	s.UI = fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}
	s.MCP = &MCPConfig{TokensFile: filepath.Join(t.TempDir(), "none")}
	return s, s.Handler(), sess
}

func TestEveryAPIRouteNeedsSignIn(t *testing.T) {
	_, h, _ := authServer(t)
	open := map[string]bool{"/api/login": true, "/api/logout": true, "/api/me": true}
	var outside []string
	for _, p := range routePatterns(t) {
		method, path, _ := strings.Cut(p, " ")
		if path == "/api/login" || path == "/api/logout" || path == "/api/me" {
			continue
		}
		url := pathVar.ReplaceAllString(path, "x")
		if !strings.HasPrefix(path, "/api/") {
			outside = append(outside, path)
			continue
		}
		req := httptest.NewRequest(method, url, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if path == auth.WebhookPath {
			// Grafana's webhook carries its own token, not a session: refused without it.
			if rec.Code == http.StatusOK {
				t.Errorf("%s %s without its token: 200", method, url)
			}
			continue
		}
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a session: %d, want 401", method, url, rec.Code)
		}
		if open[path] {
			t.Errorf("%s is listed as open", path)
		}
	}
	// Outside /api/ only these may exist (and the UI files): health, metrics (docs/signin.md "Open").
	slices.Sort(outside)
	outside = slices.Compact(outside)
	if want := []string{"/healthz", "/metrics", "/readyz"}; !slices.Equal(outside, want) {
		t.Errorf("routes outside /api/ (no sign-in): %v, want %v; put new routes under /api/", outside, want)
	}
	// /mcp has its own tokens.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/mcp", strings.NewReader(`{}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("/mcp without a token: %d", rec.Code)
	}
	// Path tricks reach the guard too.
	for _, p := range []string{"/api/login/../settings", "/api//settings", "/api/me/../settings"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code == http.StatusOK {
			t.Errorf("%s: 200 without a session", p)
		}
	}
}

func TestSettingsWritesNeedAdminAndSameOrigin(t *testing.T) {
	_, h, sess := authServer(t)
	user, _ := sess.IssueRole("dana", "Dana", false)
	admin, _ := sess.IssueRole("gilad", "Gilad", true)
	do := func(method, path, cookie, ctype, site, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: cookie})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	// A signed-in user who is not an admin cannot change or test anything.
	for _, p := range routePatterns(t) {
		method, path, _ := strings.Cut(p, " ")
		if method == "GET" || !strings.HasPrefix(path, "/api/settings") {
			continue
		}
		url := pathVar.ReplaceAllString(path, "thresholds")
		if got := do(method, url, user, "application/json", "same-origin", `{"version":"","value":{}}`); got != http.StatusForbidden {
			t.Errorf("non-admin %s %s: %d, want 403", method, url, got)
		}
	}
	// Another intranet site (same site, other origin) cannot post with the admin's cookie.
	for _, tc := range []struct {
		name, method, path, ctype, site string
		want                            int
	}{
		{"form post from a sibling site", "POST", "/api/settings/metrics/test", "text/plain", "same-site", 403},
		{"form post, old browser (no Sec-Fetch)", "POST", "/api/settings/metrics/test", "text/plain", "", 415},
		{"form post to the assistant", "POST", "/api/ai/ask", "application/x-www-form-urlencoded", "", 415},
		{"cross-site delete", "DELETE", "/api/settings/thresholds?version=x", "", "cross-site", 403},
		{"multipart form", "POST", "/api/settings/metrics/test", "multipart/form-data; boundary=x", "", 415},
		{"a typeless blob", "POST", "/api/settings/metrics/test", "", "", 415},
		{"the UI itself", "POST", "/api/settings/metrics/test", "application/json; charset=utf-8", "same-origin", 200},
	} {
		if got := do(tc.method, tc.path, admin, tc.ctype, tc.site, `{"live":{}}`); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}
