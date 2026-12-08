package collector

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

type memSink struct {
	mu sync.Mutex
	s  []metrics.Sample
}

func (m *memSink) Write(_ context.Context, s []metrics.Sample) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.s = append(m.s, s...)
	return nil
}

func TestKuparashitJobAndTopologyEndpoint(t *testing.T) {
	dir := t.TempDir()
	src, _ := os.ReadFile("../sources/kuparashit/testdata/vc-a.json")
	os.WriteFile(filepath.Join(dir, "vc-a.json"), src, 0o644)

	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
	cfg.Collector.RefillMax.Duration = time.Hour
	cfg.Sources = []config.Source{{Name: "mds-a1", Type: config.TypeMDS}} // only configured sources' inventories load
	sink := &memSink{}
	c, err := New(cfg, sink)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()

	if resp, _ := http.Get(srv.URL + "/topology.db"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("before first build: %d", resp.StatusCode)
	}

	invDir := t.TempDir()
	cfg.Collector.TopologyGap.Duration = 5 * time.Minute
	job := c.topologyJob(dir, invDir)
	ctx := context.Background()
	now := time.Now()
	tick := func() time.Time { now = now.Add(6 * time.Minute); return now }
	if err := job(ctx, now); err != nil {
		t.Fatal(err)
	}
	first := len(sink.s)
	if first == 0 {
		t.Fatal("no topology state samples written")
	}
	built := now
	if err := job(ctx, tick()); err != nil || len(sink.s) != first {
		t.Fatalf("unchanged exports rebuilt the topology (%d -> %d samples)", first, len(sink.s))
	}
	// A new switch inventory triggers a rebuild.
	inv := &mds.Inventory{Switch: "mds-a1", Fabric: "A", Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: "20:00:00:25:b5:a0:00:01"}}}
	if err := inv.Save(invDir); err != nil {
		t.Fatal(err)
	}
	// Inside the gap it waits; after the gap it builds.
	if err := job(ctx, built.Add(time.Minute)); err != nil || len(sink.s) != first {
		t.Fatalf("rebuilt inside the gap: %v", err)
	}
	if err := job(ctx, tick()); err != nil || len(sink.s) == first {
		t.Fatalf("switch inventory did not rebuild the topology: %v", err)
	}

	resp, err := http.Get(srv.URL + "/topology.db")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("download: %v %v", resp.StatusCode, err)
	}
	etag := resp.Header.Get("ETag")
	if got := resp.Header.Get("X-Sanset-Schema"); got != strconv.Itoa(topology.SchemaVersion) {
		t.Errorf("X-Sanset-Schema %q", got)
	}
	resp.Body.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/topology.db", nil)
	req.Header.Set("If-None-Match", etag)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("same etag: %d, want 304", resp.StatusCode)
	}

	// A changed export triggers a rebuild.
	os.WriteFile(filepath.Join(dir, "vc-a.json"), append(src, '\n'), 0o644)
	if err := job(ctx, tick()); err != nil || len(sink.s) == first {
		t.Fatalf("changed export not rebuilt: %v", err)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	metrics.RecordPull(metrics.PullResult{Source: "aria", Instance: "a1", Duration: time.Second, Objects: 3, OK: true})
	c, _ := New(&config.Config{}, &memSink{})
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`sanset_pull_duration_seconds{source="aria",instance="a1"} 1`,
		`sanset_pull_objects{source="aria",instance="a1"} 3`,
		`sanset_source_last_success_timestamp{source="aria",instance="a1"}`,
	} {
		if !contains(body, want) {
			t.Errorf("missing %s in\n%s", want, body)
		}
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestMDSOffsetsSpread(t *testing.T) {
	src := config.Source{Type: config.TypeMDS}
	src.Interval.Duration = 5 * time.Minute
	for i, want := range map[int]time.Duration{0: 0, 1: 25 * time.Second, 11: 275 * time.Second} {
		if got := offset(src, i, 12); got != want {
			t.Errorf("switch %d: %v, want %v", i, got, want)
		}
	}
	// Twice the site (24 switches): every switch keeps a slot of its own
	// (12.5 s apart) instead of two per 25 s slot.
	seen := map[time.Duration]int{}
	for i := range 24 {
		o := offset(src, i, 24)
		if j, dup := seen[o]; dup || o >= src.Interval.Duration {
			t.Errorf("switch %d at %v (shared with %d: %v)", i, o, j, dup)
		}
		seen[o] = i
	}
	if got := offset(src, 1, 24); got != 12500*time.Millisecond {
		t.Errorf("24 switches: gap %v, want 12.5s", got)
	}
}

// Removing a switch re-spreads the rest: no two switches share a slot.
func TestMDSOffsetsAfterRemoval(t *testing.T) {
	mk := func(name string) config.Source {
		s := config.Source{Name: name, Type: config.TypeMDS}
		s.Interval.Duration = 5 * time.Minute
		return s
	}
	before := sourceOffsets([]config.Source{mk("a1"), mk("a2"), mk("a3")})
	after := sourceOffsets([]config.Source{mk("a2"), mk("a3"), mk("a4")})
	if before["a2"] != 25*time.Second || after["a2"] != 0 || after["a3"] != 25*time.Second || after["a4"] != 50*time.Second {
		t.Errorf("before %v after %v", before, after)
	}
}

func TestLeaderProxyChoice(t *testing.T) {
	me, _ := os.Hostname()
	cfg := &config.Config{}
	cfg.Collector.Listen = ":8080"
	cfg.Collector.PeerService = "sanset-collector-peers"
	c, _ := New(cfg, &memSink{})
	req := func(proxied bool) *http.Request {
		r := httptest.NewRequest("GET", "/topology.db", nil)
		if proxied {
			r.Header.Set("X-Sanset-Proxied", "1")
		}
		return r
	}
	for _, tc := range []struct {
		name    string
		leading bool
		holder  string
		proxied bool
		want    bool
	}{
		{"standby proxies", false, "sanset-collector-1", false, true},
		{"leader serves", true, "sanset-collector-1", false, false},
		{"no holder known", false, "", false, false},
		{"holder is me", false, me, false, false},
		{"never twice", false, "sanset-collector-1", true, false},
	} {
		h := tc.holder
		c.leading, c.holder = tc.leading, func() string { return h }
		if got := c.leaderProxy(req(tc.proxied)) != nil; got != tc.want {
			t.Errorf("%s: proxy=%v, want %v", tc.name, got, tc.want)
		}
	}
	c.holder = nil
	if c.leaderProxy(req(false)) != nil {
		t.Error("no election: must serve locally")
	}
}

func TestReloadRestartsOnlyChangedSources(t *testing.T) {
	mk := func(name, url string) config.Source {
		s := config.Source{Name: name, Type: config.TypeOCP, URL: url, PasswordEnv: "SANSET_TEST_TOKEN"}
		s.Interval.Duration = time.Hour
		return s
	}
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
	cfg.Collector.Reemit.Duration = time.Hour
	cfg.Sources = []config.Source{mk("ocp-1", "https://a"), mk("ocp-2", "https://b")}
	c, _ := New(cfg, &memSink{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.lead(ctx); close(done) }()
	active := func() string {
		c.srcMu.Lock()
		defer c.srcMu.Unlock()
		return strings.Join(c.active, ",")
	}
	waitFor := func(want string) {
		t.Helper()
		for i := 0; i < 200 && active() != want; i++ {
			time.Sleep(5 * time.Millisecond)
		}
		if got := active(); got != want {
			t.Fatalf("active %q, want %q", got, want)
		}
	}
	waitFor("ocp-1,ocp-2")
	metrics.RecordPull(metrics.PullResult{Source: "openshift", Instance: "ocp-1", OK: true})
	metrics.RecordPull(metrics.PullResult{Source: "openshift", Instance: "ocp-2", OK: true})
	onMetrics := func(inst string) bool {
		var b bytes.Buffer
		metrics.WritePrometheus(&b)
		return strings.Contains(b.String(), `sanset_source_last_success_timestamp{source="openshift",instance="`+inst+`"}`)
	}

	n := *cfg
	n.Sources = []config.Source{mk("ocp-2", "https://b"), mk("ocp-3", "https://c")}
	c.Reload(&n)
	waitFor("ocp-2,ocp-3")
	// A removed source would otherwise fire SansetSourceStale for as long as the pod lives.
	if onMetrics("ocp-1") || !onMetrics("ocp-2") {
		t.Errorf("after removing ocp-1: ocp-1 on /metrics %v (want false), ocp-2 %v (want true)", onMetrics("ocp-1"), onMetrics("ocp-2"))
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("lead did not return after cancel")
	}
	// A replica that stops leading keeps no per-source values of its term.
	if onMetrics("ocp-2") {
		t.Error("ocp-2 still on /metrics after leadership ended")
	}
}

// A collector that takes over with an old topology.db on disk must not push
// it over the snapshot the API replicas already serve: it answers 304 to a
// replica that has one, and waits for the warm-up before its first build.
func TestNewLeaderKeepsTheAPISnapshot(t *testing.T) {
	dir := t.TempDir()
	src, _ := os.ReadFile("../sources/kuparashit/testdata/vc-a.json")
	os.WriteFile(filepath.Join(dir, "vc-a.json"), src, 0o644)
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
	cfg.Collector.RefillMax.Duration = time.Hour
	cfg.Collector.TopologyGap.Duration = 5 * time.Minute
	cfg.Collector.TopologyWarmup.Duration = 6 * time.Minute
	sink := &memSink{}
	c, err := New(cfg, sink)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	// The previous term left a topology.db behind.
	if err := c.topologyJob(dir, t.TempDir())(ctx, now); err != nil || len(sink.s) == 0 {
		t.Fatalf("fresh install did not build at once: %v", err)
	}
	c.mu.Lock()
	c.termBuilt = false // what lead() does on a new term
	c.mu.Unlock()

	srv := httptest.NewServer(c.Handler())
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/topology.db", nil)
	req.Header.Set("If-None-Match", `"some-newer-snapshot"`)
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("replica with a snapshot: %d, want 304", resp.StatusCode)
	}
	resp, _ = http.Get(srv.URL + "/topology.db")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("replica without a snapshot: %d, want 200", resp.StatusCode)
	}

	job := c.topologyJob(dir, t.TempDir()) // new term
	n := len(sink.s)
	if err := job(ctx, now.Add(time.Minute)); err != nil || len(sink.s) != n {
		t.Fatalf("built inside the warm-up: %v", err)
	}
	if err := job(ctx, now.Add(8*time.Minute)); err != nil || len(sink.s) == n {
		t.Fatalf("no build after the warm-up: %v", err)
	}
	req.Header.Set("If-None-Match", `"some-newer-snapshot"`)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("after this term's build: %d, want 200", resp.StatusCode)
	}
}

