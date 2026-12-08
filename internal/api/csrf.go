package api

import (
	"net/http"
	"strings"
)

// sameOrigin refuses changes to /api/ sent by another site's page. The
// session cookie is SameSite=Strict, but "site" is the registrable domain:
// a page on any other intranet host (grafana.corp.local next to
// sanset.corp.local) is the same site and its form posts would carry the
// cookie. The UI is served from the API's own origin and always sends JSON,
// so a write must be same-origin (Sec-Fetch-Site, sent by every browser the
// site uses) and, with a body, JSON (a cross-origin form cannot send that
// without a CORS preflight, which SANset never answers).
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r) // /mcp has its own bearer tokens, no cookie
			return
		}
		switch r.Header.Get("Sec-Fetch-Site") {
		case "cross-site", "same-site":
			writeErr(w, http.StatusForbidden, errForeignOrigin)
			return
		}
		if r.Method != http.MethodDelete && r.URL.Path != "/api/logout" && !isJSON(r.Header.Get("Content-Type")) {
			writeErr(w, http.StatusUnsupportedMediaType, errSendJSON)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type apiError string

func (e apiError) Error() string { return string(e) }

const (
	errForeignOrigin = apiError("refused: this request came from another web site")
	errSendJSON      = apiError("send JSON (Content-Type: application/json)")
)

func isJSON(ct string) bool {
	mt, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(mt), "application/json")
}
