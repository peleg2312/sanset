// Package vast reads a VAST Data cluster through its VMS REST API: hourly
// inventory (cluster, CNodes, DNodes, tenants, views, quotas, block volumes,
// block hosts and their mappings) and, every interval, the cluster's
// analytics (cluster, CNode, view and volume latency, IOPS and MB/s) from
// /monitors/ad_hoc_query. GET only, plus the POST that signs in.
//
// Nothing has to be configured beyond the address and a read-only account:
// the API version (/api/latest, /api/v7 ... /api/v1, /api), the sign-in
// (API token, JWT token from /token/, or basic auth), field names that moved
// between releases and the analytics metric names are all found on their
// own and remembered (docs/vendor/vast.md).
package vast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sched"
)

// bases are the API roots tried, newest first. VMS 5.x serves /api/latest and
// /api/vN; 4.x and older only /api. The first that answers clusters/ is kept.
var bases = []string{"/api/latest", "/api/v7", "/api/v6", "/api/v5", "/api/v4", "/api/v3", "/api/v2", "/api/v1", "/api"}

// Sign-in modes.
const (
	modeAPIToken = "api-token" // Authorization: Api-Token <token> (VMS 5.1+ API tokens)
	modeBearer   = "bearer"    // JWT from POST <base>/token/ (VMS 4.x+), or a token pasted as Bearer
	modeBasic    = "basic"     // user name and password on every call (any version)
)

// Client talks to one VMS.
type Client struct {
	src  config.Source
	http *httpx.Client

	mu      sync.Mutex
	base    string // the API root that answered ("" = not found yet)
	mode    string // "" = not signed in
	token   string
	refresh string
	// noFields: the server refused the fields= selection once (400): asked without it.
	noFields bool
	clock    func() time.Time
	// lastFind is when a 404 last made the client look for the API root
	// again (at most once an hour: a collection some version lacks also 404s).
	lastFind time.Time
}

// New builds a client. transport is nil outside tests.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	c := &Client{src: src}
	var posts, auths []string
	for _, b := range bases {
		posts = append(posts, b+"/token/", b+"/token/refresh/")
		auths = append(auths, b+"/token/")
	}
	var err error
	c.http, err = httpx.New(httpx.Options{
		ResponseHeaderTimeout: src.Deadline(),
		NoTimeoutRetry:        true, // a heavy analytics query that timed out is split, not asked again
		BaseURL:               src.URL,
		CAFile:                src.CAFile,
		TLSServerName:         src.TLSServerName,
		InsecureSkipVerify:    src.InsecureSkipVerify,
		LegacyTLS:             src.TLSLegacy,
		Budget:                sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:                src.Type, Instance: src.Name,
		Retries:       src.Budget.RetryCount(),
		PostAllowlist: posts,
		Auth:          c.auth,
		Transport:     transport,
		// A refused sign-in is not sent again for httpx.AuthPause: VMS locks
		// a local user after a few bad passwords.
		AuthPaths: auths,
	})
	return c, err
}

// apiToken is the token SANset signs in with when the source has no user
// name: token_file / token_env, else the password fields.
func (c *Client) apiToken() (string, error) {
	if c.src.TokenFile != "" || c.src.TokenEnv != "" {
		return c.src.Token()
	}
	return c.src.Password()
}

func (c *Client) auth(r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/token/") {
		return // the sign-in itself carries the password in its body
	}
	c.mu.Lock()
	mode, tok := c.mode, c.token
	c.mu.Unlock()
	switch mode {
	case modeAPIToken:
		r.Header.Set("Authorization", "Api-Token "+tok)
	case modeBearer:
		r.Header.Set("Authorization", "Bearer "+tok)
	case modeBasic:
		pw, _ := c.src.Password()
		r.SetBasicAuth(c.src.Username, pw)
	}
}

func (c *Client) set(mode, tok, refresh string) {
	c.mu.Lock()
	c.mode, c.token, c.refresh = mode, tok, refresh
	c.mu.Unlock()
}

// Base is the API root in use ("" before the first call).
func (c *Client) Base() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.base
}

// Mode is the sign-in in use.
func (c *Client) Mode() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode
}

