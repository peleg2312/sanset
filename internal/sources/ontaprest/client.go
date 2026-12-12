// Package ontaprest reads one NetApp ONTAP cluster directly over its REST
// API with a read-only account, as a light, built-in Harvest: it writes the
// series Harvest's exporter has (lun_labels, lun_size, lun_avg_read_latency,
// fc_lif_labels, qos_detail_volume_resource_latency...), with the same names
// and labels plus sanset_source="ontap-rest", so the ONTAP inventory, every
// NetApp page and the diagnosis work unchanged (docs/vendor/ontap-rest.md).
//
// Load: GET only, one call at a time (the source's budget), fields= naming
// only what SANset uses, max_records paging that follows _links.next, the
// inventory hourly (a count check every 15 minutes reads it early), the
// numbers every cycle from the counter manager tables (ONTAP 9.11+) with
// counters.name= naming only the counters used, else from the objects'
// cumulative statistics (9.7+). A path or field this release does not have
// is remembered for an hour and not asked again.
package ontaprest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sched"
)

// Source is the source type label of every metric and problem.
const Source = config.TypeONTAPRest

// learnTTL: how long a refused path or field is not asked again.
const learnTTL = time.Hour

// Client talks to one cluster's REST API.
type Client struct {
	src  config.Source
	http *httpx.Client

	kind string // KindONTAP, KindAIQUM or KindConsole: what the address is
	// agent is NetApp Console's agent id (x-agent-id), learned from the agent.
	agent string
	// prefix routes every ONTAP path through Unified Manager's API gateway:
	// /api/storage/luns becomes /api/gateways/<cluster uuid>/storage/luns
	// (aiqum.go). Empty for a cluster read directly.
	prefix string

	mu      sync.Mutex
	missing map[string]time.Time // path -> when it answered "not here"
	refused map[string]time.Time // path+" "+field -> when the field was refused
	now     func() time.Time
}

// New builds the client. transport may be nil.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	return newKind(src, transport, KindONTAP)
}

// newKind builds the client for what the address is (detect.go): the
// sign-in check path differs between ONTAP, Unified Manager and Console.
func newKind(src config.Source, transport http.RoundTripper, kind string) (*Client, error) {
	c := &Client{src: src, kind: kind, missing: map[string]time.Time{}, refused: map[string]time.Time{}, now: time.Now}
	authPath := pathCluster
	probe := pathCluster + "?fields=name"
	switch kind {
	case KindAIQUM:
		authPath, probe = pathUMClusters, pathUMClusters+"?max_records=1&fields=name"
	case KindConsole:
		authPath, probe = pathConsoleWEs, pathConsoleWEs
	}
	var err error
	c.http, err = httpx.New(httpx.Options{
		// A counter table of a big cluster can take a while to start answering.
		ResponseHeaderTimeout: max(src.Deadline()/2, 30*time.Second),
		BaseURL:               src.URL,
		CAFile:                src.CAFile,
		TLSServerName:         src.TLSServerName,
		InsecureSkipVerify:    src.InsecureSkipVerify,
		LegacyTLS:             src.TLSLegacy,
		Budget:                sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:                src.Type, Instance: src.Name,
		Retries:        src.Budget.RetryCount(),
		Auth:           c.auth,
		Transport:      transport,
		AuthPaths:      []string{authPath},
		AuthProbe:      probe,
		ErrorBodyLimit: 4096,
		Final: func(code int, body []byte) bool {
			// ONTAP's own error object on a 5xx (an API that refused, not a busy server).
			return code == http.StatusInternalServerError && strings.Contains(string(body), `"error"`) && !strings.Contains(string(body), "busy")
		},
	})
	return c, err
}

const pathCluster = "/api/cluster"

func (c *Client) auth(r *http.Request) {
	if c.kind == KindConsole {
		c.consoleAuth(r)
		return
	}
	pw, err := c.src.Password()
	if err != nil {
		return
	}
	r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.src.Username+":"+pw)))
}

// Stats are the calls and bytes so far.
func (c *Client) Stats() httpx.Stats { return c.http.Stats() }

