package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/brain"
	"github.com/peleg2312/sanset/internal/config"
)

// countingMCP wraps a fake MCP server and counts what reaches it: requests
// in flight at once and requests per JSON-RPC method.
type countingMCP struct {
	*brain.FakeMCP
	inFlight, maxInFlight atomic.Int64
	mu                    sync.Mutex
	methods               map[string]int
}

func newCountingMCP(name, token string) *countingMCP {
	return &countingMCP{FakeMCP: brain.NewFakeMCP(name, token), methods: map[string]int{}}
}

func (c *countingMCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := c.inFlight.Add(1)
	defer c.inFlight.Add(-1)
	for {
		m := c.maxInFlight.Load()
		if n <= m || c.maxInFlight.CompareAndSwap(m, n) {
			break
		}
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	var m struct {
		Method string `json:"method"`
	}
	json.Unmarshal(body, &m)
	c.mu.Lock()
	c.methods[m.Method]++
	c.mu.Unlock()
	time.Sleep(5 * time.Millisecond) // a live system takes a moment; lets calls overlap
	c.FakeMCP.ServeHTTP(w, r)
}

func (c *countingMCP) method(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.methods[name]
}

// budgeted is what counts against a server's budget: each admitted rpc
// sends exactly one tools/list or tools/call (initialize rides along).
func (c *countingMCP) budgeted() int { return c.method("tools/list") + c.method("tools/call") }

// The brain end to end, with exported APIs only: sansim's repository in a
// fake GitLab -> the collector's Syncer -> /brain.json with the access key
// -> an api replica's Runtime -> calls to the fake MCP servers. Then the
// load rules under 50 parallel calls: never more than the server's share
// of the budget, never more than max_concurrent at once, write tools never
// sent, and a 429 stops the calls.
func TestBrainEndToEnd(t *testing.T) {
	t.Setenv("SANSET_API_REPLICAS", "3")
	fakes := map[string]*countingMCP{}
	urls := map[string]string{}
	for _, s := range simBrainServers {
		f := newCountingMCP(s.Name, s.Token)
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		fakes[s.Name], urls[s.Name] = f, srv.URL+"/mcp"
	}
	g := &brain.FakeGitLab{Project: simBrainProject, Ref: simBrainRef, Token: simGitLabToken}
	g.SetRepo(brain.SampleCommit, brainRepo(urls))
	gs := httptest.NewTLSServer(g)
	t.Cleanup(gs.Close)

	// Collector side.
	cfg := config.Brain{GitLabURL: gs.URL, Project: simBrainProject, Ref: simBrainRef}
	sy := brain.NewSyncer(filepath.Join(t.TempDir(), "brain.json"), cfg)
	sy.HTTP = gs.Client()
	sy.ReadToken = func(string) (string, error) { return simGitLabToken, nil }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := sy.Once(ctx); err != nil {
		t.Fatal(err)
	}
	cs := httptest.NewServer(sy)
	t.Cleanup(cs.Close)

	// A replica without the key gets nothing.
	if resp, err := http.Get(cs.URL + "/brain.json"); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no key: %v %v", resp.StatusCode, err)
	}

	// api side: follows the collector with the same token's access key.
	rt := brain.NewRuntime(cfg, "test")
	go rt.Follow(ctx, cs.URL, func() string { return brain.Key(simGitLabToken, "") })
	deadline := time.Now().Add(10 * time.Second)
	for !rt.Ready() {
		if time.Now().After(deadline) {
			_, e := rt.Fetched()
			t.Fatalf("runtime never got the brain: %s", e)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if b := rt.Bundle(); b.Commit != brain.SampleCommit || b.Layout.Plugin != "paas-brain-san" {
		t.Fatalf("bundle: %s %s", b.Commit, b.Layout.Plugin)
	}
	if got := strings.Join(rt.UsableServers(), ","); got != "docs-search,mds,powermax" {
		t.Fatalf("usable servers: %s", got)
	}

	pm, err := rt.Client("powermax")
	if err != nil {
		t.Fatal(err)
	}
	if pm.PerMinute() != 10 {
		t.Fatalf("powermax share: %d a minute, want 30/3", pm.PerMinute())
	}
	text, isErr, err := pm.Call(ctx, "get_storage_group", map[string]any{"storage_group": "SG_OCP_PROD02"})
	if err != nil || isErr || !strings.Contains(text, `"response_time_ms":6.8`) {
		t.Fatalf("powermax call: %q %v %v", text, isErr, err)
	}

	// Write tools are refused before they leave SANset.
	mds, err := rt.Client("mds")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct {
		c    *brain.MCPClient
		tool string
	}{{pm, "delete_volume"}, {pm, "set_host_flags"}, {mds, "run_command"}} {
		if _, _, err := w.c.Call(ctx, w.tool, map[string]any{"x": "1"}); err == nil {
			t.Errorf("%s %s was not refused", w.c.Name, w.tool)
		}
	}

	// 50 parallel calls on a warm client (tools listed): at most the share
	// of the budget reaches the server, at most 2 at once, the rest refused.
	parallel := func(c *brain.MCPClient, tool string, args map[string]any) (ok, refused int) {
		var wg sync.WaitGroup
		var nOK, nRef atomic.Int64
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, err := c.Call(ctx, tool, args)
				switch {
				case err == nil:
					nOK.Add(1)
				case strings.Contains(err.Error(), "budget") || strings.Contains(err.Error(), "busy"):
					nRef.Add(1)
				default:
					t.Errorf("%s %s: %v", c.Name, tool, err)
				}
			}()
		}
		wg.Wait()
		return int(nOK.Load()), int(nRef.Load())
	}
	ok, refused := parallel(pm, "list_arrays", nil)
	f := fakes["powermax"]
	if f.budgeted() > pm.PerMinute() || ok+refused != 50 || ok > pm.PerMinute() {
		t.Errorf("powermax warm: %d ok, %d refused, %d budgeted requests reached it (share %d)", ok, refused, f.budgeted(), pm.PerMinute())
	}
	if m := f.maxInFlight.Load(); m > int64(config.BrainMaxConcurrent) {
		t.Errorf("powermax: %d requests at once, max_concurrent is %d", m, config.BrainMaxConcurrent)
	}

	// The same on a cold client (mds, nothing listed yet but the refused write).
	ok, refused = parallel(mds, "show_flogi", map[string]any{"switch": "mds-a-01"})
	fm := fakes["mds"]
	if fm.budgeted() > mds.PerMinute() || ok+refused != 50 {
		t.Errorf("mds cold: %d ok, %d refused, %d budgeted requests reached it (share %d)", ok, refused, fm.budgeted(), mds.PerMinute())
	}
	if m := fm.maxInFlight.Load(); m > int64(config.BrainMaxConcurrent) {
		t.Errorf("mds: %d requests at once, max_concurrent is %d", m, config.BrainMaxConcurrent)
	}
	t.Logf("mds cold: %d ok, %d refused, tools/list %d, tools/call %d", ok, refused, fm.method("tools/list"), fm.method("tools/call"))

	// A 429 from the server pauses it: 50 parallel calls while it is busy.
	ds, err := rt.Client("docs-search")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ds.Call(ctx, "search_docs", map[string]any{"query": "txwait"}); err != nil {
		t.Fatal(err)
	}
	fd := fakes["docs-search"]
	fd.Busy.Store(true)
	before := fd.Requests.Load()
	ok, refused = parallel(ds, "search_docs", map[string]any{"query": "powermax fa"})
	reached := fd.Requests.Load() - before
	if ok != 0 || refused != 50 {
		t.Errorf("busy: %d ok, %d refused", ok, refused)
	}
	// Only the calls already in flight when the first 429 came back reach it.
	if reached > int64(config.BrainMaxConcurrent) {
		t.Errorf("busy: %d requests reached a server that answered 429", reached)
	}
	t.Logf("busy: %d of 50 parallel calls reached the server before the pause took hold", reached)
	st := ds.Stats()
	if !st.PausedUntil.After(time.Now().Add(20*time.Second)) || st.RateShare >= 1 {
		t.Errorf("busy: paused until %v, rate share %v", st.PausedUntil, st.RateShare)
	}
	// After the 429 nothing more is sent.
	before = fd.Requests.Load()
	if _, _, err := ds.Call(ctx, "read_chunk", map[string]any{"id": "x"}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("call while paused: %v", err)
	}
	if fd.Requests.Load() != before {
		t.Error("a call reached the server while it was paused")
	}

	for _, w := range [][2]string{{"powermax", "delete_volume"}, {"powermax", "set_host_flags"}, {"mds", "run_command"}} {
		if n := fakes[w[0]].CallCount(w[1]); n != 0 {
			t.Errorf("%s %s reached the server %d times", w[0], w[1], n)
		}
	}
	// The GitLab side: one head, one archive.
	if g.Heads.Load() != 1 || g.Archives.Load() != 1 {
		t.Errorf("GitLab: %d heads, %d archives", g.Heads.Load(), g.Archives.Load())
	}
}
