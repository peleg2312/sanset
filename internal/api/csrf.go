package api

import (
	"net/http"
	"strings"
)

// sameOrigin refuses changes to /api/ sent by another site's page. The
// session cookie is SameSite=Strict, but "site" is the registrable domain:
// a page on any other intranet host (grafana.corp.local next to
// sanset.corp.local) is the same site and its form posts would carry the
// cookie. The UI is served from the API's own origin, so a write must be
// same-origin (Sec-Fetch-Site, sent by every browser the site uses) and, with
// a body, of a type a cross-origin page cannot send without a CORS preflight
// (which SANset never answers).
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
		if !safeBody(r) {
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
	errSendJSON      = apiError("send JSON (Content-Type: application/json); forms are refused")
)

// safeBody: a body another origin's page cannot send without a CORS
// preflight. Forms send urlencoded, multipart or text/plain, and a fetch with
// a Blob may send no type at all; JSON (the UI) and octet-stream (the upgrade
// upload) need a preflight. No body at all is fine (logout, a sample run).
func safeBody(r *http.Request) bool {
	mt, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	switch strings.ToLower(strings.TrimSpace(mt)) {
	case "":
		return r.ContentLength == 0
	case "application/x-www-form-urlencoded", "multipart/form-data", "text/plain":
		return false
	}
	return true
}

// contentSecurityPolicy lets the UI load only its own files: no inline or
// foreign script or style, no framing (clickjacking), no plugins. React's
// style props are set through the CSSOM (element.style), which CSP allows;
// a style="" attribute in markup or a <style> element is refused. Every
// route, dialog and fold-out was driven under it with no violation (bug hunt
// round 4). Images may be data: (CSS icons) or blob:.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; worker-src 'self'; object-src 'none'; " +
	"base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// secHeaders sets the browser security headers on every answer.
func secHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}