// page is one answer of a collection GET.
type page[T any] struct {
	Records    []T `json:"records"`
	NumRecords int `json:"num_records"`
	Links      struct {
		Next struct {
			Href string `json:"href"`
		} `json:"next"`
	} `json:"_links"`
	date time.Time
}

func (p *page[T]) RequestHeaders() http.Header { return nil }
func (p *page[T]) ResponseHeaders(_ int, h http.Header) {
	if t, err := http.ParseTime(h.Get("Date")); err == nil {
		p.date = t
	}
}

// one is a single-object answer that keeps the server's Date.
type one[T any] struct {
	v    T
	date time.Time
}

func (o *one[T]) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &o.v) }
func (o *one[T]) RequestHeaders() http.Header  { return nil }
func (o *one[T]) ResponseHeaders(_ int, h http.Header) {
	if t, err := http.ParseTime(h.Get("Date")); err == nil {
		o.date = t
	}
}

// errNotHere: the path is not on this ONTAP release (remembered for an hour).
var errNotHere = errors.New("not on this ONTAP release")

// isMissing: 404, 405, 501, a redirect, or ONTAP's "API not found" error.
func isMissing(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errNotHere) {
		return true
	}
	var se *httpx.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented,
			http.StatusSeeOther, http.StatusMovedPermanently, http.StatusFound,
			http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			return true
		case http.StatusBadRequest:
			b := strings.ToLower(se.Body)
			// "API not found" (code 3), "table ... not found" on the counter manager.
			return strings.Contains(b, "api not found") || strings.Contains(b, `"code": "3"`) || strings.Contains(b, `"code":"3"`) ||
				(strings.Contains(b, "table") && strings.Contains(b, "not found"))
		}
		return false
	}
	var syn *json.SyntaxError
	return errors.As(err, &syn) || strings.Contains(err.Error(), "invalid character '<'")
}

// badField returns the field ONTAP named as unknown in a 400 answer, or "".
// ONTAP: {"error":{"message":"The value \"x\" is invalid for field \"fields\"",
// "code":"262197","target":"fields"}} or "Unexpected argument \"x\"." (262179).
var badFieldRE = regexp.MustCompile(`(?:value|argument|field)\s+\\?"([A-Za-z0-9_.#*]+)\\?"`)

func badField(err error) (field string, is400 bool) {
	var se *httpx.StatusError
	if !errors.As(err, &se) || se.Code != http.StatusBadRequest {
		return "", false
	}
	for _, m := range badFieldRE.FindAllStringSubmatch(se.Body, -1) {
		if m[1] != "fields" && m[1] != "counters.name" {
			return m[1], true
		}
	}
	return "", true
}

func (c *Client) isMissingPath(path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.missing[path]
	if ok && c.now().Sub(t) > learnTTL {
		delete(c.missing, path)
		return false
	}
	return ok
}

func (c *Client) setMissing(path string) {
	c.mu.Lock()
	c.missing[path] = c.now()
	c.mu.Unlock()
}

func (c *Client) fieldRefused(path, f string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.refused[path+" "+f]
	if ok && c.now().Sub(t) > learnTTL {
		delete(c.refused, path+" "+f)
		return false
	}
	return ok
}

func (c *Client) refuse(path, f string) {
	c.mu.Lock()
	c.refused[path+" "+f] = c.now()
	c.mu.Unlock()
}

