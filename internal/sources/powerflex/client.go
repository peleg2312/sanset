// Package powerflex reads PowerFlex (ScaleIO) systems through the gateway
// REST API: hourly inventory (system, pools, volumes, SDCs and their
// mappings) and 5-minute volume and pool statistics in one
// querySelectedStatistics call (5.x: /dtapi metrics query, gen2.go). GET only,
// plus POST to login and those read-only queries.
package powerflex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sched"
)

const (
	pathLogin4 = "/rest/auth/login" // PowerFlex 4.x (PowerFlex Manager): bearer token
	pathLogin3 = "/api/login"       // 3.x gateway: GET with basic auth returns a token
	pathQuery  = "/api/instances/querySelectedStatistics"
)

// statTypes are the object types SANset asks statistics of. Each has its own
// per-type query path, used when the bulk query is refused.
var statTypes = []string{"Volume", "StoragePool", "VTree", "Device"}

func pathTypeQuery(typ string) string {
	return "/api/types/" + typ + "/instances/action/querySelectedStatistics"
}

// Client talks to one PowerFlex gateway.
type Client struct {
	src  config.Source
	http *httpx.Client

	mu    sync.Mutex
	mode  string // "" (not logged in), "bearer" (4.x), "basic" (3.x token)
	token string
	v3    bool // the 4.x login was refused and the 3.x login worked: go straight to it
	// perType: the bulk statistics query was refused (404/400) and the
	// per-type query worked: use per-type from now on.
	perType bool
	// gen2: the system is PowerFlex 5.x (set by ReadInventory): numbers come
	// from /dtapi. noPoolActivity: the assumed pool activity metric names
	// were refused (400), so they are no longer asked.
	gen2, noPoolActivity bool
	// poolAllMetrics: the named 5.x pool metrics were refused (400) and the
	// no-list form worked; poolNamesErr is that refusal (probe note).
	poolAllMetrics bool
	poolNamesErr   string
}

// New builds a client. transport is nil outside tests.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	c := &Client{src: src}
	var err error
	posts := []string{pathLogin4, pathQuery, pathMetrics} // login, and read-only statistics queries
	for _, t := range statTypes {
		posts = append(posts, pathTypeQuery(t))
	}
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		LegacyTLS:          src.TLSLegacy,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:       src.Budget.RetryCount(),
		PostAllowlist: posts,
		Auth:          c.auth,
		Transport:     transport,
		Final:         finalAnswer, // "Could not find the volume": a deleted volume, not worth a retry
		// A refused login is not tried again for httpx.AuthPause: without
		// this every statistics batch logged in again (4.x then 3.x: two
		// failed sign-ins each) and locked the account within one cycle.
		AuthPaths: []string{pathLogin4, pathLogin3},
	})
	return c, err
}

func (c *Client) auth(r *http.Request) {
	c.mu.Lock()
	mode, tok := c.mode, c.token
	c.mu.Unlock()
	switch {
	case r.URL.Path == pathLogin4:
	case mode == "bearer":
		r.Header.Set("Authorization", "Bearer "+tok)
	case mode == "basic":
		r.SetBasicAuth(c.src.Username, tok)
	default: // GET /api/login
		pw, _ := c.src.Password()
		r.SetBasicAuth(c.src.Username, pw)
	}
}

// Login tries the 4.x login first and falls back to the 3.x gateway login
// when the 4.x one is missing or refused (404/405, or 400/401/403 from a 3.x
// gateway that routes /rest to something else).
func (c *Client) Login(ctx context.Context) error {
	pw, err := c.src.Password()
	if err != nil {
		return err
	}
	c.mu.Lock()
	v3 := c.v3
	c.mu.Unlock()
	var err4 error
	if !v3 {
		var out struct {
			AccessToken string `json:"access_token"`
		}
		err4 = c.http.PostJSON(ctx, pathLogin4, map[string]string{"username": c.src.Username, "password": pw}, &out)
		if err4 == nil && out.AccessToken != "" {
			c.set("bearer", out.AccessToken)
			return nil
		}
		var se *httpx.StatusError
		// A 3.x gateway may answer the unknown 4.x path with its HTML web
		// page (200) instead of a 404: try the 3.x login then too.
		if err4 != nil && !(errors.As(err4, &se) && fallbackCodes[se.Code]) && !htmlAnswer(err4) {
			return fmt.Errorf("powerflex login: %w", err4)
		}
	}
	c.set("", "")
	var tok string
	if err := c.http.GetJSON(ctx, pathLogin3, &tok); err != nil {
		if v3 {
			// The 3.x login worked before and is refused now: the system may
			// have been upgraded to 4.x (which has no /api/login). Try the
			// 4.x login again instead of failing until a restart.
			c.mu.Lock()
			c.v3 = false
			c.mu.Unlock()
			return c.Login(ctx)
		}
		if err4 != nil {
			return fmt.Errorf("powerflex login: 4.x: %v; 3.x: %w", err4, err)
		}
		return fmt.Errorf("powerflex login: %w", err)
	}
	if tok == "" {
		return errors.New("powerflex login: empty token")
	}
	c.set("basic", tok)
	c.mu.Lock()
	c.v3 = true
	c.mu.Unlock()
	return nil
}

