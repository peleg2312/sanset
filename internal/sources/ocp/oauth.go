package ocp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

// Sign-in with a user name and password goes through the cluster's OAuth
// server (the challenging client, as `oc login -u` does): GET the authorize
// URL with Basic auth and X-CSRF-Token; the answer is a 302 whose Location
// fragment holds access_token and expires_in. The token is the bearer for the
// API server (and the Thanos querier). See docs/openshift.md.
const (
	oauthClient   = "openshift-challenging-client"
	defaultExpiry = 24 * time.Hour
	// refreshAt is the part of the token's life after which it is signed in
	// again, before it ends.
	refreshAt = 0.8
	// reloginGap: a 401 from the API makes one new sign-in, but not within
	// this long after the last one (a token the API refuses at once would
	// otherwise sign in on every call).
	reloginGap = 30 * time.Second
)

// oauthSession holds the token of one source. Safe for concurrent use.
type oauthSession struct {
	src     config.Source
	hc      *http.Client // the OAuth route: no redirect following, OAuth CA
	disc    *http.Client // the API server (discovery)
	now     func() time.Time
	refused time.Duration // how long a refused password is not sent again

	mu       sync.Mutex
	authz    string // authorize endpoint (discovered or oauth_url)
	tok      string
	renew    time.Time // sign in again from here
	end      time.Time // the token's end
	last     time.Time // last sign-in
	bad      [32]byte  // credentials the OAuth server refused (hash)
	badUntil time.Time
	badAt    time.Time
	badErr   error // the refusal itself, handed back to the retries of the same call
}

