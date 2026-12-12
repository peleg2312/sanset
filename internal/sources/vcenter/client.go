// Package vcenter reads VMware vCenter directly with a read-only user
// (docs/vcenter.md): the inventory (VMs, hosts, datastores, HBAs and each
// host's real FC paths) through one property collector per session kept
// up to date with WaitForUpdatesEx, and the 20-second real-time
// performance counters of VMs and hosts every 5 minutes. It can replace
// Aria and kuparashit, or run next to them.
//
// Light on vCenter: one session per vCenter, kept and reused (logged in
// again only when vCenter says the session is gone; logged out on stop);
// every call through the source's budget (sessions, calls per second, the
// 429/503 slow-down); only the properties and counters SANset shows; the
// inventory read once and then only its changes.
package vcenter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vmware/govmomi/fault"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// AuthPause: after vCenter refuses the user name or password, SANset does
// not try again for this long (an AD account locks after a few failures).
const AuthPause = 15 * time.Minute

// Client is one vCenter: its session and its metered transport. Safe for
// concurrent use (the scheduled cycle and live reads share it).
type Client struct {
	src config.Source
	rt  *meteredRT
	sc  *soap.Client

	mu        sync.Mutex
	vim       *vim25.Client
	loggedIn  bool
	gen       int // goes up with every new session: objects of the old one are gone
	about     types.AboutInfo
	authUntil time.Time
	authErr   error
	logins    int
}

// New builds a client. transport may be nil (the source's own TLS
// settings), an httpx.TransportWrapper (the probe's clock) or a plain
// RoundTripper (tests).
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(src.URL, "/") + "/sdk")
	if err != nil {
		return nil, err
	}
	opt := httpx.Options{CAFile: src.CAFile, TLSServerName: src.TLSServerName, InsecureSkipVerify: src.InsecureSkipVerify,
		LegacyTLS: src.TLSLegacy, ResponseHeaderTimeout: 2 * time.Minute}
	rt := transport
	w, wrap := rt.(httpx.TransportWrapper)
	if rt == nil || wrap {
		base, err := httpx.NewTransport(opt)
		if err != nil {
			return nil, err
		}
		rt = base
		if wrap {
			rt = w.WrapTransport(base)
		}
	}
	b := src.Budget
	if b.MaxSessions == 0 {
		b.MaxSessions = 3
	}
	if b.MaxCallsPerSecond == 0 {
		b.MaxCallsPerSecond = 5
	}
	m := newMeteredRT(rt, sched.NewBudget(b.MaxSessions, b.MaxCallsPerSecond), b.RetryCount(), src.Type, src.Name)
	sc := soap.NewClient(u, src.InsecureSkipVerify)
	sc.Client.Transport = m
	sc.UserAgent = "sanset (read-only)"
	return &Client{src: src, rt: m, sc: sc}, nil
}

// Stats are the calls and answer bytes so far.
func (c *Client) Stats() httpx.Stats { return c.rt.Stats() }

// Budget is the client's per-source budget.
func (c *Client) Budget() *sched.Budget { return c.rt.budget }

// About is what vCenter says it is (empty before the first connect).
func (c *Client) About() types.AboutInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.about
}

// Logins counts sessions opened (probe, tests).
func (c *Client) Logins() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.logins
}

