// Package aria reads VM latency, IOPS and throughput from Aria Operations /
// VCF Operations through the Suite API, and each ESXi host's paths and HBA
// and LUN latency (hosts.go). Read-only: the only POSTs are token
// acquire/release, the stats query and the latest-properties query.
package aria

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources"
)

const (
	pathAcquire = "/suite-api/api/auth/token/acquire"
	pathRelease = "/suite-api/api/auth/token/release"
	pathList    = "/suite-api/api/resources"
	pathQuery   = "/suite-api/api/resources/stats/query"
)

// Client talks to one Aria instance.
type Client struct {
	src  config.Source
	http *httpx.Client

	mu    sync.RWMutex
	token string
	// scheme is the Authorization scheme: "OpsToken" (8.14+, VCF Operations)
	// first; on a 401 we try "vRealizeOpsToken" (all 8.x) once and keep the one
	// that works. schemeOK is set after the first call accepted with scheme.
	scheme   string
	schemeOK bool

	loginMu sync.Mutex // one re-login at a time (authed)
	// reloginOld/reloginFailed: the token whose re-login failed and why
	// (under loginMu); a new Login clears them.
	reloginOld    string
	reloginFailed error
	reloginAt     time.Time
	relogins      atomic.Int64 // tokens replaced after a 401 mid-cycle
	// paging says how the last resource list was paged when the server
	// did not page as asked (no totalCount, a smaller page size).
	paging atomic.Pointer[string]

	learn learnState // what worked on this server (alternatives.go)

	aliasMu sync.RWMutex
	aliases aliasState // stat key aliases found (keyalias.go)

	propsBulk atomic.Bool // no latest-properties query here: GET every property (hosts.go)
}

// Authorization schemes for the Aria token.
const (
	schemeOps    = "OpsToken"
	schemeLegacy = "vRealizeOpsToken"
)

// New builds a client. transport is nil outside tests.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	c := &Client{src: src}
	h, err := httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		LegacyTLS:          src.TLSLegacy,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:       src.Budget.RetryCount(),
		PostAllowlist: []string{pathAcquire, pathRelease, pathQuery, pathResQuery, pathPropsLatest},
		// A refused password is not sent again for httpx.AuthPause (AD lockout).
		AuthPaths: []string{pathAcquire},
		Auth:      c.auth,
		Transport: transport,
		// A refused sign-in that Aria answers with a 500 (an LDAP bind that
		// failed, "account locked") is not sent again: each try is one more
		// failed AD sign-in towards the lockout.
		Final: func(code int, body []byte) bool { return authWords(string(body)) },
		// A busy Aria computes a 1000-VM stats query before it sends a
		// byte: wait for it longer than the 30 s default, but never send a
		// query that timed out again (each try is the same heavy query on
		// an Aria already too slow: the retries tripled its load). The
		// batch counts as not done; the next cycle asks the window again.
		ResponseHeaderTimeout: 90 * time.Second,
		NoTimeoutRetry:        true,
		BodyIdleTimeout:       60 * time.Second, // an answer that stops mid-stream
	})
	c.http = h
	return c, err
}

func (c *Client) auth(r *http.Request) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.token != "" {
		scheme := c.scheme
		if scheme == "" {
			scheme = schemeOps
		}
		r.Header.Set("Authorization", scheme+" "+c.token)
	}
}

// authed runs call and, on a 401 before any call was accepted, tries once
// more with the other token scheme. The working scheme is kept. Safe for
// concurrent batches: only the first 401 under a scheme switches it.
//
// A 401 after the scheme was accepted means the token itself went away
// mid-cycle (expired, an Aria node restarted, an admin cleared sessions):
// log in again once and repeat the call. Concurrent batches that meet the
// same 401 share one new login.
func (c *Client) authed(ctx context.Context, call func() error) error {
	c.mu.RLock()
	used, ok, tok := c.scheme, c.schemeOK, c.token
	c.mu.RUnlock()
	err := call()
	if err == nil {
		if !ok {
			c.mu.Lock()
			if c.scheme == used {
				c.schemeOK = true
			}
			c.mu.Unlock()
		}
		return nil
	}
	var se *httpx.StatusError
	if !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
		return err
	}
	if ok {
		if lerr := c.relogin(ctx, tok); lerr != nil {
			return fmt.Errorf("%w (log in again: %v)", err, lerr)
		}
		return call()
	}
	c.mu.Lock()
	if c.scheme == used && !c.schemeOK {
		if used == schemeLegacy {
			c.scheme = schemeOps
		} else {
			c.scheme = schemeLegacy
		}
	}
	c.mu.Unlock()
	return call()
}

// relogin gets a new token unless another batch already replaced old.
func (c *Client) relogin(ctx context.Context, old string) error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.mu.RLock()
	cur := c.token
	c.mu.RUnlock()
	if cur != old && cur != "" {
		return nil // another batch logged in again meanwhile
	}
	if c.reloginFailed != nil && c.reloginOld == old && time.Since(c.reloginAt) < time.Minute {
		// This token's new sign-in already failed in this cycle: the other
		// batches do not each try again (each try may be one more failed
		// AD sign-in).
		return c.reloginFailed
	}
	c.relogins.Add(1)
	slog.Warn("aria: token refused mid-cycle (401), logging in again", "instance", c.src.Name)
	err := c.Login(ctx)
	c.reloginOld, c.reloginFailed, c.reloginAt = old, err, time.Now()
	return err
}