func newOAuthSession(src config.Source, oauthRT, apiRT http.RoundTripper) *oauthSession {
	c := func(rt http.RoundTripper) *http.Client {
		return &http.Client{Transport: rt, Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &oauthSession{src: src, now: time.Now, refused: httpx.AuthPause, hc: c(oauthRT), disc: c(apiRT)}
}

// token returns a live token, signing in when there is none or it is due.
func (o *oauthSession) token(ctx context.Context) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.tok != "" && o.now().Before(o.renew) {
		return o.tok, nil
	}
	return o.signInLocked(ctx)
}

// invalidate drops tok after the API refused it and says whether a new
// sign-in is allowed now (the token was still the current one and the last
// sign-in is not just made).
func (o *oauthSession) invalidate(tok string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.tok != tok || o.now().Sub(o.last) < reloginGap {
		return false
	}
	o.tok = ""
	return true
}

// SignIn forces a sign-in (the probe's "sign-in" step).
func (o *oauthSession) signIn(ctx context.Context) (end time.Time, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, err = o.signInLocked(ctx); err != nil {
		return time.Time{}, err
	}
	return o.end, nil
}

func (o *oauthSession) signInLocked(ctx context.Context) (string, error) {
	user := o.src.Username
	pw, err := o.src.Password()
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(user + "\x00" + pw))
	now := o.now()
	if key == o.bad && now.Before(o.badUntil) { // the same password again would count towards the AD lockout
		if now.Sub(o.badAt) < 10*time.Second && o.badErr != nil {
			return "", o.badErr // the call's own retries: say why, not "paused"
		}
		return "", &httpx.AuthPausedError{Method: http.MethodGet, Path: "/oauth/authorize", Until: o.badUntil}
	}
	if o.authz == "" {
		if o.src.OCP.OAuthURL != "" {
			o.authz = o.src.OCP.OAuthURL
		} else if o.authz, err = o.discover(ctx); err != nil {
			// No discovery document (404/405/501, a redirect, a web page:
			// hosted control planes, external OIDC, a proxy). The OAuth
			// route of a standard cluster is oauth-openshift.apps.<domain>.
			d := derivedAuthorize(o.src.URL)
			if d == "" || !missingOrRefused(err) {
				return "", err
			}
			slog.Warn("OpenShift OAuth discovery failed; trying the standard OAuth route", "source", o.src.Name, "route", d, "why", httpx.Why(err),
				"fix", "set openshift.oauth_url if the sign-in fails")
			o.authz = d
		}
	}
	q := url.Values{"client_id": {oauthClient}, "response_type": {"token"}}
	u := o.authz + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(user, pw)
	req.Header.Set("X-CSRF-Token", "1")
	resp, err := o.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("sign-in at %s: %w", o.authz, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode == http.StatusUnauthorized {
		o.bad, o.badUntil, o.badAt = key, now.Add(o.refused), now
		msg := strings.TrimSpace(string(body))
		o.badErr = &httpx.StatusError{Method: http.MethodGet, Path: "/oauth/authorize", Code: resp.StatusCode, Body: msg}
		slog.Error("OpenShift OAuth refused the user name or password (HTTP 401): sign-in paused so the account is not locked out",
			"source", o.src.Name, "user", user, "until", o.badUntil.Format(time.RFC3339),
			"fix", "correct the password in the source's Secret: SANset uses it at once")
		return "", o.badErr
	}
	if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther {
		return "", &httpx.StatusError{Method: http.MethodGet, Path: "/oauth/authorize", Code: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	tok, ttl, err := parseGrant(resp.Header.Get("Location"))
	if err != nil {
		return "", err
	}
	o.tok, o.last, o.end = tok, now, now.Add(ttl)
	o.renew = now.Add(time.Duration(float64(ttl) * refreshAt))
	return tok, nil
}

// parseGrant reads access_token and expires_in from the fragment of the
// redirect's Location.
func parseGrant(loc string) (tok string, ttl time.Duration, err error) {
	u, err := url.Parse(loc)
	if err != nil || u.Fragment == "" {
		return "", 0, fmt.Errorf("OAuth sign-in: the redirect has no token in it (Location %q): check the user can sign in with the challenging client", clip(loc))
	}
	f, err := url.ParseQuery(u.Fragment)
	if err != nil || f.Get("access_token") == "" {
		return "", 0, fmt.Errorf("OAuth sign-in: no access_token in the redirect (%s)", clip(f.Get("error_description")))
	}
	ttl = defaultExpiry
	if n, err := strconv.Atoi(f.Get("expires_in")); err == nil && n > 0 {
		ttl = time.Duration(n) * time.Second
	}
	return f.Get("access_token"), ttl, nil
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// discover reads the OAuth server's authorize URL from the API server.
func (o *oauthSession) discover(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.src.URL+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := o.disc.Do(req)
	if err != nil {
		return "", fmt.Errorf("OAuth discovery: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return "", &httpx.StatusError{Method: http.MethodGet, Path: "/.well-known/oauth-authorization-server", Code: resp.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	var md struct {
		Issuer string `json:"issuer"`
		Authz  string `json:"authorization_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&md); err != nil {
		var se *json.SyntaxError
		if errors.As(err, &se) && strings.Contains(err.Error(), "'<'") {
			// A login page or proxy page, not the API server's JSON.
			return "", fmt.Errorf("OAuth discovery: %w: %w", err, httpx.ErrHTMLAnswer)
		}
		return "", fmt.Errorf("OAuth discovery: %w", err)
	}
	switch {
	case md.Authz != "":
		return md.Authz, nil
	case md.Issuer != "":
		return strings.TrimRight(md.Issuer, "/") + "/oauth/authorize", nil
	}
	return "", fmt.Errorf("OAuth discovery: the answer has no authorization_endpoint or issuer: set openshift.oauth_url")
}

// authRT puts the session's token on every request and, when the server
// answers 401, signs in once more and sends the call again (GET only).
type authRT struct {
	next http.RoundTripper
	o    *oauthSession
}

func (a *authRT) RoundTrip(r *http.Request) (*http.Response, error) {
	tok, err := a.o.token(r.Context())
	if err != nil {
		return nil, err
	}
	resp, err := a.next.RoundTrip(withBearer(r, tok))
	if err != nil || resp.StatusCode != http.StatusUnauthorized || (r.Body != nil && r.Body != http.NoBody) || !a.o.invalidate(tok) {
		return resp, err
	}
	tok2, err2 := a.o.token(r.Context())
	if err2 != nil {
		return resp, nil // the API's own 401 is the answer; the sign-in problem is logged and shown at the next call
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	return a.next.RoundTrip(withBearer(r, tok2))
}

func withBearer(r *http.Request, tok string) *http.Request {
	c := r.Clone(r.Context())
	c.Header.Set("Authorization", "Bearer "+tok)
	return c
}

// derivedAuthorize is the authorize URL of the standard OAuth route for an API
// URL https://api.<domain>:6443: https://oauth-openshift.apps.<domain>/oauth/authorize.
// "" when the host does not start with "api.".
func derivedAuthorize(apiURL string) string {
	u, err := url.Parse(apiURL)
	if err != nil || !strings.HasPrefix(u.Hostname(), "api.") {
		return ""
	}
	return "https://oauth-openshift.apps." + strings.TrimPrefix(u.Hostname(), "api.") + "/oauth/authorize"
}
