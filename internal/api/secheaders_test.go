package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Every answer (UI page, API, refused sign-in) carries the browser security
// headers, and the CSP allows nothing from another origin.
func TestSecurityHeaders(t *testing.T) {
	_, h, _ := authServer(t)
	for _, path := range []string{"/", "/vms/vc1/x", "/api/summary", "/api/me", "/healthz"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		got := rec.Header()
		csp := got.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "script-src 'self';", "frame-ancestors 'none'", "object-src 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %q", path, csp, want)
			}
		}
		if strings.Contains(csp, "http") || strings.Contains(csp, "*") || strings.Contains(csp, "unsafe-eval") {
			t.Errorf("%s: CSP allows another origin or eval: %q", path, csp)
		}
		if strings.Contains(strings.SplitN(strings.SplitN(csp, "script-src", 2)[1], ";", 2)[0], "unsafe-inline") {
			t.Errorf("%s: inline scripts allowed", path)
		}
		// No inline styles either (a <style> or style="" injected into a page
		// could restyle it to mislead); React's style props go through the CSSOM.
		if strings.Contains(csp, "unsafe-inline") {
			t.Errorf("%s: inline styles or scripts allowed: %q", path, csp)
		}
		if !strings.Contains(csp, "style-src 'self';") {
			t.Errorf("%s: style-src is not 'self' only: %q", path, csp)
		}
		for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "same-origin"} {
			if got.Get(k) != v {
				t.Errorf("%s: %s = %q, want %q", path, k, got.Get(k), v)
			}
		}
	}
}