// Relogins is how many times a refused token was replaced mid-cycle.
func (c *Client) Relogins() int64 { return c.relogins.Load() }

// Login acquires a session token. A sign-in Aria refused (wrong password,
// locked account) is not tried again with the same password for
// sources.LoginHold, by any instance using the same account
// (sources.GuardedLogin): AD locks the account after a few failed tries.
func (c *Client) Login(ctx context.Context) error {
	pw, err := c.src.Password()
	if err != nil {
		return err
	}
	body := map[string]string{"username": c.src.Username, "password": pw}
	if c.src.AuthSource != "" {
		body["authSource"] = c.src.AuthSource
	}
	var out struct {
		Token string `json:"token"`
	}
	key := sources.AccountKey(config.TypeAria, c.src.URL, c.src.AuthSource, c.src.Username)
	err = sources.GuardedLogin(config.TypeAria, c.src.Name, key, c.src.Username, pw, func() error {
		return c.http.PostJSON(ctx, pathAcquire, body, &out)
	}, LoginRefused)
	if err != nil {
		if sources.IsLoginHeld(err) {
			return fmt.Errorf("aria login: %w", err)
		}
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Code == http.StatusUnauthorized && c.src.AuthSource == "" &&
			strings.ContainsAny(c.src.Username, `@\`) {
			// An AD/LDAP user without authSource is looked up among Aria's
			// local users and refused like a wrong password.
			return fmt.Errorf("aria login: %s: %w (user %q looks like a directory user: set auth_source to the authentication source name in Aria, Administration > Access > Authentication Sources)", LoginHint(err), err, c.src.Username)
		}
		return fmt.Errorf("aria login: %s: %w", LoginHint(err), err)
	}
	if out.Token == "" {
		return fmt.Errorf("aria login: the answer has no token (not an Aria token/acquire answer: a proxy or login page in between?)")
	}
	c.mu.Lock()
	c.token = out.Token
	c.mu.Unlock()
	return nil
}

// LoginRefused tells a sign-in Aria refused for the credentials (401, 403,
// or an error naming the password, the account or a lock) from one that
// failed for another reason (network, 503, timeout).
func LoginRefused(err error) bool {
	var se *httpx.StatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return true
	case http.StatusBadRequest, http.StatusInternalServerError:
		return authWords(se.Body)
	}
	return false
}

// LoginHint is the plain reason for a failed sign-in.
func LoginHint(err error) string {
	var se *httpx.StatusError
	if !errors.As(err, &se) {
		return "sign-in failed"
	}
	b := strings.ToLower(se.Body)
	switch {
	case strings.Contains(b, "lock"):
		return "the account is locked (ask the AD team to unlock it; SANset will not retry the same password for a while)"
	case strings.Contains(b, "disabled") || strings.Contains(b, "expired"):
		return "the account is disabled or its password expired"
	case strings.Contains(b, "authsource") || strings.Contains(b, "auth source"):
		return "Aria does not know the auth_source configured for this source"
	case se.Code == http.StatusUnauthorized || LoginRefused(err):
		return "user name or password refused (check the Secret)"
	case se.Code == http.StatusForbidden:
		return "the account may not use the API (Aria role)"
	case se.Code == http.StatusServiceUnavailable || se.Code == http.StatusTooManyRequests:
		return "Aria is busy or starting"
	}
	return fmt.Sprintf("Aria answered HTTP %d to the sign-in", se.Code)
}

// authWords: an error body that is about the credentials or the account.
func authWords(body string) bool {
	b := strings.ToLower(body)
	for _, w := range []string{"password", "credential", "locked", "lockout", "authenticat", "unauthori", "ldap", "invalid user", "bad user"} {
		if strings.Contains(b, w) {
			return true
		}
	}
	return false
}

// Logout releases the token so sessions do not pile up on the Aria side.
// It runs even if ctx is cancelled, for at most httpx.CleanupTimeout.
func (c *Client) Logout(ctx context.Context) {
	ctx, cancel := httpx.CleanupContext(ctx)
	defer cancel()
	_ = c.http.PostJSON(ctx, pathRelease, struct{}{}, nil)
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

// Resource is the part of an Aria resource SANset keeps.
type Resource struct {
	ID   string
	Name string
	// From resourceKey.resourceIdentifiers. A VM carries VCID (VMEntityVCID,
	// its vCenter's instance UUID) and ObjectID (VMEntityObjectID, the
	// moref); a vCenter adapter instance carries VCID and VCURL.
	VCID, ObjectID, VCURL string
	// Gone: Aria marks the resource NOT_EXISTING (deleted in vCenter). Aria
	// keeps such VMs listed for days (the deleted-objects retention), with
	// no numbers: asking for them every cycle only re-fetched empty answers.
	Gone bool
	// From resourceStatusStates: Status is the collection status
	// (DATA_RECEIVING, NO_DATA_RECEIVING, OLD_DATA_RECEIVING, DOWN, ...),
	// State the resource state (STARTED, NOT_EXISTING, ...), StatusMessage
	// Aria's reason. Empty when the answer has none (then nothing is assumed).
	Status, State, StatusMessage string
}

// Collecting: Aria receives data for the resource, or says nothing about
// it. False for NO_DATA_RECEIVING, OLD_DATA_RECEIVING, DOWN, ERROR,
// COLLECTOR_DOWN, NO_PARENT_MONITORING: Aria answers, but with no new numbers.
func (r Resource) Collecting() bool {
	switch strings.ToUpper(r.Status) {
	case "", "DATA_RECEIVING", "NONE", "UNKNOWN":
		return true
	}
	return false
}

// AdapterKind is the resource kind of Aria's vCenter adapter instances.
const AdapterKind = "VMwareAdapter Instance"

type listPage struct {
	// Both are pointers: some answers leave them out (then SANset pages
	// until a short or empty page), and a server may cap pageSize below
	// what was asked.
	PageInfo struct {
		TotalCount *int `json:"totalCount"`
		PageSize   *int `json:"pageSize"`
	} `json:"pageInfo"`
	ResourceList []listResource `json:"resourceList"`
	// An error object sent with HTTP 200 (a proxy or gateway in front of
	// Aria rewrites the status): {"message":..,"httpStatusCode":500}.
	Message    string `json:"message"`
	StatusCode int    `json:"httpStatusCode"`
}

type listResource struct {
	Identifier  string `json:"identifier"`
	ResourceKey struct {
		Name                string `json:"name"`
		ResourceIdentifiers []struct {
			IdentifierType struct {
				Name string `json:"name"`
			} `json:"identifierType"`
			Value string `json:"value"`
		} `json:"resourceIdentifiers"`
	} `json:"resourceKey"`
	// One entry per adapter instance that collects the resource.
	ResourceStatusStates []struct {
		ResourceStatus string `json:"resourceStatus"`
		ResourceState  string `json:"resourceState"`
		StatusMessage  string `json:"statusMessage"`
	} `json:"resourceStatusStates"`
}

func (r listResource) resource() Resource {
	out := Resource{ID: r.Identifier, Name: r.ResourceKey.Name}
	// Gone only when every collecting adapter says so (a VM moved between
	// vCenters is NOT_EXISTING under the old one, live under the new one).
	out.Gone = len(r.ResourceStatusStates) > 0
	for _, st := range r.ResourceStatusStates {
		if !strings.EqualFold(strings.TrimSpace(st.ResourceState), "NOT_EXISTING") &&
			!strings.EqualFold(strings.TrimSpace(st.ResourceStatus), "NOT_EXISTING") {
			out.Gone = false
			break
		}
	}
	for _, id := range r.ResourceKey.ResourceIdentifiers {
		switch id.IdentifierType.Name {
		case "VMEntityVCID":
			out.VCID = strings.TrimSpace(id.Value)
		case "VMEntityObjectID":
			out.ObjectID = id.Value
		case "VCURL":
			out.VCURL = strings.TrimSpace(id.Value)
		}
	}
	// One entry per adapter instance that collects it: the best one counts
	// (receiving data anywhere is receiving data).
	for i, st := range r.ResourceStatusStates {
		receiving := strings.EqualFold(st.ResourceStatus, "DATA_RECEIVING")
		if i == 0 || receiving {
			out.Status, out.State, out.StatusMessage = strings.TrimSpace(st.ResourceStatus), strings.TrimSpace(st.ResourceState), strings.TrimSpace(st.StatusMessage)
		}
		if receiving {
			break
		}
	}
	return out
}

// ListResources pages through every resource of the configured kind.
// It returns the resources and the total the server announced, so the caller
// can check expected vs received (no-gap rule 4).
func (c *Client) ListResources(ctx context.Context) ([]Resource, int, error) {
	return c.list(ctx, c.src.Aria.ResourceKind)
}

// ListAdapters lists the vCenter adapter instances (one per vCenter), whose
// VCID and VCURL name each VM's vCenter. One short paged list, hourly.
func (c *Client) ListAdapters(ctx context.Context) ([]Resource, error) {
	res, total, err := c.list(ctx, AdapterKind)
	if err == nil && len(res) < total {
		// Some came back: use them (each maps its own vCenter) and say so.
		// Before, one adapter added while paging left every vCenter unmapped.
		err = fmt.Errorf("adapter instances: server announced %d, received %d", total, len(res))
		if len(res) > 0 {
			slog.Warn("aria: "+err.Error()+"; using the ones received", "instance", c.src.Name)
			err = nil
		}
	}
	return res, err
}

func (c *Client) list(ctx context.Context, kind string) ([]Resource, int, error) {
	var out []Resource
	total := -1
	seen := map[string]bool{}
	size := max(c.src.Aria.PageSize, 1)
	var notes []string
	defer func() {
		if len(notes) > 0 {
			n := kind + ": " + strings.Join(notes, "; ")
			c.paging.Store(&n)
		}
	}()
	for page := 0; ; page++ {
		p, err := c.fetchPage(ctx, kind, page, size)
		if err != nil {
			return out, total, err
		}
		known := p.PageInfo.TotalCount != nil
		if len(p.ResourceList) == 0 && !known && (page == 0 || p.StatusCode >= 400) {
			// No resourceList and no pageInfo: not a list answer. Real
			// Aria sends pageInfo (totalCount 0) even for an empty list.
			// Taken as an empty list it replaced all 36k VMs with none and
			// the cycle ended "healthy" with nothing to ask.
			return out, total, fmt.Errorf("list %s: the answer is not a resource list (HTTP 200 with %s)", kind, answerNote(p.StatusCode, p.Message))
		}
		if known {
			total = *p.PageInfo.TotalCount
		}
		added := 0
		for _, r := range p.ResourceList {
			// A resource created or deleted while paging shifts the pages:
			// one may come twice. Keep it once.
			if seen[r.Identifier] || r.Identifier == "" {
				continue
			}
			seen[r.Identifier] = true
			added++
			out = append(out, r.resource())
		}
		got := len(p.ResourceList)
		if got == 0 {
			break
		}
		if added == 0 && page > 0 {
			// The server answered a page we already had (it ignores
			// "page", or the paging loops): stop instead of asking forever.
			notes = append(notes, fmt.Sprintf("page %d repeated earlier resources: paging stopped", page))
			return out, max(total, len(out)), fmt.Errorf("list %s: page %d repeated earlier resources; paging stopped at %d", kind, page, len(out))
		}
		if known && len(out) >= total {
			return out, total, nil
		}
		if got < size {
			if page == 0 {
				// A short first page with more to come (announced, or
				// unknown): the server caps the page size (Aria caps it on
				// some versions, whatever was asked). Go on with its size:
				// page 1 then starts right after what came. With no
				// totalCount this is one call more per hourly list.
				if known {
					notes = append(notes, fmt.Sprintf("server pages by %d, not %d", got, size))
				} else {
					notes = append(notes, fmt.Sprintf("no pageInfo.totalCount, first page %d of %d asked: paged until an empty page", got, size))
				}
				size = got
				continue
			}
			if !known {
				return out, len(out), nil // the last page
			}
			// Announced more but a short page: resources deleted while
			// paging. Ask on until an empty page or the total.
		}
		if !known && page == 0 {
			notes = append(notes, "no pageInfo.totalCount: paged until a short or empty page")
		}
	}
	if total < 0 {
		total = len(out) // no totalCount at all: what came is all there is
	}
	return out, total, nil
}

// MapVCenters maps each vCenter instance UUID (VMEntityVCID) to a kuparashit
// vCenter name, from the adapter instances. In order: the configured
// overrides (keyed by VCID, VCURL, VCURL host or adapter name), then a
// case-insensitive match of the VCURL host (full name, then first DNS label)
// or the adapter name against names (the topology's vCenter names). A
// vCenter that matches nothing is left out (its VMs get an empty vc).
func MapVCenters(adapters []Resource, names []string, overrides map[string]string) map[string]string {
	ov := make(map[string]string, len(overrides))
	for k, v := range overrides {
		ov[strings.ToLower(strings.TrimSpace(k))] = v
	}
	exact := make(map[string]string, len(names))
	label := map[string]string{} // first DNS label of a kuparashit name, when unique
	for _, n := range names {
		l := strings.ToLower(strings.Trim(n, " \t."))
		exact[l] = n
		f, _, _ := strings.Cut(l, ".")
		if have, ok := label[f]; ok && have != n {
			label[f] = "" // two names share it: never guess
		} else {
			label[f] = n
		}
	}
	out := map[string]string{}
	// Matches made by the first DNS label alone ("vc07.corp.local" and
	// "vc07.dr.local" both reach a kuparashit "vc07"): when two different
	// hosts land on one name that way, one of them is the wrong vCenter and
	// both would merge their VMs, so neither is kept.
	weak := map[string]map[string]bool{} // name -> hosts matched by label only
	weakID := map[string][]string{}      // name -> VCIDs matched by label only
	for _, a := range adapters {
		if a.VCID == "" {
			continue
		}
		host := urlHost(a.VCURL)
		first, _, _ := strings.Cut(host, ".")
		name := strings.ToLower(strings.TrimSpace(a.Name))
		keys := []string{strings.ToLower(a.VCID), strings.ToLower(a.VCURL), host, name}
		if v := firstOf(ov, keys...); v != "" {
			out[strings.ToLower(a.VCID)] = v
			continue
		}
		if v := firstOf(exact, host, name); v != "" {
			out[strings.ToLower(a.VCID)] = v
			continue
		}
		v := firstOf(exact, first)
		if v == "" {
			v = firstOf(label, first)
		}
		if v == "" {
			continue
		}
		out[strings.ToLower(a.VCID)] = v
		if host != "" && strings.Contains(host, ".") && net.ParseIP(host) == nil {
			if weak[v] == nil {
				weak[v] = map[string]bool{}
			}
			weak[v][host] = true
			weakID[v] = append(weakID[v], strings.ToLower(a.VCID))
		}
	}
	for v, hosts := range weak {
		if len(hosts) > 1 {
			for _, id := range weakID[v] {
				delete(out, id)
			}
		}
	}
	return out
}

func firstOf(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if k == "" {
			continue
		}
		if v := m[k]; v != "" {
			return v
		}
	}
	return ""
}

// urlHost is the lower-case host of a VCURL ("https://vc07.corp.local/sdk",
// "vc07.corp.local:443" or a bare host).
func urlHost(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "//" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
}

// Sample is one value at its SOURCE timestamp (no-gap rule 2).
type Sample struct {
	ResourceID string
	Key        string
	Time       time.Time
	Value      float64
}

type statsQuery struct {
	ResourceID         []string `json:"resourceId"`
	StatKey            []string `json:"statKey"`
	Begin              int64    `json:"begin"`
	End                int64    `json:"end"`
	RollUpType         string   `json:"rollUpType"`
	IntervalType       string   `json:"intervalType"`
	IntervalQuantifier int      `json:"intervalQuantifier"`
	Metrics            bool     `json:"metrics,omitempty"`
}

type statList struct {
	Stat []struct {
		Timestamps []statNum `json:"timestamps"`
		StatKey    struct {
			Key string `json:"key"`
		} `json:"statKey"`
		Data []statNum `json:"data"`
	} `json:"stat"`
}

// statNum is one stat value or timestamp, read leniently: Aria sends
// numbers, but values also come as strings ("1.25"), null, "NaN",
// "Infinity" or "N/A" (a VM powered off, a counter not collected). One of
// those used to fail the decode of the whole batch, and so the cycle, and
// the same window again every cycle. Now only that point is left out; a
// null is never read as 0 (a VM with 0 ms latency is a lie).
type statNum struct {
	v   float64
	ok  bool
	raw string // as sent, for the problem line
}

func (n *statNum) UnmarshalJSON(b []byte) error {
	*n = statNum{raw: strings.TrimSpace(string(b))}
	s := n.raw
	if strings.HasPrefix(s, `"`) {
		var str string
		if json.Unmarshal(b, &str) != nil {
			return nil
		}
		s = strings.TrimSpace(str)
		n.raw = str
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil // not a number: left out by flatten
	}
	n.v, n.ok = f, true
	return nil
}

// time reads a timestamp: epoch milliseconds, or seconds (a value below
// 1e11, before 1973 in ms) as some proxies and older builds send them.
func (n statNum) time() (time.Time, bool) {
	if !n.ok || n.v <= 0 {
		return time.Time{}, false
	}
	ms := int64(n.v)
	if n.v < 1e11 {
		ms = int64(n.v * 1000)
	}
	return time.UnixMilli(ms).UTC(), true
}

// statsResponse: real answers carry "stat-list"; the published schema names
// the same object "stats", so both are read.
type statsResponse struct {
	// An error object sent with HTTP 200 (see listPage).
	Message    string `json:"message"`
	StatusCode int    `json:"httpStatusCode"`
	Values     []struct {
		ResourceID string   `json:"resourceId"`
		StatList   statList `json:"stat-list"`
		Stats      statList `json:"stats"`
	} `json:"values"`
}

// DecodeStream decodes as the bytes arrive. An empty body (a 204, or a 200
// with nothing: no resource of the batch has data) is an empty answer, not
// a failed batch.
func (r *statsResponse) DecodeStream(in io.Reader) error {
	err := json.NewDecoder(in).Decode(r)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// Skipped counts what flatten left out of an answer.
type Skipped struct {
	Values       int    // points whose value or timestamp is not a number (null, "NaN", "N/A")
	ValueExample string // the first one, as sent
	Stats        int    // stats whose timestamps and values differ in length
	StatsExample string
}

func (s *Skipped) add(o Skipped) {
	if s.ValueExample == "" {
		s.ValueExample = o.ValueExample
	}
	if s.StatsExample == "" {
		s.StatsExample = o.StatsExample
	}
	s.Values += o.Values
	s.Stats += o.Stats
}

// Lines are the plain problem lines (collector problems, probe output).
func (s Skipped) Lines() []string {
	var out []string
	if s.Values > 0 {
		out = append(out, fmt.Sprintf("%d values SANset cannot read (%q): left out", s.Values, s.ValueExample))
	}
	if s.Stats > 0 {
		out = append(out, fmt.Sprintf("%d stats with timestamps and values of different length (first: %s): left out", s.Stats, s.StatsExample))
	}
	return out
}

// Answer is one stats query's result.
type Answer struct {
	Samples []Sample
	Seen    map[string]bool // resource IDs that came back
	Skipped Skipped
	// Refused are resource IDs whose half of a split batch Aria refused
	// again (deleted since the hourly list, or a resource it cannot
	// answer for). RefusedErr is that answer.
	Refused    []string
	RefusedErr error
}

func (a *Answer) merge(o Answer) {
	a.Samples = append(a.Samples, o.Samples...)
	if a.Seen == nil {
		a.Seen = map[string]bool{}
	}
	for id := range o.Seen {
		a.Seen[id] = true
	}
	a.Skipped.add(o.Skipped)
	a.Refused = append(a.Refused, o.Refused...)
	if a.RefusedErr == nil {
		a.RefusedErr = o.RefusedErr
	}
}

// QueryStats fetches 5-minute averages for ids between begin and end, in
// one call.
func (c *Client) QueryStats(ctx context.Context, ids []string, begin, end time.Time) (Answer, error) {
	a, err := c.queryStatsWith(ctx, ids, c.queryKeys(), begin, end)
	if err == nil {
		c.unalias(&a)
	}
	return a, err
}

// queryStatsWith is QueryStats for the given stat keys (no aliases applied).
func (c *Client) queryStatsWith(ctx context.Context, ids, keys []string, begin, end time.Time) (Answer, error) {
	q := statsQuery{
		ResourceID: ids, StatKey: keys,
		Begin: begin.UnixMilli(), End: end.UnixMilli(),
		RollUpType: "AVG", IntervalType: "MINUTES", IntervalQuantifier: 5,
		Metrics: true,
	}
	if c.learn.metricsDropped() {
		q.Metrics = false
	}
	var resp statsResponse
	if err := c.authed(ctx, func() error {
		resp = statsResponse{}
		err := c.http.PostJSON(ctx, pathQuery, q, &resp)
		var se *httpx.StatusError
		if q.Metrics && errors.As(err, &se) && se.Code == http.StatusBadRequest && strings.Contains(strings.ToLower(se.Body), "metrics") {
			// This release refuses the optional "metrics" field: ask again
			// without it, and keep doing so for the hour.
			q.Metrics = false
			c.learn.dropMetricsNow()
			if c.learn.once("metrics") {
				slog.Warn("aria: this Aria refuses the optional stats field \"metrics\"; asking without it", "instance", c.src.Name)
			}
			resp = statsResponse{}
			err = c.http.PostJSON(ctx, pathQuery, q, &resp)
		}
		if err != nil {
			return err
		}
		if resp.StatusCode >= 400 && len(resp.Values) == 0 {
			// Error JSON under HTTP 200: as the status it names, so a 500
			// for a too large or bad batch splits it and a 401 logs in again.
			return &httpx.StatusError{Method: "POST", Path: pathQuery, Code: resp.StatusCode, Body: answerNote(resp.StatusCode, resp.Message)}
		}
		return nil
	}); err != nil {
		return Answer{}, err
	}
	return flatten(resp), nil
}

func answerNote(code int, msg string) string {
	if code == 0 && msg == "" {
		return "no resourceList"
	}
	return fmt.Sprintf("httpStatusCode %d: %s", code, msg)
}

// QueryBatch is QueryStats for one batch, which Aria may refuse whole for
// one bad resource in it (a VM deleted since the hourly list: 404, 400 or
// 500; or one resource's answer that does not decode). Then the batch is
// split in two, once: a half that answers is kept, a half refused again is
// returned in Refused and left out (the caller skips those IDs until the
// next list). Only when both halves fail is the batch an error. noSplit,
// shared by the batches of one cycle, stops further splits once a split
// failed whole (Aria refuses everything: no point doubling the calls).
func (c *Client) QueryBatch(ctx context.Context, ids []string, begin, end time.Time, noSplit *atomic.Bool) (Answer, error) {
	a, err := c.QueryStats(ctx, ids, begin, end)
	if err == nil || !refusable(err) || (noSplit != nil && noSplit.Load()) {
		return a, err
	}
	if len(ids) == 1 {
		return Answer{Seen: map[string]bool{}, Refused: ids, RefusedErr: err}, nil
	}
	half := len(ids) / 2
	var out Answer
	ok := 0
	var firstErr error
	for _, part := range [][]string{ids[:half], ids[half:]} {
		pa, perr := c.QueryStats(ctx, part, begin, end)
		switch {
		case perr == nil:
			ok++
			out.merge(pa)
		case refusable(perr):
			out.merge(Answer{Refused: part, RefusedErr: perr})
			if firstErr == nil {
				firstErr = perr
			}
		default:
			return Answer{}, perr
		}
	}
	if ok == 0 {
		if noSplit != nil {
			noSplit.Store(true)
		}
		return Answer{}, err
	}
	return out, nil
}

// refusable: an answer that one bad resource in the batch may cause.
// Never 401 (token), 403, 429 or 503 (load): those are about all of it.
func refusable(err error) bool {
	var se *httpx.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusInternalServerError:
			return true
		}
		return false
	}
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	return errors.As(err, &syn) || errors.As(err, &typ)
}