type nopSink struct{}

func (nopSink) Write(context.Context, []metrics.Sample) error { return nil }

// The 28-day baseline queries get BaselineTimeout, not the job's (shorter or
// longer) deadline; the runway queries keep the job's.
func TestInsightsJobBaselineDeadline(t *testing.T) {
	var mu sync.Mutex
	timeouts := map[string]string{} // "baseline" | "other" -> last timeout sent
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind := "other"
		if strings.Contains(r.FormValue("query"), "[28d]") {
			kind = "baseline"
		}
		mu.Lock()
		timeouts[kind] = r.FormValue("timeout")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
	}))
	defer vm.Close()
	for _, tc := range []struct {
		name     string
		job      time.Duration
		baseline []string
		other    []string
	}{
		{"job deadline longer", 7 * time.Minute, []string{"180s", "179s"}, []string{"420s", "419s"}},
		{"job deadline shorter wins", time.Minute, []string{"60s", "59s"}, []string{"60s", "59s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Collector{sink: nopSink{}, lv: metrics.NewLastValues(time.Hour)}
			ctx, cancel := context.WithTimeout(context.Background(), tc.job)
			defer cancel()
			_ = c.insightsJob(&metrics.VMClient{URL: vm.URL})(ctx, time.Now())
			mu.Lock()
			defer mu.Unlock()
			if !slices.Contains(tc.baseline, timeouts["baseline"]) || !slices.Contains(tc.other, timeouts["other"]) {
				t.Fatalf("timeouts %v, want baseline in %v, other in %v", timeouts, tc.baseline, tc.other)
			}
		})
	}
}

