package sim

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// OpenShift OAuth (user name + password sign-in, docs/openshift.md). The fake
// always serves /.well-known/oauth-authorization-server and /oauth/authorize
// (Basic auth, 302 with #access_token=...&expires_in=...). A bearer token it
// issued ("sha256~sim...") is checked on every API call; any other bearer
// (a service account token) is accepted as before.
const (
	// FaultOCPOAuthExpiry: tokens live 3 seconds (the API answers 401 after
	// that), so the collector must renew them and sign in again on a 401.
	FaultOCPOAuthExpiry = "ocp-oauth-expiry"
	// FaultOCPOAuthBadPassword: the OAuth server refuses every sign-in with
	// 401 (a wrong or expired password). OAuthRefused counts them: what the
	// site's AD lockout counts.
	FaultOCPOAuthBadPassword = "ocp-oauth-bad-password"
)

func init() { FaultModes = append(FaultModes, FaultOCPOAuthExpiry, FaultOCPOAuthBadPassword) }

// OAuthRefused counts the sign-ins ocp-oauth-bad-password refused; OAuthIssued the tokens given.
var OAuthRefused, OAuthIssued atomic.Int64

// ocpOAuth wraps the cluster's mux with the OAuth endpoints and the token check.
func (e *Estate) ocpOAuth(idx int, api http.Handler) http.Handler {
	var mu sync.Mutex
	tokens := map[string]time.Time{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := "http://" + r.Host
		if r.TLS != nil {
			host = "https://" + r.Host
		}
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			writeJSON(w, map[string]any{"issuer": host, "authorization_endpoint": host + "/oauth/authorize", "token_endpoint": host + "/oauth/token"})
			return
		case "/oauth/authorize":
			u, p, ok := r.BasicAuth()
			if !ok || u == "" || p == "" || e.Fault(FaultOCPOAuthBadPassword) || r.Header.Get("X-CSRF-Token") == "" || r.URL.Query().Get("client_id") != "openshift-challenging-client" {
				if ok && e.Fault(FaultOCPOAuthBadPassword) {
					OAuthRefused.Add(1)
				}
				w.Header().Set("WWW-Authenticate", `Basic realm="openshift"`)
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			ttl := 24 * time.Hour
			if e.Fault(FaultOCPOAuthExpiry) {
				ttl = 3 * time.Second
			}
			n := OAuthIssued.Add(1)
			tok := fmt.Sprintf("sha256~sim%d-%d", idx, n)
			mu.Lock()
			tokens[tok] = time.Now().Add(ttl)
			mu.Unlock()
			w.Header().Set("Location", fmt.Sprintf("%s/oauth/token/implicit#access_token=%s&expires_in=%d&scope=user%%3Afull&token_type=Bearer", host, tok, int(ttl/time.Second)))
			w.WriteHeader(http.StatusFound)
			return
		}
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer sha256~sim"); ok {
			mu.Lock()
			end, known := tokens["sha256~sim"+tok]
			mu.Unlock()
			if !known || time.Now().After(end) {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
		}
		api.ServeHTTP(w, r)
	})
}