func flatten(resp statsResponse) Answer {
	a := Answer{Seen: make(map[string]bool, len(resp.Values))}
	sk := &a.Skipped
	for _, v := range resp.Values {
		if v.ResourceID == "" {
			continue
		}
		a.Seen[v.ResourceID] = true
		for _, s := range append(v.StatList.Stat, v.Stats.Stat...) {
			if len(s.Timestamps) != len(s.Data) {
				// Which value goes with which time is unknown: skip this
				// stat only. Failing the batch would fail the cycle, and
				// the same window again every cycle, for every VM.
				sk.Stats++
				if sk.StatsExample == "" {
					sk.StatsExample = v.ResourceID + " " + s.StatKey.Key + fmt.Sprintf(" (%d timestamps, %d values)", len(s.Timestamps), len(s.Data))
				}
				continue
			}
			for i, ts := range s.Timestamps {
				t, okT := ts.time()
				d := s.Data[i]
				if !okT || !d.ok {
					sk.Values++
					if sk.ValueExample == "" {
						sk.ValueExample = d.raw
						if d.ok {
							sk.ValueExample = "timestamp " + ts.raw
						}
					}
					continue
				}
				a.Samples = append(a.Samples, Sample{ResourceID: v.ResourceID, Key: s.StatKey.Key, Time: t, Value: d.v})
			}
		}
	}
	if sk.Stats > 0 {
		slog.Warn("aria: stats skipped, timestamps and values differ in length", "stats", sk.Stats, "first", sk.StatsExample)
	}
	return a
}