// fallbackCodes are the 4.x login answers after which the 3.x login is tried.
var fallbackCodes = map[int]bool{
	http.StatusBadRequest: true, http.StatusUnauthorized: true, http.StatusForbidden: true,
	http.StatusNotFound: true, http.StatusMethodNotAllowed: true,
}

func (c *Client) set(mode, tok string) {
	c.mu.Lock()
	c.mode, c.token = mode, tok
	c.mu.Unlock()
}

func (c *Client) loggedIn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode != ""
}

// get GETs path, logging in first and once more after a 401 (expired token).
func (c *Client) get(ctx context.Context, path string, v any) error {
	return c.withLogin(ctx, func() error { return c.http.GetJSON(ctx, path, v) })
}

// query reads statistics: one bulk call, or, where the gateway refuses the
// bulk form (404/400), one per-type call per entry. The working form is kept.
func (c *Client) query(ctx context.Context, list []selected, out *Stats) error {
	c.mu.Lock()
	perType := c.perType
	c.mu.Unlock()
	if !perType {
		err := c.withLogin(ctx, func() error {
			return c.http.PostJSON(ctx, pathQuery, map[string]any{"selectedStatisticsList": list}, out)
		})
		var se *httpx.StatusError
		if err == nil || !errors.As(err, &se) || (se.Code != http.StatusNotFound && se.Code != http.StatusBadRequest) {
			return err
		}
		if IsGone(err) {
			return err // an asked volume was deleted: the bulk form works, the id list is stale
		}
		if err2 := c.queryPerType(ctx, list, out); err2 != nil {
			return fmt.Errorf("%w (per-type query: %v)", err, err2)
		}
		c.mu.Lock()
		c.perType = true
		c.mu.Unlock()
		return nil
	}
	return c.queryPerType(ctx, list, out)
}

func (c *Client) queryPerType(ctx context.Context, list []selected, out *Stats) error {
	if *out == nil {
		*out = Stats{}
	}
	for _, s := range list {
		var m map[string]map[string]json.RawMessage
		body := map[string]any{"ids": s.IDs, "properties": s.Properties}
		if err := c.withLogin(ctx, func() error { m = nil; return c.http.PostJSON(ctx, pathTypeQuery(s.Type), body, &m) }); err != nil {
			return err
		}
		if (*out)[s.Type] == nil {
			(*out)[s.Type] = map[string]map[string]json.RawMessage{}
		}
		for id, props := range m {
			(*out)[s.Type][id] = props
		}
	}
	return nil
}

func (c *Client) withLogin(ctx context.Context, fn func() error) error {
	if !c.loggedIn() {
		if err := c.Login(ctx); err != nil {
			return err
		}
	}
	err := fn()
	if expired(err) {
		if err := c.Login(ctx); err != nil {
			return err
		}
		err = fn()
		// The 4.x bearer token is the PowerFlex Manager's; the /api/ data
		// calls take the /api/login token (goscaleio uses it on 4.x too). A
		// system that signs in at /rest/auth/login but refuses its bearer
		// on /api/ would fail forever: sign in the 3.x way once instead.
		c.mu.Lock()
		bearer := c.mode == "bearer"
		c.mu.Unlock()
		if expired(err) && bearer {
			c.mu.Lock()
			c.v3 = true
			c.mu.Unlock()
			if lerr := c.Login(ctx); lerr != nil {
				return err
			}
			err = fn()
		}
	}
	return err
}

// expired says whether err may be an expired or revoked token: 401, but also
// what PowerFlex Manager 4.x answers through its ingress when the session is
// gone: 403, or the HTML login page (sent with 200, often after a redirect),
// which fails to decode as JSON. One login and one retry; a real refusal
// answers the same again and is returned.
func expired(err error) bool {
	if err == nil {
		return false
	}
	var se *httpx.StatusError
	if errors.As(err, &se) {
		return se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden
	}
	return htmlAnswer(err)
}

// htmlAnswer says whether err is a JSON decode error on an answer that was
// HTML (a login or error page) instead of JSON.
func htmlAnswer(err error) bool {
	var syn *json.SyntaxError
	return errors.As(err, &syn) && strings.Contains(err.Error(), "invalid character '<'")
}

// Stats exposes the client's call and byte counters.
func (c *Client) Stats() httpx.Stats { return c.http.Stats() }
