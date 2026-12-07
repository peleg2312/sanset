// Package aria reads VM latency, IOPS and throughput from Aria Operations /
// VCF Operations through the Suite API. Read-only: the only POSTs are token
// acquire/release and the stats query.
package aria

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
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
}

// New builds a client. transport is nil outside tests.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	c := &Client{src: src}
	h, err := httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		InsecureSkipVerify: src.InsecureSkipVerify,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Retries:            src.Budget.Retries,
		PostAllowlist:      []string{pathAcquire, pathRelease, pathQuery},
		Auth:               c.auth,
		Transport:          transport,
	})
	c.http = h
	return c, err
}

func (c *Client) auth(r *http.Request) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.token != "" {
		r.Header.Set("Authorization", "OpsToken "+c.token)
	}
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
func (c *Client) Logout(ctx context.Context) {
	_ = c.http.PostJSON(ctx, pathRelease, struct{}{}, nil)
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

// Resource is the part of an Aria resource SANset keeps.
type Resource struct {
	ID   string
	Name string
}

type listPage struct {
	PageInfo struct {
		TotalCount int `json:"totalCount"`
	} `json:"pageInfo"`
	ResourceList []struct {
		Identifier  string `json:"identifier"`
		ResourceKey struct {
			Name string `json:"name"`
		} `json:"resourceKey"`
	} `json:"resourceList"`
}

// ListResources pages through every resource of the configured kind.
// It returns the resources and the total the server announced, so the caller
// can check expected vs received (no-gap rule 4).
func (c *Client) ListResources(ctx context.Context) ([]Resource, int, error) {
	var out []Resource
	total := -1
	for page := 0; ; page++ {
		q := url.Values{
			"adapterKind":  {"VMWARE"},
			"resourceKind": {c.src.Aria.ResourceKind},
			"page":         {strconv.Itoa(page)},
			"pageSize":     {strconv.Itoa(c.src.Aria.PageSize)},
		}
		var p listPage
		if err := c.http.GetJSON(ctx, pathList+"?"+q.Encode(), &p); err != nil {
			return out, total, err
		}
		total = p.PageInfo.TotalCount
		for _, r := range p.ResourceList {
			out = append(out, Resource{ID: r.Identifier, Name: r.ResourceKey.Name})
		}
		if len(p.ResourceList) == 0 || len(out) >= total {
			return out, total, nil
		}
	}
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
	if err := c.http.PostJSON(ctx, pathQuery, q, &resp); err != nil {
		return nil, nil, err
	}
	return flatten(resp)
}

func flatten(resp statsResponse) ([]Sample, map[string]bool, error) {
	var out []Sample
	seen := make(map[string]bool, len(resp.Values))
	for _, v := range resp.Values {
		seen[v.ResourceID] = true
		for _, s := range append(v.StatList.Stat, v.Stats.Stat...) {
			if len(s.Timestamps) != len(s.Data) {
				return nil, nil, fmt.Errorf("resource %s key %s: %d timestamps but %d values",
					v.ResourceID, s.StatKey.Key, len(s.Timestamps), len(s.Data))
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
			r := result{samples: len(samples), err: err}
			for _, id := range b {
				if !seen[id] {
					r.missing++
				}
			}
			for _, s := range samples {
				if s.Time.After(r.newest) {
					r.newest = s.Time
				}
			}
			results[i] = r
		}(i, b)
	}
	wg.Wait()

	var samples, missing, failed int
	var newest time.Time
	var firstErr error
	for _, r := range results {
		samples += r.samples
		missing += r.missing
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