// Refused lists the fields refused in the last hour, for the probe.
func (c *Client) Refused() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for k := range c.refused {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// list reads every record of a collection: fields = need (always asked)
// plus opt (dropped one by one when this release refuses them, remembered
// for an hour), max_records paging through _links.next. It returns the
// records, the fields that were asked, and the server time of the last page.
func list[T any](ctx context.Context, c *Client, path string, need, opt []string, params url.Values) ([]T, []string, time.Time, error) {
	if c.isMissingPath(path) {
		return nil, nil, time.Time{}, errNotHere
	}
	optAsk := slices.DeleteFunc(slices.Clone(opt), func(f string) bool { return c.fieldRefused(path, f) })
	for try := 0; ; try++ {
		fields := append(slices.Clone(need), optAsk...)
		q := url.Values{}
		for k, v := range params {
			q[k] = v
		}
		if len(fields) > 0 {
			q.Set("fields", strings.Join(fields, ","))
		}
		q.Set("max_records", fmt.Sprint(max(c.src.ONTAP.MaxRecords, 1)))
		q.Set("return_records", "true")
		q.Set("return_timeout", "120")
		out, at, err := pages[T](ctx, c, path+"?"+q.Encode())
		if err == nil {
			return out, fields, at, nil
		}
		if isMissing(err) {
			c.setMissing(path)
			return nil, nil, time.Time{}, fmt.Errorf("%s: %w (%v)", path, errNotHere, err)
		}
		f, is400 := badField(err)
		if !is400 || try >= len(opt)+1 || len(optAsk) == 0 {
			return nil, nil, time.Time{}, err
		}
		// Drop the named optional field, or every optional one when none is named.
		if i := slices.Index(optAsk, f); f != "" && i >= 0 {
			c.refuse(path, f)
			optAsk = slices.Delete(optAsk, i, i+1)
		} else {
			for _, o := range optAsk {
				c.refuse(path, o)
			}
			optAsk = nil
		}
	}
}

// pages follows _links.next from the first path. A next link that does not
// stay on the API (another host) is not followed.
func pages[T any](ctx context.Context, c *Client, first string) ([]T, time.Time, error) {
	var out []T
	var at time.Time
	next := first
	seen := map[string]bool{}
	for n := 0; next != "" && n < 10000; n++ {
		// A next link already read (a proxy or a bug that answers the same
		// page again): stop, not 10000 identical calls on the cluster.
		if seen[next] {
			break
		}
		seen[next] = true
		var p page[T]
		if err := c.http.GetJSON(ctx, c.gw(next), &p); err != nil {
			return nil, at, err
		}
		out = append(out, p.Records...)
		if !p.date.IsZero() {
			at = p.date
		}
		next = p.Links.Next.Href
		if next != "" && !strings.HasPrefix(next, "/api/") {
			u, err := url.Parse(next)
			if err != nil || !strings.HasPrefix(u.Path, "/api/") {
				break
			}
			next = u.RequestURI()
		}
		next = c.ungw(next)
	}
	return out, at, nil
}

// get reads one object.
func get[T any](ctx context.Context, c *Client, path string) (T, time.Time, error) {
	var o one[T]
	err := c.http.GetJSON(ctx, c.gw(path), &o)
	return o.v, o.date, err
}

// count asks how many records a collection has, with no record in the answer.
func (c *Client) count(ctx context.Context, path string) (int, error) {
	if c.isMissingPath(path) {
		return 0, errNotHere
	}
	var p page[json.RawMessage]
	err := c.http.GetJSON(ctx, c.gw(path+"?return_records=false"), &p)
	if isMissing(err) {
		c.setMissing(path)
	}
	return p.NumRecords, err
}

// SetClock replaces the client's clock (tests: a fake cluster's time).
func (c *Client) SetClock(now func() time.Time) { c.now = now }

// gw puts an ONTAP path through the gateway when the cluster is read through
// Unified Manager; a path already on the gateway is left alone.
func (c *Client) gw(p string) string {
	if c.prefix == "" || !strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/api/gateways/") {
		return p
	}
	return c.prefix + strings.TrimPrefix(p, "/api/")
}

// ungw turns a next link the gateway gave back into the plain ONTAP path
// (gw adds the prefix again), so both spellings work.
func (c *Client) ungw(p string) string {
	if c.prefix != "" && strings.HasPrefix(p, c.prefix) {
		return "/api/" + strings.TrimPrefix(p, c.prefix)
	}
	return p
}

// through returns a client of one cluster behind Unified Manager: the same
// connection, budget and counts as c (one AIQUM, one budget), its own
// learned paths and fields.
func (c *Client) through(uuid string) *Client {
	return &Client{src: c.src, http: c.http, kind: c.kind, prefix: "/api/gateways/" + uuid + "/",
		missing: map[string]time.Time{}, refused: map[string]time.Time{}, now: c.now}
}