// Probe runs one full read-only cycle: login, list resources, query the last
// window for every resource in batches, logout.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeAria, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.http.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()

	if err := rec.Step("login", func() (int, error) { return 0, c.Login(ctx) }); err != nil {
		return rec.Finish(explained(err))
	}
	err := c.cycle(ctx, rec, now)
	c.Logout(context.WithoutCancel(ctx)) // before Finish, so the call is counted
	return rec.Finish(explained(err))
}

// explained puts the plain reason (DNS, TLS, refused, 401 ...) in front of
// the error the probe prints.
func explained(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(sources.Explain(err))
}

func (c *Client) cycle(ctx context.Context, rec *probe.Recorder, now time.Time) error {
	var res []Resource
	var total int
	err := rec.Step("list "+c.src.Aria.ResourceKind, func() (int, error) {
		var err error
		res, total, err = c.ListResources(ctx)
		return len(res), err
	})
	if err != nil {
		return err
	}
	rec.R.Objects = len(res)
	if p := c.paging.Load(); p != nil {
		rec.R.Check(probe.Info, "aria paging", *p)
	}
	if total != len(res) {
		rec.R.Note("list_mismatch", fmt.Sprintf("server announced %d, received %d", total, len(res)))
	}
	res, gone := liveOnly(res)
	if gone > 0 {
		rec.R.Check(probe.Info, "aria resources", fmt.Sprintf("%d VMs Aria marks NOT_EXISTING (deleted in vCenter, kept until Aria's retention ends): left out", gone))
	}

	// The collector maps each VM to its vCenter through the adapter instances (hourly).
	var ads []Resource
	_ = rec.Step("list vCenter adapter instances", func() (int, error) {
		var err error
		ads, err = c.ListAdapters(ctx)
		withURL := 0
		for _, a := range ads {
			if a.VCID != "" && a.VCURL != "" {
				withURL++
			}
		}
		rec.R.Note("vcenter adapters", fmt.Sprintf("%d, %d with VCID and VCURL", len(ads), withURL))
		return len(ads), err
	})

	if bad, n := notCollecting(ads, func(a Resource) string {
		if h := urlHost(a.VCURL); h != "" {
			return h
		}
		return a.Name
	}); n > 0 {
		rec.R.Check(probe.Warn, "aria vcenter adapters", fmt.Sprintf("%d of %d not receiving data: %s", n, len(ads), bad))
	}
	ids := make([]string, 0, len(res))
	gone, notCollecting := 0, 0
	for _, r := range res {
		if r.Gone {
			gone++
			continue
		}
		if !r.Collecting() {
			notCollecting++
		}
		ids = append(ids, r.ID)
	}
	if gone > 0 {
		rec.R.Check(probe.Info, "aria resources", fmt.Sprintf("%d listed VMs no longer exist in vCenter (NOT_EXISTING): not asked for numbers", gone))
	}
	if notCollecting > 0 {
		rec.R.Check(probe.Info, "aria resources", fmt.Sprintf("%d VMs Aria says it receives no data for (resourceStatus other than DATA_RECEIVING)", notCollecting))
	}
	// Peak stats (peakkeys.go): which keys one VM has, classified; the
	// chosen ones join the stats query below.
	if len(ids) > 0 {
		var have []string
		if err := rec.Step("stat keys of one VM (peaks)", func() (int, error) {
			var err error
			have, err = c.StatKeysOf(ctx, ids[0])
			return len(have), err
		}); err == nil {
			listed := map[string]bool{}
			for _, k := range have {
				listed[k] = true
			}
			// Not yet known which configured keys have numbers (a listed key
			// can be empty): every peak found is asked once here.
			c.learnPeaks(have, nil)
			if l := peakLine(c.Peaks()); l != "" {
				rec.R.Check(probe.Info, "aria peak keys", "worst 20 s of each 5 minutes read as: "+l)
			} else {
				rec.R.Check(probe.Info, "aria peak keys", "no peak keys beyond the configured ones: charts show 5-minute averages"+configuredPeaks(c.src.Aria.StatKeys, listed))
			}
		}
	}
	end := now
	begin := end.Add(-2 * c.src.Interval.Duration)
	batches := chunk(ids, c.src.Aria.BatchSize)

	// Run batches with as many workers as the budget has sessions.
	type result struct {
		samples, missing int
		newest           time.Time
		err              error
		perKey           map[string]int       // samples per stat key
		aligned          int                  // samples on a 5-minute boundary
		vcNewest         map[string]time.Time // newest sample per VMEntityVCID
		skipped          Skipped
		refused          int
		refusedErr       error
	}
	var noSplit atomic.Bool
	vcidOf := make(map[string]string, len(res))
	for _, r := range res {
		vcidOf[r.ID] = strings.ToLower(r.VCID)
	}
	results := make([]result, len(batches))
	var wg sync.WaitGroup
	sem := make(chan struct{}, c.src.Budget.MaxSessions)
	t0 := time.Now()
	c0 := c.http.Stats()
	for i, b := range batches {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, b []string) {
			defer wg.Done()
			defer func() { <-sem }()
			a, err := func() (a Answer, err error) {
				defer sched.CatchInto(&err)
				return c.QueryBatch(ctx, b, begin, end, &noSplit)
			}()
			samples, seen := a.Samples, a.Seen
			r := result{samples: len(samples), err: err, perKey: map[string]int{}, vcNewest: map[string]time.Time{},
				skipped: a.Skipped, refused: len(a.Refused), refusedErr: a.RefusedErr}
			// Without data: not answered, or answered with no point (Aria
			// also answers an empty stat list for a VM it has nothing for).
			withData := make(map[string]bool, len(b))
			for _, s := range samples {
				withData[s.ResourceID] = true
			}
			for _, id := range b {
				if !seen[id] || !withData[id] {
					r.missing++
				}
			}
			for _, s := range samples {
				if s.Time.After(r.newest) {
					r.newest = s.Time
				}
				r.perKey[s.Key]++
				if s.Time.UnixMilli()%(5*60*1000) == 0 {
					r.aligned++
				}
				if vc := vcidOf[s.ResourceID]; s.Time.After(r.vcNewest[vc]) {
					r.vcNewest[vc] = s.Time
				}
			}
			results[i] = r
		}(i, b)
	}
	wg.Wait()

	var samples, missing, failed, aligned, refused int
	var newest time.Time
	var firstErr, refusedErr error
	var skipped Skipped
	perKey := map[string]int{}
	vcNewest := map[string]time.Time{}
	for _, r := range results {
		samples += r.samples
		missing += r.missing
		skipped.add(r.skipped)
		refused += r.refused
		if refusedErr == nil {
			refusedErr = r.refusedErr
		}
		aligned += r.aligned
		for k, n := range r.perKey {
			perKey[k] += n
		}
		for vc, t := range r.vcNewest {
			if t.After(vcNewest[vc]) {
				vcNewest[vc] = t
			}
		}
		if r.err != nil {
			failed++
			if firstErr == nil {
				firstErr = r.err
			}
		}
		if r.newest.After(newest) {
			newest = r.newest
		}
	}
	c1 := c.http.Stats()
	st := probe.Step{
		Name:     fmt.Sprintf("stats query, %d batches of <= %d", len(batches), c.src.Aria.BatchSize),
		Duration: time.Since(t0), Objects: samples, Calls: c1.Calls - c0.Calls, Bytes: c1.Bytes - c0.Bytes,
	}
	if firstErr != nil {
		st.Err = fmt.Sprintf("%d of %d batches failed, first: %v", failed, len(batches), firstErr)
	}
	rec.R.Steps = append(rec.R.Steps, st)
	rec.R.Note("samples", strconv.Itoa(samples))
	rec.R.Note("resources_without_data", strconv.Itoa(missing))
	// One bad item never fails the cycle; each kind left out is one line.
	for _, l := range skipped.Lines() {
		rec.R.Check(probe.Warn, "aria stats left out", l)
	}
	if refused > 0 {
		rec.R.Check(probe.Warn, "aria stats left out", fmt.Sprintf("%d resources refused by the stats query (%v): left out until the next list", refused, refusedErr))
	}
	if n := c.Relogins(); n > 0 {
		rec.R.Check(probe.Warn, "aria token", fmt.Sprintf("the token was refused mid-cycle (401) %d times: logged in again", n))
	}
	if !newest.IsZero() {
		rec.R.Note("lag", now.Sub(newest).Round(time.Second).String())
	}
	staleAfter := StaleAfter(c.src.Interval.Duration)
	switch {
	case firstErr == nil && len(ids) > 0 && samples == 0:
		rec.R.Check(probe.Warn, "aria data", fmt.Sprintf("every stats query answered, but no numbers for any of the %d VMs: Aria is not collecting (adapters, collectors or cloud proxies)", len(ids)))
	case !newest.IsZero() && now.Sub(newest) > staleAfter:
		rec.R.Check(probe.Warn, "aria data", fmt.Sprintf("the newest number is %s old (more than %s): Aria answers but is not collecting new data", now.Sub(newest).Round(time.Minute), staleAfter))
	}
	// Site checks (docs/probe-results.md): which stat keys this version
	// knows (a key with 0 samples is not collected or not named so here),
	// whether rolled-up timestamps sit on 5-minute boundaries, and how far
	// each vCenter's newest sample is behind (a remote collector or cloud
	// proxy publishing late; an adapter that stopped).
	var keys []string
	for _, k := range c.src.Aria.StatKeys {
		keys = append(keys, fmt.Sprintf("%s=%d", k, perKey[k]))
	}
	rec.R.Note("samples_per_key", strings.Join(keys, ", "))
	if samples > 0 {
		for _, k := range c.src.Aria.StatKeys {
			if perKey[k] == 0 {
				rec.R.Check(probe.Warn, "aria stat keys", emptyKeyLine(k, len(res)))
			}
		}
	}
	if samples > 0 {
		rec.R.Note("timestamps_on_5min_boundary", fmt.Sprintf("%d of %d", aligned, samples))
	}
	hostOf := map[string]string{}
	for _, a := range ads {
		if h := urlHost(a.VCURL); h != "" {
			hostOf[strings.ToLower(a.VCID)] = h
		} else if a.Name != "" {
			hostOf[strings.ToLower(a.VCID)] = a.Name
		}
	}
	var lags []string
	for vc, t := range vcNewest {
		name := hostOf[vc]
		if name == "" {
			name = vc
		}
		if name == "" {
			name = "(no VCID)"
		}
		lags = append(lags, fmt.Sprintf("%s=%s", name, now.Sub(t).Round(time.Second)))
	}
	sort.Strings(lags)
	if len(lags) > 0 {
		rec.R.Note("lag_per_vcenter", strings.Join(lags, ", "))
	}
	c.probeHosts(ctx, rec, now)
	if firstErr != nil {
		return fmt.Errorf("stats query: %w", firstErr)
	}
	return nil
}

func chunk(ids []string, n int) [][]string {
	var out [][]string
	for len(ids) > 0 {
		k := min(n, len(ids))
		out = append(out, ids[:k])
		ids = ids[k:]
	}
	return out
}

// notCollecting lists the adapters Aria says are not collecting, grouped by
// status and message ("vc02, vc04 (NO_DATA_RECEIVING: certificate
// expired)"), and how many there are.
func notCollecting(ads []Resource, name func(Resource) string) (string, int) {
	by := map[string][]string{}
	n := 0
	for _, a := range ads {
		if a.Collecting() && !a.Gone {
			continue
		}
		n++
		k := a.Status
		if a.Gone {
			k += " " + a.State
		}
		if a.StatusMessage != "" {
			k += ": " + a.StatusMessage
		}
		by[k] = append(by[k], name(a))
	}
	var parts []string
	for k, names := range by {
		sort.Strings(names)
		parts = append(parts, strings.Join(names, ", ")+" ("+strings.TrimSpace(k)+")")
	}
	sort.Strings(parts)
	return strings.Join(parts, "; "), n
}