// session returns the logged-in client and its generation, logging in when
// there is no session.
func (c *Client) session(ctx context.Context) (*vim25.Client, int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loggedIn {
		return c.vim, c.gen, nil
	}
	if time.Now().Before(c.authUntil) {
		return nil, 0, fmt.Errorf("sign-in paused until %s after vCenter refused the user name or password (no retries: AD lockout): %w",
			c.authUntil.Format("15:04"), c.authErr)
	}
	if c.vim == nil {
		v, err := vim25.NewClient(ctx, c.sc)
		if err != nil {
			return nil, 0, err
		}
		c.about = v.ServiceContent.About
		// Speak the server's own API version (6.7.3, 7.0.3.0, 8.0.3.0 ...),
		// capped at the newest one this build's library knows: a newer
		// vCenter (9.2 when the library knows 9.1) still answers the older
		// version, and never sends object types the decoder cannot read.
		if av := c.about.ApiVersion; av != "" {
			c.sc.Version = speakVersion(av, vim25.Version)
		}
		c.vim = v
	}
	pw, err := c.src.Password()
	if err != nil {
		return nil, 0, err
	}
	sm := c.vim.ServiceContent.SessionManager
	if sm == nil {
		return nil, 0, errors.New("vCenter has no session manager")
	}
	_, err = methods.Login(ctx, c.vim, &types.Login{This: *sm, UserName: c.src.Username, Password: pw})
	if err != nil {
		if fault.Is(err, &types.InvalidLogin{}) {
			c.authUntil, c.authErr = time.Now().Add(AuthPause), err
			slog.Warn("vcenter: sign-in refused; not trying again for a while", "instance", c.src.Name, "pause", AuthPause)
		}
		return nil, 0, err
	}
	c.loggedIn = true
	c.gen++
	c.logins++
	slog.Info("vcenter: signed in", "instance", c.src.Name, "version", c.about.Version, "build", c.about.Build, "api", c.about.ApiVersion)
	if c.about.Version != "" { // its version for the definition-change markers (docs/definition-changes.md)
		metrics.SourceInfo(config.TypeVCenter, c.src.Name, strings.TrimSpace(c.about.Version+" build "+c.about.Build))
	}
	return c.vim, c.gen, nil
}

// dropSession forgets a session vCenter no longer knows (gen must match:
// two calls seeing the same expiry log in once).
func (c *Client) dropSession(gen int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == gen {
		c.loggedIn = false
	}
}

// IsNotAuthenticated: the session expired or vCenter restarted.
func IsNotAuthenticated(err error) bool {
	return err != nil && fault.Is(err, &types.NotAuthenticated{})
}

// Call runs fn with the session, logging in again once when vCenter says
// the session is gone.
func (c *Client) Call(ctx context.Context, fn func(ctx context.Context, v *vim25.Client, gen int) error) error {
	for try := 0; ; try++ {
		v, gen, err := c.session(ctx)
		if err != nil {
			return err
		}
		err = fn(ctx, v, gen)
		if !IsNotAuthenticated(err) || try > 0 {
			return err
		}
		slog.Info("vcenter: session gone, signing in again", "instance", c.src.Name)
		c.dropSession(gen)
	}
}

// Close logs out (on stop: no session left behind on vCenter).
func (c *Client) Close(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loggedIn || c.vim == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := methods.Logout(ctx, c.vim, &types.Logout{This: *c.vim.ServiceContent.SessionManager}); err != nil {
		slog.Info("vcenter: logout", "instance", c.src.Name, "err", err)
	}
	c.loggedIn = false
}

// Content is vCenter's service content (after the first session).
func (c *Client) content() types.ServiceContent {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vim == nil {
		return types.ServiceContent{}
	}
	return c.vim.ServiceContent
}

// speakVersion is the API version to ask in: the server's, or the library's
// when the server is newer. Versions compare part by part as numbers
// (6.7.3 < 7.0.3.0 < 8.0.3.0 < 9.0.0.0 < 9.1.0.0); an unreadable server
// version is kept as it is.
func speakVersion(server, lib string) string {
	if cmpVersion(server, lib) > 0 {
		return lib
	}
	return server
}

func cmpVersion(a, b string) int {
	pa, pb := strings.Split(strings.TrimSpace(a), "."), strings.Split(strings.TrimSpace(b), ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		x, y := 0, 0
		if i < len(pa) {
			n, err := strconv.Atoi(pa[i])
			if err != nil {
				return 0
			}
			x = n
		}
		if i < len(pb) {
			n, err := strconv.Atoi(pb[i])
			if err != nil {
				return 0
			}
			y = n
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
