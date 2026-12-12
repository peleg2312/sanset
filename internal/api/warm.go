package api

// Warm keeps every page's first answer loaded, so the first person to open
// any page after a topology swap or a quiet spell gets it from memory instead
// of waiting on SQLite or VictoriaMetrics. It asks the same URLs the UI asks
// on a page's first view (web/src/pages, default filters, first page),
// through the unguarded mux (same code, same cache keys).
//
// Each pass refreshes: an answer older than its fresh time is served stale
// and reloaded in the background (cache[T]), and the pass waits for those
// reloads (refreshes.wait) before it counts a path as done. So every pass,
// 5 minutes apart, leaves answers at most one pass old, and the reloads it
// starts are bounded by WarmParallel instead of all firing at once.
//
// The paths run in phases: answers built from other cached answers (estate,
// health scores, problems, apps, report) come after the ones they read, so
// they are rebuilt from this pass's numbers rather than the last pass's.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/logx"
)

// warmPhases are the URLs each page asks first, exactly as the UI writes
// them (qs() in web/src/data/client.ts drops empty values and keeps offset=0).
var warmPhases = [][]string{
	{ // answers that read SQLite or VictoriaMetrics directly
		// Every page (Layout) and Home.
		"/api/summary",
		"/api/sources",
		"/api/freshness",
		"/api/insights",
		"/api/changes?since=24h&limit=6",
		// Hosts and VMs.
		"/api/vms?sort=-lat&offset=0&limit=100",
		"/api/vms?sort=-iops&limit=50", // the busiest VMs (Ask, MCP)
		"/api/vms?sort=-mbps&limit=50", // the VMs moving the most data
		"/api/clusters",
		"/api/hosts?sort=name&offset=0&limit=100",
		"/api/estate/slow",
		// LUNs, capacity and reclaim.
		"/api/luns?sort=-lat&offset=0&limit=100",
		"/api/groups",
		"/api/capacity?window=90d",
		"/api/capacity/summary",
		"/api/capacity/surges", // Capacity: surges (pool growth, 10-minute cache)
		// Capacity overview (PR 188): the overview card, the match count and the first page of the list.
		"/api/capacity/overview?window=90d&warn=90",
		"/api/capacity/find?limit=1",
		"/api/capacity/find?offset=0&limit=100",
		"/api/reclaim?offset=0&limit=15",
		"/api/reclaim/idle?sort=-size&offset=0&limit=10",
		"/api/reclaim/netapp?dir=grow&offset=0&limit=10",
		// Fabric and flows.
		"/api/fabric",
		"/api/fabric/health",
		"/api/flows?range=6h&offset=0&limit=25",
		"/api/fabric/congestion",
		"/api/fabric/port-normals?offset=0&limit=100", // ports off their hour-of-week normal: 13 reads, normals hourly (portnormals.go)
		"/api/fabric/optics",
		"/api/fabric/optics/forecast", // optics trend: 6 range reads, hourly (opticsforecast.go)
		"/api/fabric/slowdrain",       // slow-drain offenders: 1.6 s first answer at full scale
		"/api/decay?limit=50",         // slowly getting worse: ~19 weekly reads, ~20 s at full scale, hourly (decay.go)
		"/api/interop?limit=50",       // interop host list: one per snapshot (interop.go)
		"/api/fabric/switch-health",
		// the two-failure sweep: one per snapshot (impact_pairs.go)
		"/api/impact/pairs?limit=50",
		"/api/fabric/zones?limit=0", // Zones and End devices: one index per snapshot (zones.go)
		"/api/neighbours",
		"/api/replication?offset=0&limit=100",
		// OpenShift, heatmap, checks, history.
		"/api/ocp",
		"/api/ocp/pvs?sort=-lat&offset=0&limit=100",
		"/api/ocp/pvcfull",                              // OpenShift: nearly full inside
		"/api/heatmap?range=24h&sort=baseline&limit=15", // one answer per range serves every platform and array filter
		"/api/heatmap?range=7d&sort=baseline&limit=15",
		"/api/heatmap?range=30d&sort=baseline&limit=15",
		// recurring patterns (reads the 7-day answer, hourly) and performance headroom (5 daily-p95 reads)
		"/api/heatmap/patterns",
		"/api/capacity/headroom?limit=50",
		"/api/checks",
		"/api/changes?since=7d&offset=0&limit=50",
		// Measured by the speed check over every route (speed_test.go): first answers of 1-4 s at full scale.
		"/api/rollouts",        // every page's rollout banner (RolloutAlert): versions, changes and fault events
		"/api/fingerprints",    // Workload changes: the collector's report (one fetch serves every filter and page)
		"/api/nvme/subsystems", // NVMe: ~200 ms each at full scale, one per snapshot
		"/api/nvme/hosts?limit=50",
		"/api/powermax/slo/compliance?days=30",                 // Arrays: service level compliance, 1.2 s first answer, hourly
		"/api/facets?vc=&array=&cluster=",                      // VM and LUN lists: filter options, ~0.9 s first answer per snapshot
		"/api/fabric/map",                                      // Fabric: the map, ~0.5-1 s first answer
		"/api/fabric/top?by=load&kind=all&window=24h&limit=50", // Top ports: ~0.5 s first answer
		// QoS: the limits in place, and the tier plan (30 days of daily numbers for
		// every VM, ~10 s first load, kept until the next day). The settings people
		// used lately (their time zone, their tiers) are warmed after the phases.
		"/api/qos?limit=2000",
		"/api/qos/plan/points?days=30&headroom=1.5&tiers=4",
	},
	{"/api/estate"}, // reads the slow VMs, congestion, optics, replication
	{ // read the estate and the phase-one answers
		"/api/problems", // the health scores
		"/api/health/scores?offset=0&limit=50",
		"/api/report",
		"/api/brief",              // the morning brief: estate, capacity, freshness, findings
		"/api/outliers",           // Home: odd one out (the VM latency map, path attributes)
		"/api/estate/slow/shared", // the slow list: what the slow VMs share
		"/api/rootcause/walk",     // the slow list: likely causes (graph walk)
		"/api/arrays",             // Arrays (PR 204): reads the health scores and the slow groups
		"/api/counts",             // headline counts: reads the answers above (counts.go)
	},
}

