//go:build rollout

package rollout

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Knobs (environment):
//
//	ROLLOUT_SCALE    sansim scale, full (default) or small
//	ROLLOUT_WARMUP   collector.topology_warmup (default 6m, the chart's default)
//	ROLLOUT_POLL     api.poll (default 30s, the default)
//	ROLLOUT_RPS      steady load through the proxy (default 20)
//	ROLLOUT_DIR      work folder (default a temp dir; logs and result.json stay there)
//	ROLLOUT_OLD_BIN  sanset binary of the "old" release (default: built from this tree)
//	ROLLOUT_NEW_BIN  sanset binary of the "new" release (default: this tree with topology.SchemaVersion+1)
//
// Ports: sansim 19000+, collectors 18080/18081, collector Service 18090,
// apis 18101-18103, user-facing proxy 18100, metrics sink 18428.

const (
	svcAddr   = "127.0.0.1:18090" // the <release>-collector Service
	frontAddr = "127.0.0.1:18100" // the api Service / virtual IP
	sinkAddr  = "127.0.0.1:18428" // vmagent stand-in: accepts and drops writes
	leaseWait = 15 * time.Second  // standby takes the Lease within 15 s
	preStop   = 5 * time.Second   // api preStop sleep
	probeEach = 5 * time.Second   // api readinessProbe periodSeconds
)

var collectorAddrs = [2]string{"127.0.0.1:18080", "127.0.0.1:18081"}
var apiAddrs = [3]string{"127.0.0.1:18101", "127.0.0.1:18102", "127.0.0.1:18103"}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envDur(t *testing.T, k, def string) time.Duration {
	d, err := time.ParseDuration(env(k, def))
	if err != nil {
		t.Fatalf("%s: %v", k, err)
	}
	return d
}

// ---- processes ----

type proc struct {
	name string
	cmd  *exec.Cmd
	done chan struct{}
	log  string
}

func startProc(t *testing.T, dir, name, bin string, args ...string) *proc {
	t.Helper()
	lp := filepath.Join(dir, "logs", name+".log")
	os.MkdirAll(filepath.Dir(lp), 0o755)
	f, err := os.OpenFile(lp, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.Env = append(os.Environ(), "SIM_PW=x")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &proc{name: name, cmd: cmd, done: make(chan struct{}), log: lp}
	go func() { cmd.Wait(); f.Close(); close(p.done) }()
	return p
}

// stop sends SIGTERM like the kubelet and kills after the grace period.
func (p *proc) stop() {
	if p == nil {
		return
	}
	p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		p.cmd.Process.Kill()
		<-p.done
	}
}

func (p *proc) logCount(re *regexp.Regexp) int {
	b, _ := os.ReadFile(p.log)
	return len(re.FindAll(b, -1))
}

// ---- the harness ----

type apiSlot struct {
	i        int
	p        *proc
	release  string // old | new
	ready    atomic.Bool
	gone     atomic.Bool // terminating: out of the Service at once
	fails    int         // readiness failures in a row
	snapDir  string
	started  time.Time
	readyAt  time.Time
	firstSHA string
}