// Baselines rerun hourly while many objects are too young for one, else every 6 h.
func TestBaselineDue(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name         string
		since        time.Duration
		young, total int
		want         bool
	}{
		{"never ran", 0, 0, 0, true}, // zero last: always due
		{"nothing known yet, 1h", time.Hour, 0, 0, true},
		{"mostly young, 1h", time.Hour, 500, 1000, true},
		{"mostly young, 30m", 30 * time.Minute, 500, 1000, false},
		{"settled, 1h", time.Hour, 50, 1000, false},
		{"settled, 6h", 6 * time.Hour, 50, 1000, true},
	}
	for _, tt := range tests {
		last := t0.Add(-tt.since)
		if tt.name == "never ran" {
			last = time.Time{}
		}
		if got := baselineDue(t0, last, tt.young, tt.total); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

// A site without kuparashit (PowerMax and switches only) or a fresh install
// with no source at all still gets a topology; a configured kuparashit API
// source, an export seen before or a saved topology with vCenters make the
// job wait for the exports instead of building an estate without VMware.
func TestTopologyWithoutExports(t *testing.T) {
	ctx := context.Background()
	build := func(srcs []config.Source, path string) (bool, *Collector, string) {
		cfg := &config.Config{}
		cfg.Collector.TopologyPath = path
		cfg.Collector.RefillMax.Duration = time.Hour
		cfg.Sources = srcs
		sink := &memSink{}
		c, err := New(cfg, sink)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := c.topologyJob(dir, t.TempDir())(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		return len(sink.s) > 0, c, dir
	}
	if ok, _, _ := build(nil, filepath.Join(t.TempDir(), "t.db")); !ok {
		t.Error("no source at all: no topology built")
	}
	// Aria only saves no inventory: builds at once.
	if ok, _, _ := build([]config.Source{{Name: "aria", Type: config.TypeAria}}, filepath.Join(t.TempDir(), "t.db")); !ok {
		t.Error("Aria only: no topology built")
	}
	// PowerMax only: waits for Unisphere's first inventory, then builds.
	if ok, c, dir := build([]config.Source{{Name: "unis", Type: config.TypeUnisphere}}, filepath.Join(t.TempDir(), "t.db")); ok {
		t.Error("PowerMax only: built an empty topology before any inventory")
	} else {
		// A source that never answers: an empty topology after inventoryWait, not "No topology yet" forever.
		job := c.topologyJob(dir, t.TempDir())
		job(ctx, time.Now())
		if err := job(ctx, time.Now().Add(inventoryWait+time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(c.cfg.Collector.TopologyPath); err != nil {
			t.Error("PowerMax never answering: no topology after inventoryWait")
		}
	}
	{
		cfg := &config.Config{}
		cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "t.db")
		cfg.Collector.RefillMax.Duration = time.Hour
		cfg.Sources = []config.Source{{Name: "mds-a1", Type: config.TypeMDS}}
		sink := &memSink{}
		c, _ := New(cfg, sink)
		inv := t.TempDir()
		(&mds.Inventory{Switch: "mds-a1", Fabric: "A"}).Save(inv)
		if err := c.topologyJob(t.TempDir(), inv)(ctx, time.Now()); err != nil || len(sink.s) == 0 {
			t.Errorf("switches only, inventory saved: no topology built (%v)", err)
		}
	}
	if ok, _, _ := build([]config.Source{{Name: "kup", Type: config.TypeKuparashit}}, filepath.Join(t.TempDir(), "t.db")); ok {
		t.Error("kuparashit configured: built before its first download")
	}
	// A saved topology with vCenters is not replaced by one without.
	path := filepath.Join(t.TempDir(), "t.db")
	src, _ := os.ReadFile("../sources/kuparashit/testdata/vc-a.json")
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "vc-a.json"), src, 0o644)
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = path
	cfg.Collector.RefillMax.Duration = time.Hour
	c, _ := New(cfg, &memSink{})
	job := c.topologyJob(d, t.TempDir())
	if err := job(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, err := topology.FileVCenters(path); err != nil || n == 0 {
		t.Fatalf("vCenters %d %v", n, err)
	}
	// Same process, folder emptied: waits.
	os.Remove(filepath.Join(d, "vc-a.json"))
	if err := job(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, _ := topology.FileVCenters(path); n == 0 {
		t.Error("emptied folder replaced the topology")
	}
	// New process (restart), folder still empty: waits too.
	if ok, _, _ := build(nil, path); ok {
		t.Error("restart with an emptied folder replaced the topology")
	}
}

func TestSourceJitterFixedAndBounded(t *testing.T) {
	seen := map[time.Duration]bool{}
	for i := 0; i < 20; i++ {
		src := config.Source{Type: config.TypePowerFlex, Name: fmt.Sprintf("pflex-%02d", i+1)}
		src.Interval.Duration = 5 * time.Minute
		got := offset(src, 0, 0)
		if got < offsets[config.TypePowerFlex] || got >= offsets[config.TypePowerFlex]+maxJitter {
			t.Fatalf("%s: offset %v outside [%v, +%v)", src.Name, got, offsets[config.TypePowerFlex], maxJitter)
		}
		if offset(src, 0, 0) != got {
			t.Fatalf("%s: offset changes between calls", src.Name)
		}
		seen[got] = true
	}
	if len(seen) < 15 {
		t.Fatalf("20 gateways share only %d start times", len(seen))
	}
}

// The newest-sample age is exported under a name that does not call the
// normal publishing lag a clock skew.
func TestSampleAgeName(t *testing.T) {
	sampleAge(metrics.PullResult{Source: "aria", Instance: "aria-age-test"}, time.Now().Add(-6*time.Minute))
	var b strings.Builder
	metrics.WritePrometheus(&b)
	if !strings.Contains(b.String(), `sanset_source_newest_sample_age_seconds{source="aria",instance="aria-age-test"} 36`) {
		t.Fatalf("missing age series:\n%s", b.String())
	}
	if strings.Contains(b.String(), "clock_skew") {
		t.Fatal("old clock_skew name still exported")
	}
}

func TestSinkTimeoutGrowsWithSamples(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want time.Duration
	}{
		{0, 30 * time.Second},
		{50_000, 30 * time.Second},
		{250_000, 30 * time.Second},
		{250_001, 45 * time.Second},
		{1_080_017, 90 * time.Second}, // an Aria refill cycle at twice the site
		{10_000_000, 2 * time.Minute},
	} {
		if got := sinkTimeoutFor(tc.n); got != tc.want {
			t.Errorf("%d samples: %v, want %v", tc.n, got, tc.want)
		}
	}
}