// login signs in against base. With no user name the secret is an API token
// (Api-Token, then Bearer for a pasted JWT). With one: the JWT token call,
// and basic auth where the version has none (404/405) or refuses it.
func (c *Client) login(ctx context.Context, base string) error {
	if c.src.Username == "" {
		tok, err := c.apiToken()
		if err != nil {
			return err
		}
		c.set(modeAPIToken, tok, "")
		return nil
	}
	pw, err := c.src.Password()
	if err != nil {
		return err
	}
	var out struct {
		Access  string `json:"access"`
		Refresh string `json:"refresh"`
		Token   string `json:"token"`
	}
	err = c.http.PostJSON(ctx, base+"/token/", map[string]string{"username": c.src.Username, "password": pw}, &out)
	if err == nil && (out.Access != "" || out.Token != "") {
		c.set(modeBearer, firstNonEmpty(out.Access, out.Token), out.Refresh)
		return nil
	}
	var se *httpx.StatusError
	if err != nil && errors.As(err, &se) && se.Code == http.StatusUnauthorized {
		return fmt.Errorf("vast sign-in: %w", err) // wrong user name or password: basic would be refused too
	}
	// No token call on this version (or an answer without a token): basic auth.
	c.set(modeBasic, "", "")
	return nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// discover finds the API root and signs in. A root that answers 404 (or a
// web page) is not on this version; a 401 on a root that exists is a sign-in
// question, settled by the login ladder.
func (c *Client) discover(ctx context.Context) error {
	var errs []error
	for _, b := range bases {
		if err := c.login(ctx, b); err != nil {
			if missing(err) {
				errs = append(errs, err)
				continue
			}
			return err
		}
		var probe json.RawMessage
		err := c.http.GetJSON(ctx, b+"/clusters/?page_size=1", &probe)
		if err != nil && unauthorized(err) {
			err = c.signInAgain(ctx, b, err, &probe)
		}
		if err == nil && looksJSON(probe) {
			c.mu.Lock()
			c.base = b
			c.mu.Unlock()
			return nil
		}
		if err != nil && !missing(err) {
			return err
		}
		errs = append(errs, fmt.Errorf("%s: %v", b, err))
	}
	return fmt.Errorf("vast: no VMS API found at %s (tried %s): %w", c.src.URL, strings.Join(bases, ", "), errors.Join(errs...))
}

// signInAgain handles a 401 on a root that exists: an API token refused as
// Api-Token is tried as Bearer (a JWT pasted as the token); a JWT is
// refreshed or asked again; basic auth that is refused is final.
func (c *Client) signInAgain(ctx context.Context, base string, first error, probe *json.RawMessage) error {
	c.mu.Lock()
	mode, tok, ref := c.mode, c.token, c.refresh
	c.mu.Unlock()
	retry := func() error { *probe = nil; return c.http.GetJSON(ctx, base+"/clusters/?page_size=1", probe) }
	switch mode {
	case modeAPIToken:
		c.set(modeBearer, tok, "")
		if err := retry(); err == nil {
			return nil
		}
		c.set(modeAPIToken, tok, "")
		return first
	case modeBearer:
		if ref != "" {
			var out struct {
				Access string `json:"access"`
			}
			if c.http.PostJSON(ctx, base+"/token/refresh/", map[string]string{"refresh": ref}, &out) == nil && out.Access != "" {
				c.set(modeBearer, out.Access, ref)
				if err := retry(); err == nil {
					return nil
				}
			}
		}
		if c.src.Username == "" {
			return first
		}
		if err := c.login(ctx, base); err != nil {
			return err
		}
		if err := retry(); err == nil {
			return nil
		}
		// The JWT was issued but refused on the data calls: basic auth.
		c.set(modeBasic, "", "")
		return retry()
	}
	return first
}

// get GETs base+path, finding the root and signing in first, once more after
// a 401 (an expired JWT), and finding the root again after a 404 on it all
// (the VMS was upgraded or downgraded under SANset).
func (c *Client) get(ctx context.Context, path string, v any) error {
	if c.Base() == "" {
		if err := c.discover(ctx); err != nil {
			return err
		}
	}
	base := c.Base()
	err := c.http.GetJSON(ctx, base+path, v)
	if err != nil && unauthorized(err) {
		var raw json.RawMessage
		if e2 := c.signInAgain(ctx, base, err, &raw); e2 == nil {
			err = c.http.GetJSON(ctx, base+path, v)
		}
	}
	var se *httpx.StatusError
	if err != nil && errors.As(err, &se) && se.Code == http.StatusNotFound && c.mayFindAgain() {
		// The VMS may have been upgraded or downgraded: its API root moved.
		// Looked for again once an hour; the same root keeps the 404.
		if c.discover(ctx) == nil && c.Base() != base {
			err = c.http.GetJSON(ctx, c.Base()+path, v)
		}
	}
	return err
}

func (c *Client) mayFindAgain() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := c.now(); c.lastFind.IsZero() || now.Sub(c.lastFind) >= time.Hour {
		c.lastFind = now
		return true
	}
	return false
}