// warmPaths is every warm URL in order.
var warmPaths = func() []string {
	var all []string
	for _, ph := range warmPhases {
		all = append(all, ph...)
	}
	return all
}()

// warmParallel is how many warm URLs load at once when Server.WarmParallel
// is 0: enough that a full pass ends well inside 5 minutes, few enough that
// VictoriaMetrics sees no more than a handful of extra queries at a time.
const warmParallel = 3

// warmPathWait bounds how long one path (and the reloads it started) may
// hold its worker.
const warmPathWait = 2 * time.Minute

// Warm timing: after every topology swap, and every 5 minutes at 90 s past
// the boundary (after Aria at +30 s and Unisphere at +60 s have landed).
const (
	warmEvery  = 5 * time.Minute
	warmOffset = 90 * time.Second
	warmPoll   = 10 * time.Second // how often a swap is looked for
	// readyWarmMax: /readyz stops waiting for the first warm pass this long
	// after the snapshot came in (a slow or absent metrics store must not
	// keep the pod out of service).
	readyWarmMax = 2 * time.Minute
)

// Warm runs until ctx ends. Call after Handler.
func (s *Server) Warm(ctx context.Context) {
	var lastSHA string
	next := nextWarm(time.Now())
	t := time.NewTicker(warmPoll)
	defer t.Stop()
	soon := s.warmCh()
	for {
		sha, _ := s.Snaps.Info()
		if now := time.Now(); sha != "" && (sha != lastSHA || !now.Before(next)) {
			lastSHA, next = sha, nextWarm(now)
			s.warmOnce(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-soon:
			lastSHA = "" // settings changed and the answers were dropped: a pass now
		}
	}
}

// warmCh is the channel warmSoon signals (made on first use).
func (s *Server) warmCh() chan struct{} {
	s.warmMu.Lock()
	defer s.warmMu.Unlock()
	if s.warmReq == nil {
		s.warmReq = make(chan struct{}, 1)
	}
	return s.warmReq
}

// warmSoon asks Warm for a pass now (after the caches were dropped). It
// never blocks; requests while one is pending fold into it.
func (s *Server) warmSoon() {
	select {
	case s.warmCh() <- struct{}{}:
	default:
	}
}

func nextWarm(now time.Time) time.Time {
	n := now.Truncate(warmEvery).Add(warmOffset)
	for !n.After(now) {
		n = n.Add(warmEvery)
	}
	return n
}

// warmOnce asks every warm path once, phase by phase, WarmParallel at a
// time, and waits for the background reloads each one starts.
func (s *Server) warmOnce(ctx context.Context) {
	h := s.inner
	if h == nil {
		return
	}
	n := s.WarmParallel
	if n <= 0 {
		n = warmParallel
	}
	t0 := time.Now()
	var (
		mu      sync.Mutex
		slowest string
		slowDur time.Duration
	)
	for _, phase := range warmPhases {
		work := make(chan string)
		var wg sync.WaitGroup
		for range min(n, len(phase)) {
			wg.Add(1)
			go func() {
				defer logx.Recover("warm:191")
				defer wg.Done()
				for p := range work {
					d := s.warmPath(ctx, h, p)
					mu.Lock()
					if d > slowDur {
						slowest, slowDur = p, d
					}
					mu.Unlock()
				}
			}()
		}
	feed:
		for _, p := range phase {
			select {
			case work <- p:
			case <-ctx.Done():
				break feed
			}
		}
		close(work)
		wg.Wait()
		if ctx.Err() != nil {
			return
		}
	}
	for _, p := range s.qosRecent.list() { // the QoS plan settings asked for lately
		if ctx.Err() != nil {
			return
		}
		s.warmPath(ctx, h, p)
	}
	s.warmIndexes(ctx)
	s.warmTopVMs(ctx, h)
	s.warmed.Store(true)
	slog.Info("warm pass", "paths", len(warmPaths), "parallel", n, "took", time.Since(t0).Round(time.Millisecond).String(),
		"slowest", slowest, "slowest_took", slowDur.Round(time.Millisecond).String())
}

// warmPath asks p and waits for the reloads it started; it returns how long that took.
func (s *Server) warmPath(ctx context.Context, h http.Handler, p string) time.Duration {
	t0 := time.Now()
	mark := refreshes.mark()
	r := httptest.NewRequestWithContext(context.WithValue(ctx, warmKey{}, true), http.MethodGet, p, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code >= 500 && w.Code != http.StatusServiceUnavailable {
		slog.Debug("warm", "path", p, "code", w.Code)
	}
	wctx, cancel := context.WithTimeout(ctx, warmPathWait)
	defer cancel()
	if err := refreshes.wait(wctx, mark); err != nil && ctx.Err() == nil {
		slog.Warn("warm: reload still running", "path", p, "after", warmPathWait)
	}
	return time.Since(t0)
}

// warmIndexes builds the per-snapshot indexes that no warm URL builds: the
// element index (incident memory's "seen before" on every VM page: ~0.6 s on
// the first VM page after a swap) and every VM's host peer groups (the VM
// diagnosis' host check).
func (s *Server) warmIndexes(ctx context.Context) {
	if s.Snaps == nil || ctx.Err() != nil {
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return
	}
	defer ref.Release()
	if _, err := s.elemIndex(ref.Snap); err != nil {
		slog.Debug("warm: element index", "err", err)
	}
	if err := ref.Snap.WarmImpact(ctx); err != nil { // the impact page's maps (topology/impact.go)
		slog.Debug("warm: impact maps", "err", err)
	}
	if s.Metrics == nil {
		return
	}
	if ix, err := ref.Snap.PathAttrs(ctx); err == nil {
		if lat, err := s.vmMetric("lat"); err == nil {
			s.peerGroupsFor(ref.Snap, ix, lat)
		}
	}
}

// warmTopVMs is how many of the slowest VMs get their VM page answers
// warmed: on a bad day people open the top of the slow list first, and a VM
// page's diagnosis takes 0.1-0.8 s to build (more while the page's other
// calls run beside it).
const warmTopVMs = 20

// warmTopVMs warms the diagnosis and "what changed" of the slowest VMs (the
// first rows of the VM list as Home and the VM list sort it).
func (s *Server) warmTopVMs(ctx context.Context, h http.Handler) {
	if ctx.Err() != nil || s.Metrics == nil {
		return
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/vms?sort=-lat&offset=0&limit=100", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var list struct{ Rows []struct{ VC, Name string } }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil {
		return
	}
	var paths []string
	for _, v := range list.Rows[:min(len(list.Rows), warmTopVMs)] {
		if v.VC == "" || v.Name == "" {
			continue
		}
		base := "/api/vms/" + url.PathEscape(v.VC) + "/" + url.PathEscape(v.Name)
		paths = append(paths, base+"/diagnosis", base+"/rises")
	}
	work := make(chan string)
	var wg sync.WaitGroup
	for range 2 { // gently: these come after the pass and beside people's requests
		wg.Add(1)
		go func() {
			defer logx.Recover("warm:topvms")
			defer wg.Done()
			for p := range work {
				s.warmPath(ctx, h, p)
			}
		}()
	}
	for _, p := range paths {
		if ctx.Err() != nil {
			break
		}
		work <- p
	}
	close(work)
	wg.Wait()
}
