// Package aria reads VM latency, IOPS and throughput from Aria Operations /
// VCF Operations through the Suite API. Read-only: the only POSTs are token
// acquire/release and the stats query.
package aria

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sched"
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
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:       src.Budget.RetryCount(),
		PostAllowlist: []string{pathAcquire, pathRelease, pathQuery},
		Auth:          c.auth,
		Transport:     transport,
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
func (c *Client) authed(call func() error) error {
	c.mu.RLock()
	used, ok := c.scheme, c.schemeOK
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
	if ok || !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
		return err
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

// Login acquires a session token.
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
	if err := c.http.PostJSON(ctx, pathAcquire, body, &out); err != nil {
		return fmt.Errorf("aria login: %w", err)
	}
	if out.Token == "" {
		return fmt.Errorf("aria login: empty token")
	}
	c.mu.Lock()
	c.token = out.Token
	c.mu.Unlock()
	return nil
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
}

// AdapterKind is the resource kind of Aria's vCenter adapter instances.
const AdapterKind = "VMwareAdapter Instance"

type listPage struct {
	PageInfo struct {
		TotalCount int `json:"totalCount"`
	} `json:"pageInfo"`
	ResourceList []listResource `json:"resourceList"`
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
}

func (r listResource) resource() Resource {
	out := Resource{ID: r.Identifier, Name: r.ResourceKey.Name}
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
	if err == nil && len(res) != total {
		err = fmt.Errorf("adapter instances: server announced %d, received %d", total, len(res))
	}
	return res, err
}

func (c *Client) list(ctx context.Context, kind string) ([]Resource, int, error) {
	var out []Resource
	total := -1
	seen := map[string]bool{}
	for page := 0; ; page++ {
		q := url.Values{
			"adapterKind":  {"VMWARE"},
			"resourceKind": {kind},
			"page":         {strconv.Itoa(page)},
			"pageSize":     {strconv.Itoa(c.src.Aria.PageSize)},
		}
		var p listPage
		if err := c.authed(func() error { p = listPage{}; return c.http.GetJSON(ctx, pathList+"?"+q.Encode(), &p) }); err != nil {
			return out, total, err
		}
		total = p.PageInfo.TotalCount
		for _, r := range p.ResourceList {
			// A resource created or deleted while paging shifts the pages:
			// one may come twice. Keep it once.
			if seen[r.Identifier] {
				continue
			}
			seen[r.Identifier] = true
			out = append(out, r.resource())
		}
		if len(p.ResourceList) == 0 || len(out) >= total {
			return out, total, nil
		}
	}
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
		l := strings.ToLower(n)
		exact[l] = n
		f, _, _ := strings.Cut(l, ".")
		if have, ok := label[f]; ok && have != n {
			label[f] = "" // two names share it: never guess
		} else {
			label[f] = n
		}
	}
	out := map[string]string{}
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
		if v := firstOf(exact, host, first, name); v != "" {
			out[strings.ToLower(a.VCID)] = v
			continue
		}
		if v := firstOf(label, first); v != "" {
			out[strings.ToLower(a.VCID)] = v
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
	Metrics            bool     `json:"metrics"`
}

type statList struct {
	Stat []struct {
		Timestamps []int64 `json:"timestamps"`
		StatKey    struct {
			Key string `json:"key"`
		} `json:"statKey"`
		Data []float64 `json:"data"`
	} `json:"stat"`
}

// statsResponse: real answers carry "stat-list"; the published schema names
// the same object "stats", so both are read.
type statsResponse struct {
	Values []struct {
		ResourceID string   `json:"resourceId"`
		StatList   statList `json:"stat-list"`
		Stats      statList `json:"stats"`
	} `json:"values"`
}

// QueryStats fetches 5-minute averages for ids between begin and end.
// It returns the samples and the set of resource IDs that came back.
func (c *Client) QueryStats(ctx context.Context, ids []string, begin, end time.Time) ([]Sample, map[string]bool, error) {
	q := statsQuery{
		ResourceID: ids, StatKey: c.src.Aria.StatKeys,
		Begin: begin.UnixMilli(), End: end.UnixMilli(),
		RollUpType: "AVG", IntervalType: "MINUTES", IntervalQuantifier: 5,
		Metrics: true,
	}
	var resp statsResponse
	if err := c.authed(func() error { resp = statsResponse{}; return c.http.PostJSON(ctx, pathQuery, q, &resp) }); err != nil {
		return nil, nil, err
	}
	return flatten(resp)
}

func flatten(resp statsResponse) ([]Sample, map[string]bool, error) {
	var out []Sample
	seen := make(map[string]bool, len(resp.Values))
	bad, badKey := 0, ""
	defer func() {
		if bad > 0 {
			slog.Warn("aria: stats skipped, timestamps and values differ in length", "stats", bad, "first", badKey)
		}
	}()
	for _, v := range resp.Values {
		seen[v.ResourceID] = true
		for _, s := range append(v.StatList.Stat, v.Stats.Stat...) {
			if len(s.Timestamps) != len(s.Data) {
				// Which value goes with which time is unknown: skip this
				// stat only. Failing the batch would fail the cycle, and
				// the same window again every cycle, for every VM.
				bad++
				if badKey == "" {
					badKey = v.ResourceID + " " + s.StatKey.Key + fmt.Sprintf(" (%d timestamps, %d values)", len(s.Timestamps), len(s.Data))
				}
				continue
			}
			for i, ts := range s.Timestamps {
				out = append(out, Sample{ResourceID: v.ResourceID, Key: s.StatKey.Key, Time: time.UnixMilli(ts).UTC(), Value: s.Data[i]})
			}
		}
	}
	return out, seen, nil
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
		return rec.Finish(err)
	}
	err := c.cycle(ctx, rec, now)
	c.Logout(context.WithoutCancel(ctx)) // before Finish, so the call is counted
	return rec.Finish(err)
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
	if total != len(res) {
		rec.R.Note("list_mismatch", fmt.Sprintf("server announced %d, received %d", total, len(res)))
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

	ids := make([]string, len(res))
	for i, r := range res {
		ids[i] = r.ID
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
	}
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
			samples, seen, err := c.QueryStats(ctx, b, begin, end)
			r := result{samples: len(samples), err: err, perKey: map[string]int{}, vcNewest: map[string]time.Time{}}
			for _, id := range b {
				if !seen[id] {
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

	var samples, missing, failed, aligned int
	var newest time.Time
	var firstErr error
	perKey := map[string]int{}
	vcNewest := map[string]time.Time{}
	for _, r := range results {
		samples += r.samples
		missing += r.missing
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
	if !newest.IsZero() {
		rec.R.Note("lag", now.Sub(newest).Round(time.Second).String())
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