type failure struct {
	At     string `json:"at"`
	Phase  string `json:"phase"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
}

type download struct {
	Phase  string `json:"phase"`
	Status int    `json:"status"`
	Bytes  int64  `json:"bytes"`
	Schema string `json:"api_schema,omitempty"` // X-Sanset-Schema the api sent ("" = it sent none)
}

type apiWait struct {
	Phase   string  `json:"phase"`
	API     int     `json:"api"`
	Release string  `json:"release"`
	WaitS   float64 `json:"wait_for_snapshot_s"`
}

type oldKept struct {
	Phase      string `json:"phase"`
	API        int    `json:"api"`
	Release    string `json:"release"`
	SameSHA    bool   `json:"kept_its_snapshot"`
	Rejections int    `json:"rejected_downloads"`
	ServedOK   bool   `json:"ready_until_stopped"`
}

type result struct {
	Scale        string      `json:"scale"`
	Warmup       string      `json:"topology_warmup"`
	Poll         string      `json:"api_poll"`
	RPS          int         `json:"rps"`
	Requests     int64       `json:"requests"`
	Failed       int64       `json:"failed"`
	MaxLatencyMs int64       `json:"max_latency_ms"`
	Failures     []failure   `json:"failures,omitempty"`
	Waits        []apiWait   `json:"api_waits"`
	OldKept      []oldKept   `json:"old_apis"`
	Downloads    []download  `json:"downloads"`
	Phases       [][2]string `json:"phases"`
	TookS        float64     `json:"took_s"`
}

type harness struct {
	t       *testing.T
	dir     string
	simCfg  string // sources: section of sansim's config
	warmup  time.Duration
	poll    time.Duration
	bins    map[string]string // old | new -> binary
	leader  atomic.Pointer[string]
	colls   [2]*proc
	collRel [2]string
	apis    [3]*apiSlot
	gen     int

	phase atomic.Pointer[string]
	mu    sync.Mutex
	res   result
	rr    atomic.Uint64
	reqs  atomic.Int64
	fails atomic.Int64
	maxMs atomic.Int64
}

func (h *harness) setPhase(p string) {
	h.phase.Store(&p)
	h.mu.Lock()
	h.res.Phases = append(h.res.Phases, [2]string{time.Now().Format("15:04:05"), p})
	h.mu.Unlock()
	h.t.Logf("%s  phase: %s", time.Now().Format("15:04:05"), p)
}

func (h *harness) curPhase() string {
	if p := h.phase.Load(); p != nil {
		return *p
	}
	return ""
}

func TestRollout(t *testing.T) {
	t0 := time.Now()
	h := &harness{t: t, warmup: envDur(t, "ROLLOUT_WARMUP", "6m"), poll: envDur(t, "ROLLOUT_POLL", "30s"), bins: map[string]string{}}
	h.dir = os.Getenv("ROLLOUT_DIR")
	if h.dir == "" {
		h.dir = t.TempDir()
	}
	os.MkdirAll(h.dir, 0o755)
	scale := env("ROLLOUT_SCALE", "full")
	rps, _ := strconv.Atoi(env("ROLLOUT_RPS", "20"))
	h.res = result{Scale: scale, Warmup: h.warmup.String(), Poll: h.poll.String(), RPS: rps}
	h.buildBinaries()
	t.Logf("work dir %s", h.dir)

	// Fixed infrastructure: metrics sink, collector Service, user-facing proxy.
	go http.ListenAndServe(sinkAddr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	go http.ListenAndServe(svcAddr, http.HandlerFunc(h.collectorService))
	go http.ListenAndServe(frontAddr, http.HandlerFunc(h.front))

	// sansim
	simDir := filepath.Join(h.dir, "sim")
	sim := startProc(t, h.dir, "sansim", h.bins["sim"], "-dir", simDir, "-scale", scale, "-vm", "http://"+sinkAddr, "-harvest-push", "0")
	defer sim.stop()
	waitFor(t, 10*time.Minute, "sansim config", func() bool {
		_, err := os.Stat(filepath.Join(simDir, "config.yaml"))
		return err == nil
	})
	time.Sleep(time.Second)
	b, _ := os.ReadFile(filepath.Join(simDir, "config.yaml"))
	i := bytes.Index(b, []byte("\nsources:"))
	if i < 0 {
		t.Fatal("sansim config has no sources")
	}
	h.simCfg = string(b[i+1:])
	defer func() {
		for _, c := range h.colls {
			c.stop()
		}
		for _, a := range h.apis {
			if a != nil {
				a.p.stop()
			}
		}
	}()

	// ---- the old release running ----
	h.setPhase("install old")
	h.startCollector(0, "old")
	waitFor(t, 10*time.Minute, "first topology build", func() bool {
		_, err := os.Stat(filepath.Join(h.dir, "c0", "topology.db.sha256"))
		return err == nil
	})
	// collector-1 led in an earlier term: its volume holds a topology.db of
	// the old schema (the worst case: it waits collector.topology_warmup).
	os.MkdirAll(filepath.Join(h.dir, "c1"), 0o755)
	for _, f := range []string{"topology.db", "topology.db.sha256"} {
		copyFile(t, filepath.Join(h.dir, "c0", f), filepath.Join(h.dir, "c1", f))
	}
	for i := range h.apis {
		h.startAPI(i, "old")
	}
	for i := range h.apis {
		h.waitReady(i, 10*time.Minute)
		h.apis[i].ready.Store(true)
	}
	go h.probeLoop()
	targets := h.targets()
	stopLoad := h.load(rps, targets)
	time.Sleep(30 * time.Second)

	// ---- upgrade: StatefulSet from the highest ordinal, then the api Deployment ----
	h.rollCollectors("upgrade", "new", 1, 0)
	h.rollAPIs("upgrade", "new")
	h.setPhase("steady new")
	time.Sleep(30 * time.Second)

	// ---- rollback ----
	h.rollCollectors("rollback", "old", 1, 0)
	h.rollAPIs("rollback", "old")
	h.setPhase("steady old")
	time.Sleep(30 * time.Second)
	stopLoad()

	h.res.Requests, h.res.Failed, h.res.MaxLatencyMs = h.reqs.Load(), h.fails.Load(), h.maxMs.Load()
	h.res.TookS = time.Since(t0).Seconds()
	out, _ := json.MarshalIndent(h.res, "", "  ")
	os.WriteFile(filepath.Join(h.dir, "result.json"), out, 0o644)
	t.Logf("result (%s):\n%s", filepath.Join(h.dir, "result.json"), h.summary())
	if h.res.Failed > 0 {
		t.Errorf("%d of %d requests failed", h.res.Failed, h.res.Requests)
	}
	for _, k := range h.res.OldKept {
		if !k.SameSHA || !k.ServedOK {
			t.Errorf("api %d (%s) during %s did not keep serving its snapshot: %+v", k.API, k.Release, k.Phase, k)
		}
	}
}

func (h *harness) summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "scale %s, warmup %s, api poll %s, %d rps\n", h.res.Scale, h.res.Warmup, h.res.Poll, h.res.RPS)
	fmt.Fprintf(&b, "requests %d, failed %d, slowest %d ms\n", h.res.Requests, h.res.Failed, h.res.MaxLatencyMs)
	for _, w := range h.res.Waits {
		fmt.Fprintf(&b, "  %-8s api %d (%s): ready after %.1f s\n", w.Phase, w.API, w.Release, w.WaitS)
	}
	for _, k := range h.res.OldKept {
		fmt.Fprintf(&b, "  %-8s api %d (%s) until replaced: kept snapshot %v, ready %v, rejected downloads %d\n", k.Phase, k.API, k.Release, k.SameSHA, k.ServedOK, k.Rejections)
	}
	type key struct {
		phase  string
		status int
		schema string
	}
	agg := map[key][2]int64{}
	for _, d := range h.res.Downloads {
		k := key{d.Phase, d.Status, d.Schema}
		v := agg[k]
		agg[k] = [2]int64{v[0] + 1, v[1] + d.Bytes}
	}
	keys := make([]key, 0, len(agg))
	for k := range agg {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j]) })
	for _, k := range keys {
		fmt.Fprintf(&b, "  /topology.db %-28s HTTP %d schema %-3q x%d, %d MB\n", k.phase, k.status, k.schema, agg[k][0], agg[k][1]>>20)
	}
	for _, f := range h.res.Failures {
		fmt.Fprintf(&b, "  FAILED %s %s %s %s\n", f.At, f.Phase, f.Kind, f.Status)
	}
	return b.String()
}

// buildBinaries builds sansim, the old sanset (this tree) and the new one
// (this tree with topology.SchemaVersion+1 through go build -overlay, so
// the bump is never written to the tree).
func (h *harness) buildBinaries() {
	t := h.t
	root := moduleRoot(t)
	bin := filepath.Join(h.dir, "bin")
	os.MkdirAll(bin, 0o755)
	gobuild := func(out string, extra ...string) {
		args := append([]string{"build", "-o", out}, extra...)
		cmd := exec.Command("go", args...)
		cmd.Dir = root
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, b)
		}
	}
	h.bins["sim"] = filepath.Join(bin, "sansim")
	gobuild(h.bins["sim"], "./cmd/sansim")
	if h.bins["old"] = os.Getenv("ROLLOUT_OLD_BIN"); h.bins["old"] == "" {
		h.bins["old"] = filepath.Join(bin, "sanset-old")
		gobuild(h.bins["old"], "-ldflags", "-X main.version=old", "./cmd/sanset")
	}
	if h.bins["new"] = os.Getenv("ROLLOUT_NEW_BIN"); h.bins["new"] == "" {
		src := filepath.Join(root, "internal", "topology", "build.go")
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		re := regexp.MustCompile(`const SchemaVersion = (\d+)`)
		m := re.FindSubmatch(b)
		if m == nil {
			t.Fatal("SchemaVersion not found in build.go")
		}
		n, _ := strconv.Atoi(string(m[1]))
		bumped := filepath.Join(bin, "build_bumped.go")
		os.WriteFile(bumped, re.ReplaceAll(b, []byte(fmt.Sprintf("const SchemaVersion = %d", n+1))), 0o644)
		ov, _ := json.Marshal(map[string]any{"Replace": map[string]string{src: bumped}})
		ovf := filepath.Join(bin, "overlay.json")
		os.WriteFile(ovf, ov, 0o644)
		h.bins["new"] = filepath.Join(bin, "sanset-new")
		gobuild(h.bins["new"], "-overlay", ovf, "-ldflags", "-X main.version=new", "./cmd/sanset")
		t.Logf("schema: old %d, new %d", n, n+1)
	}
}

func moduleRoot(t *testing.T) string {
	_, f, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(f), "..", ".."))
}

func copyFile(t *testing.T, src, dst string) {
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, max time.Duration, what string, ok func() bool) time.Duration {
	t.Helper()
	t0 := time.Now()
	for !ok() {
		if time.Since(t0) > max {
			t.Fatalf("timed out after %s waiting for %s", max, what)
		}
		time.Sleep(250 * time.Millisecond)
	}
	return time.Since(t0)
}

// ---- collectors ----

func (h *harness) startCollector(i int, rel string) {
	d := filepath.Join(h.dir, fmt.Sprintf("c%d", i))
	os.MkdirAll(d, 0o755)
	cfg := fmt.Sprintf(`collector:
  listen: %q
  vmagent_url: "http://%s/api/v1/import/prometheus"
  kuparashit_dir: %s/sim/kuparashit
  topology_path: %s/topology.db
  inventory_dir: %s/inventory
  election: false
  topology_warmup: %s
%s`, collectorAddrs[i], sinkAddr, h.dir, d, d, h.warmup, h.simCfg)
	cp := filepath.Join(d, "config-"+rel+".yaml")
	os.WriteFile(cp, []byte(cfg), 0o644)
	h.gen++
	h.colls[i] = startProc(h.t, h.dir, fmt.Sprintf("collector-%d-%s-%d", i, rel, h.gen), h.bins[rel], "collector", "-config", cp)
	h.collRel[i] = rel
	waitFor(h.t, time.Minute, "collector healthz", func() bool { return get("http://"+collectorAddrs[i]+"/healthz") == 200 })
	a := collectorAddrs[i]
	h.leader.Store(&a) // election off: a started collector leads (it took the Lease)
}

// rollCollectors replaces the StatefulSet pods from the highest ordinal down.
// Election is off in the sandbox, so a standby is modelled as "not polling":
// its process is not started; the one taking the Lease starts leading after
// leaseWait, the time the real Lease takes to move.
func (h *harness) rollCollectors(phase, rel string, order ...int) {
	for _, i := range order {
		h.setPhase(fmt.Sprintf("%s: collector-%d -> %s", phase, i, rel))
		other := 1 - i
		if h.colls[i] == nil { // standby: only its binary changes
			h.collRel[i] = rel
			continue
		}
		h.leader.Store(nil) // the standby proxies to a holder that is gone: 502
		h.colls[i].stop()
		h.colls[i] = nil
		h.collRel[i] = rel
		time.Sleep(leaseWait)
		h.startCollector(other, h.collRel[other])
		h.t.Logf("collector-%d (%s) took the lease", other, h.collRel[other])
	}
}

// collectorService is the collector Service: it forwards to the leader (the
// standby would proxy there too) and records every /topology.db answer.
func (h *harness) collectorService(w http.ResponseWriter, r *http.Request) {
	l := h.leader.Load()
	if l == nil {
		http.Error(w, "leader gone", http.StatusBadGateway)
		h.record(download{Phase: h.curPhase(), Status: 502, Schema: r.Header.Get("X-Sanset-Schema")})
		return
	}
	cw := &countWriter{ResponseWriter: w}
	rp := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) { pr.SetURL(&url.URL{Scheme: "http", Host: *l}) }}
	rp.ServeHTTP(cw, r)
	if r.URL.Path == "/topology.db" {
		h.record(download{Phase: h.curPhase(), Status: cw.status, Bytes: cw.n, Schema: r.Header.Get("X-Sanset-Schema")})
	}
}

func (h *harness) record(d download) {
	h.mu.Lock()
	h.res.Downloads = append(h.res.Downloads, d)
	h.mu.Unlock()
}

type countWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *countWriter) WriteHeader(s int) { c.status = s; c.ResponseWriter.WriteHeader(s) }
func (c *countWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = 200
	}
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

// ---- apis ----

func (h *harness) startAPI(i int, rel string) {
	h.gen++
	d := filepath.Join(h.dir, fmt.Sprintf("api%d-%d", i+1, h.gen)) // a new pod gets a new emptyDir
	os.MkdirAll(d, 0o755)
	cfg := fmt.Sprintf(`api:
  listen: %q
  collector_url: "http://%s"
  snapshot_dir: %s
  poll: %s
  settings: {file: %s/settings.yaml, editors: nobody}
%s`, apiAddrs[i], svcAddr, d, h.poll, h.dir, h.simCfg)
	cp := filepath.Join(d, "config.yaml")
	os.WriteFile(cp, []byte(cfg), 0o644)
	s := &apiSlot{i: i, release: rel, snapDir: d, started: time.Now()}
	s.p = startProc(h.t, h.dir, fmt.Sprintf("api-%d-%s-%d", i+1, rel, h.gen), h.bins[rel], "api", "-config", cp)
	h.apis[i] = s
}

// waitReady waits until the api has a snapshot (its /healthz answers 200),
// checking every second, and returns how long it took from process start.
func (h *harness) waitReady(i int, max time.Duration) time.Duration {
	s := h.apis[i]
	waitFor(h.t, max, fmt.Sprintf("api %d ready", i+1), func() bool { return get("http://"+apiAddrs[i]+"/healthz") == 200 })
	s.readyAt = time.Now()
	s.firstSHA = snapSHA(apiAddrs[i])
	return s.readyAt.Sub(s.started)
}

// probeLoop is the readiness probe: every 5 s, unready after 2 failures.
func (h *harness) probeLoop() {
	for range time.Tick(probeEach) {
		for _, s := range h.apis {
			if s == nil || s.gone.Load() {
				continue
			}
			if get("http://"+apiAddrs[s.i]+"/healthz") == 200 {
				s.fails = 0
				s.ready.Store(true)
			} else if s.fails++; s.fails >= 2 {
				s.ready.Store(false)
			}
		}
	}
}

var schemaReject = regexp.MustCompile(`this build reads|schema mismatch|HTTP 409`)

// rollAPIs is the Deployment's rolling update: maxSurge 0, maxUnavailable 1.
func (h *harness) rollAPIs(phase, rel string) {
	for i := range h.apis {
		h.setPhase(fmt.Sprintf("%s: api %d -> %s", phase, i+1, rel))
		// The other apis still run the previous release: they must keep their snapshot.
		old := h.apis[i]
		old.gone.Store(true) // endpoint removed at deletion, with preStop running
		time.Sleep(preStop)
		k := oldKept{Phase: phase, API: i + 1, Release: old.release, ServedOK: old.ready.Load()}
		k.SameSHA = snapSHA(apiAddrs[i]) == old.firstSHA
		old.p.stop()
		k.Rejections = old.p.logCount(schemaReject)
		h.mu.Lock()
		h.res.OldKept = append(h.res.OldKept, k)
		h.mu.Unlock()
		h.startAPI(i, rel)
		wait := h.waitReady(i, h.warmup+10*time.Minute)
		// The readiness probe adds up to one period before traffic arrives.
		waitFor(h.t, 2*probeEach+time.Second, "readiness probe", h.apis[i].ready.Load)
		h.mu.Lock()
		h.res.Waits = append(h.res.Waits, apiWait{Phase: phase, API: i + 1, Release: rel, WaitS: wait.Seconds()})
		h.mu.Unlock()
		h.t.Logf("api %d (%s) ready after %s", i+1, rel, wait.Round(100*time.Millisecond))
	}
}

// front is the api Service: round robin over ready, non-terminating apis.
func (h *harness) front(w http.ResponseWriter, r *http.Request) {
	var ready []*apiSlot
	for _, s := range h.apis {
		if s != nil && s.ready.Load() && !s.gone.Load() {
			ready = append(ready, s)
		}
	}
	if len(ready) == 0 {
		http.Error(w, "no ready api", http.StatusServiceUnavailable)
		return
	}
	s := ready[h.rr.Add(1)%uint64(len(ready))]
	rp := &httputil.ReverseProxy{
		Rewrite:   func(pr *httputil.ProxyRequest) { pr.SetURL(&url.URL{Scheme: "http", Host: apiAddrs[s.i]}) },
		Transport: frontTransport,
	}
	rp.ServeHTTP(w, r)
}

var frontTransport = &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 64, IdleConnTimeout: 30 * time.Second,
	DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext}

// ---- load ----

func (h *harness) targets() []string {
	var vms struct {
		Rows []struct{ VC, Name string }
	}
	if err := getJSON("http://"+frontAddr+"/api/vms?limit=60", &vms); err != nil || len(vms.Rows) == 0 {
		h.t.Fatalf("vm list: %v", err)
	}
	var out []string
	for i, v := range vms.Rows {
		out = append(out,
			"/api/search?q="+url.QueryEscape(v.Name[:min(len(v.Name), 6)]),
			"/api/vms/"+url.PathEscape(v.VC)+"/"+url.PathEscape(v.Name),
			fmt.Sprintf("/api/luns?limit=50&offset=%d", i*50))
	}
	return out
}

func kind(path string) string {
	switch {
	case strings.HasPrefix(path, "/api/search"):
		return "search"
	case strings.HasPrefix(path, "/api/luns"):
		return "lun list"
	}
	return "vm page"
}

func (h *harness) load(rps int, targets []string) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 64}}
	go func() {
		tick := time.NewTicker(time.Second / time.Duration(rps))
		defer tick.Stop()
		n := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			path := targets[n%len(targets)]
			n++
			wg.Add(1)
			go func() {
				defer wg.Done()
				t0 := time.Now()
				resp, err := client.Get("http://" + frontAddr + path)
				status := ""
				if err != nil {
					status = err.Error()
				} else {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					if resp.StatusCode/100 != 2 {
						status = resp.Status
					}
				}
				h.reqs.Add(1)
				if ms := time.Since(t0).Milliseconds(); ms > h.maxMs.Load() {
					h.maxMs.Store(ms)
				}
				if status != "" {
					h.fails.Add(1)
					h.mu.Lock()
					h.res.Failures = append(h.res.Failures, failure{At: t0.Format("15:04:05.000"), Phase: h.curPhase(), Kind: kind(path), Status: status})
					h.mu.Unlock()
				}
			}()
		}
	}()
	return func() { cancel(); wg.Wait() }
}

// ---- small HTTP helpers ----

var probeClient = &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}

func get(u string) int {
	resp, err := probeClient.Get(u)
	if err != nil {
		return 0
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func getJSON(u string, v any) error {
	resp, err := (&http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{Proxy: nil}}).Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(bufio.NewReader(resp.Body))
		return fmt.Errorf("%s: %s", resp.Status, b)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// snapSHA is the checksum of the snapshot an api serves (from /api/summary).
func snapSHA(addr string) string {
	var s struct{ Snapshot struct{ SHA256 string } }
	if err := getJSON("http://"+addr+"/api/summary", &s); err != nil {
		return "error: " + err.Error()
	}
	return s.Snapshot.SHA256
}
