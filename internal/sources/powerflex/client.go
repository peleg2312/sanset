// Package powerflex reads PowerFlex (ScaleIO) systems through the gateway
// REST API: hourly inventory (system, pools, volumes, SDCs and their
// mappings) and 5-minute volume and pool statistics in one
// querySelectedStatistics call. GET only, plus POST to login and that query.
package powerflex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

// Client talks to one PowerFlex gateway.
type Client struct {
	src  config.Source
	http *httpx.Client

	mu    sync.Mutex
	mode  string // "" (not logged in), "bearer" (4.x), "basic" (3.x token)
	token string
	v3    bool // the 4.x login answered 404 once: go straight to the 3.x login
}

// New builds a client. transport is nil outside tests.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	c := &Client{src: src}
	var err error
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Retries:            src.Budget.Retries,
		PostAllowlist:      []string{pathLogin4, pathQuery}, // login, and a read-only statistics query
		Auth:               c.auth,
		Transport:          transport,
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

// Login tries the 4.x login first and falls back to the 3.x gateway login.
func (c *Client) Login(ctx context.Context) error {
	pw, err := c.src.Password()
	if err != nil {
		return err
	}
	c.mu.Lock()
	v3 := c.v3
	c.mu.Unlock()
	if !v3 {
		var out struct {
			AccessToken string `json:"access_token"`
		}
		err = c.http.PostJSON(ctx, pathLogin4, map[string]string{"username": c.src.Username, "password": pw}, &out)
		if err == nil && out.AccessToken != "" {
			c.set("bearer", out.AccessToken)
			return nil
		}
		var se *httpx.StatusError
		if err != nil && !(errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusMethodNotAllowed)) {
			return fmt.Errorf("powerflex login: %w", err)
		}
		c.mu.Lock()
		c.v3 = true
		c.mu.Unlock()
	}
	c.set("", "")
	var tok string
	if err := c.http.GetJSON(ctx, pathLogin3, &tok); err != nil {
		return fmt.Errorf("powerflex login: %w", err)
	}
	if tok == "" {
		return errors.New("powerflex login: empty token")
	}
	c.set("basic", tok)
	return nil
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

func (c *Client) query(ctx context.Context, body, v any) error {
	return c.withLogin(ctx, func() error { return c.http.PostJSON(ctx, pathQuery, body, v) })
}

func (c *Client) withLogin(ctx context.Context, fn func() error) error {
	if !c.loggedIn() {
		if err := c.Login(ctx); err != nil {
			return err
		}
	}
	err := fn()
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == http.StatusUnauthorized {
		if err := c.Login(ctx); err != nil {
			return err
		}
		err = fn()
	}
	return err
}

// Stats exposes the client's call and byte counters.
func (c *Client) Stats() httpx.Stats { return c.http.Stats() }