// List reads every object of a collection, page by page. VMS answers either
// a plain array (older versions, or no paging asked) or {count, next,
// results}; both are read. fields, when given, asks only those fields; a
// version that refuses the selection is asked without it from then on.
func (c *Client) List(ctx context.Context, coll string, q url.Values, fields []string) ([]map[string]json.RawMessage, error) {
	const pageSize = 500
	var out []map[string]json.RawMessage
	c.mu.Lock()
	noFields := c.noFields
	c.mu.Unlock()
	for page := 1; page <= 10000; page++ {
		v := url.Values{}
		for k, x := range q {
			v[k] = x
		}
		v.Set("page", strconv.Itoa(page))
		v.Set("page_size", strconv.Itoa(pageSize))
		if len(fields) > 0 && !noFields {
			v.Set("fields", strings.Join(fields, ","))
		}
		var raw json.RawMessage
		err := c.get(ctx, "/"+coll+"/?"+v.Encode(), &raw)
		var se *httpx.StatusError
		if err != nil && len(fields) > 0 && !noFields && errors.As(err, &se) && se.Code == http.StatusBadRequest {
			c.mu.Lock()
			c.noFields = true
			c.mu.Unlock()
			noFields = true
			page--
			continue
		}
		if err != nil {
			return out, err
		}
		items, next, paged, err := decodePage(raw)
		if err != nil {
			return out, fmt.Errorf("%s: %w", coll, err)
		}
		out = append(out, items...)
		if !paged || !next || len(items) == 0 {
			return out, nil
		}
	}
	return out, nil
}

// decodePage reads one answer: an array (the whole collection), or a page
// {results, next} / {data, next}.
func decodePage(raw json.RawMessage) (items []map[string]json.RawMessage, next, paged bool, err error) {
	t := strings.TrimSpace(string(raw))
	if strings.HasPrefix(t, "[") {
		err = json.Unmarshal(raw, &items)
		return items, false, false, err
	}
	var p map[string]json.RawMessage
	if err = json.Unmarshal(raw, &p); err != nil {
		return nil, false, false, err
	}
	body := p["results"]
	if body == nil {
		body = p["data"]
	}
	if body == nil { // one object, not a list
		return []map[string]json.RawMessage{p}, false, false, nil
	}
	if err = json.Unmarshal(body, &items); err != nil {
		return nil, false, false, err
	}
	var n any
	_ = json.Unmarshal(p["next"], &n)
	next = n != nil && n != ""
	return items, next, true, nil
}

func looksJSON(raw json.RawMessage) bool {
	t := strings.TrimSpace(string(raw))
	return strings.HasPrefix(t, "[") || strings.HasPrefix(t, "{")
}

// missing: the path is not on this version (404/405/501), or a web page
// answered instead of JSON.
func missing(err error) bool {
	var se *httpx.StatusError
	if errors.As(err, &se) {
		return se.Code == http.StatusNotFound || se.Code == http.StatusMethodNotAllowed || se.Code == http.StatusNotImplemented
	}
	var syn *json.SyntaxError
	return errors.As(err, &syn)
}

func unauthorized(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden && strings.Contains(strings.ToLower(se.Body), "token"))
}

// refused: the server took the call but not its arguments (400), e.g. an
// object type or metric name this version does not have.
func refused(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && (se.Code == http.StatusBadRequest || se.Code == http.StatusUnprocessableEntity)
}

// Stats exposes the client's call and byte counters.
func (c *Client) Stats() httpx.Stats { return c.http.Stats() }

func (c *Client) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}
