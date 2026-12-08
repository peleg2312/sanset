// Package api is `sanset api`: JSON over HTTP from the local topology
// snapshot, latency series from VictoriaMetrics (through vmauth), and the
// embedded UI. Every list is paged, filtered and sorted on the server.
package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/auth"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

// Server serves the API and the UI.
type Server struct {
	Snaps   *Snapshots
	Metrics *VMClient // nil: latency endpoints answer 503; Routes = MetricsRoutes()
	noise   noiseJob  // the alert noise review (alerts.go)

	metricsRoutes metrics.Routes      // external VictoriaMetrics, Harvest's database (Settings)
	metricsMu     sync.Mutex          // guards metricsLive
	metricsLive   *config.MetricsLive // what metricsRoutes was built from
	UI            fs.FS               // built web/dist; nil: no UI
	Sources       []config.Source     // configured sources, for the Sources page (no credentials)
	Auth          *auth.Handler       // nil: no sign-in (dev only)
	// CollectorURL is where on-demand reads go (SAN flow LUNs, device
	// latency): the collector Service, which hands them to the leader.
	CollectorURL string
	// CollectorClient sends those reads; nil means a plain client (40 s timeout).
	CollectorClient *http.Client

	// Owners name storage group owners on the Capacity page (api.owners).
	Owners []config.OwnerRule
	// OwnCertFile is SANset's own HTTPS certificate (api.tls.cert_file), for the expiry list.
	OwnCertFile string
	// CheckIgnores hide accepted health check findings (api.check_ignores).
	CheckIgnores []config.CheckIgnore
	// MCP serves the read-only tools at /mcp for AI clients (api.mcp); nil: off.
	MCP *MCPConfig
	// AI is the in-app assistant (api.ai); nil: Ask SANset falls back
	// to SANset's own wording and the Ask box is hidden.
	AI *Assistant
	// NewAI builds the assistant from api.ai (nil: AI stays as set). With
	// it, ApplyLive swaps the assistant when the AI gateway changes on the
	// Settings screen, without a restart.
	NewAI  func(config.AI) (*Assistant, error)
	aiMu   sync.RWMutex
	aiConf *config.AI // what the running assistant was built from
	// Brain is the storage team's Claude Code brain from GitLab (brain.go); nil: off.
	Brain *BrainConf
	// Plans keeps saved change plans for the follow-up (followup.go); nil: off.
	Plans *PlanBook
	// Settings is the Settings screen (view and change SANset's own config); nil: off.
	Settings *SettingsConf
	// Incidents groups problems into incidents (api.incidents); nil: off.
	Incidents *IncidentConf
	// Events is the syslog event stream in VictoriaLogs (events.go,
	// docs/events.md); nil: off, the Events page says how to turn it on.
	Events events.Store
	// EventsMaxLines caps the lines one events read brings back (0: 20,000).
	EventsMaxLines int
	evCache        cache[*events.Set]
	evFail         atomic.Int64 // unix nanoseconds of the last failed events read
	patCache       cache[*patternsResp]

	// Version is this binary's version (`sanset version`); "" shows as dev.
	Version string
	// Upgrade is the upload and status on Settings > System. nil: built from
	// config.yaml's api.upgrade (read through Settings.Base), or made up in the demo.
	Upgrade     *UpgradeConf
	upgradeMu   sync.Mutex
	upgradeAuto *UpgradeConf   // built from upgradeFrom
	upgradeFrom config.Upgrade // what upgradeAuto was built from
	// Advisories is the signed advisory pack (advisories.go). nil: built from
	// config.yaml's api.advisories (read through Settings.Base), or the demo's sample.
	Advisories  *AdvisoryConf
	advMu       sync.Mutex
	advAuto     *AdvisoryConf
	advFrom     config.Advisories
	advCache    cache[*advEstateSet] // versions of every object, 5 minutes
	ransomCache cache[*ransomSet]    // ransomware signals (ransomware.go)

	routes http.Handler // the /api routes without sign-in, for tools run in-process

	capCache   cache[*capacityResp]
	breakCache cache[*breakdown]
	heatCache  cache[*heatmapResp]
	srcCache   cache[*sourcesResp]
	freshCache cache[*freshnessResp]
	// impact answers per snapshot: a fabric's is ~36k VMs (a few MB), so at
	// most impactCacheMax of them (set in Handler)
	impCache snapCache[*topology.Impact]
	// summary, clusters, storage groups and fabric: once per snapshot
	pageCache   snapCache[any]
	hopsCache   cache[*HopHealth]
	estateCache cache[*Estate]
	normCache   cache[*storedSet]           // the collector's stored baselines (insights.go)
	slowCache   cache[*slowSet]             // slow VMs now, for Home and the slow list (slowvms.go)
	lastSlow    atomic.Pointer[lastSlowVMs] // slow VMs last read with Aria fresh (estate.go)
	// estate-wide VM metric maps for sorting the VM list by latency or IOPS
	vmMetricCache cache[map[string]float64]
	vmStatsCache  cache[map[string]VMStat] // /api/vmstats answers per asked VM set (estate.go)
	vmSortCache   cache[[]topology.VMKey]  // VM names in metric order, per filter
	lunSortCache  cache[[]topology.LUNKey]
	lunListCache  cache[any]                  // LUN list pages by name, kind, hosts or slow-group rank, per filter
	lunOrderCache snapCache[[]string]         // LUNs by size or storage group, per filter
	pvKeyCache    snapCache[[]topology.PVKey] // PVs and their latency keys, per filter
	devCache      cache[*DeviceHealth]
	fabCache      cache[*FabricHealth]
	rolloutCache  cache[*rolloutsResp] // rollouts.go: per snapshot, 5 minutes
	diagCache     cache[*Diagnosis]
	flowCache     cache[*flowSet]
	trendCache    cache[map[string][][2]float64] // flow ECT trends per page of initiators and range
	insCache      cache[*insightsResp]
	seasCache     cache[map[string]Normal] // hour-of-week normals of groups and volumes (anomaly.go)
	surgeCache    cache[*surgesResp]       // capacity surges (surge.go)
	pvcCache      cache[*pvcFullResp]      // PVC fullness (pvcfull.go)
	neighCache    cache[*neighboursResp]
	outCache      cache[*outliersResp]   // peer outliers (outliers.go)
	shareCache    cache[*sharedResp]     // what the slow VMs share (bubbleup.go)
	contCache     cache[*contentionResp] // who is hurting it (contention.go)
	congCache     cache[*congestionResp]
	opticsCache   cache[*opticsResp]
	replCache     cache[*replSet]
	naLunCache    cache[map[string]naLUN] // ONTAP LUNs by serial, for delete checks (deleteguard.go)
	shCache       cache[*switchHealthResp]
	naSeenCache   cache[bool]                // Harvest numbers in the store (present.go)
	vmNameCache   snapCache[vmIndex]         // VM name -> its only vCenter, per snapshot (vmkey.go)
	vmSetCache    snapCache[map[string]bool] // every VM key of a snapshot (vmkey.go)
	naCache       cache[*naSizing]
	idleCache     cache[*idleSet]           // per snapshot, an hour (30-day windows)
	healthCache   cache[*healthSet]         // health scores, per snapshot
	latCache      cache[map[string]float64] // write latency now of every storage group and PowerFlex volume
	// SAN health checks: the summary per snapshot and ignore rules
	// generation, the findings per snapshot and check
	checksCache snapCache[*checksResp]
	findCache   snapCache[[]topology.Finding]
	checkGen    uint64          // bumped when CheckIgnores or triage change; under srcMu
	triage      config.Triage   // acknowledged, assigned, snoozed, windows (triage.go); under srcMu
	triageX     *triageIdx      // triage, indexed; under srcMu
	expiries    []config.Expiry // manual end dates (expiry.go); under srcMu
	expCache    cache[*expiryResp]
	driftCache  cache[[]DriftItem]  // source answer changes (drift.go)
	protCache   cache[*protResp]    // protection coverage gaps (protection.go)
	goldenRules []config.GoldenRule // golden config rules (api.golden_rules); under srcMu
	srcMu       sync.Mutex
	reportCache cache[*Report]       // the daily report, per day and snapshot (10 minutes)
	briefCache  cache[*Brief]        // the morning brief, per window and snapshot (5 minutes)
	emsCache    cache[[]ontap.Event] // ONTAP EMS events, per window (ontapevents.go)
	wiCache     cache[*WhatIfResp]   // what-if scenarios, per scenario and snapshot (whatif.go)

	// WhatIfExamples are ready scenarios on the What if page (the demo's presets).
	WhatIfExamples []WhatIfExample

	warmMu  sync.Mutex
	warmReq chan struct{} // a warm pass now (settings changed); see warmSoon
	inner   http.Handler  // the routes without sign-in, for Warm
	// WarmParallel is how many warm URLs load at once (0: 3). See warm.go.
	WarmParallel int
}

// impactCacheMax bounds the impact cache: a whole-fabric answer lists every
// VM behind it (~36k), so 16 of them are already tens of MB.
const (
	impactCacheMax = 16
	itemCacheMax   = 5000
)

// Handler builds the routes.
func (s *Server) Handler() http.Handler {
	s.impCache.setMax(impactCacheMax)
	// Per-VM and per-device answers: people open hundreds of slow VMs on a
	// bad day, and 64 entries made most VM pages a miss (a few KB each).
	for _, c := range []interface{ setMax(int) }{&s.hopsCache, &s.diagCache, &s.devCache, &s.pageCache, &s.lunListCache} {
		c.setMax(itemCacheMax)
	}
	s.checksCache.setMax(4)                      // a few ignore-rule generations
	s.findCache.setMax(len(topology.Checks) + 1) // one per check
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/summary", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		sm, err := s.pageCache.get(t, "summary", func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return t.Summary(ctx)
		})
		if err != nil {
			return nil, err
		}
		sha, loaded := s.Snaps.Info()
		// Present is read per request: a config reload adds or removes source kinds without a new snapshot.
		return map[string]any{"Summary": sm, "Snapshot": map[string]any{"SHA256": sha, "Loaded": loaded}, "Present": s.present(t)}, nil
	}))
	mux.HandleFunc("GET /api/search", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		t0 := time.Now()
		// One hit more than asked says whether there are more (14 vCenters may share a VM name).
		limit := intParam(r, "limit", 20, 100)
		hits, err := t.Search(r.Context(), r.URL.Query().Get("q"), limit+1)
		more := len(hits) > limit
		if more {
			hits = hits[:limit]
		}
		return map[string]any{"Hits": hits, "More": more, "TookMs": time.Since(t0).Milliseconds()}, err
	}))
	mux.HandleFunc("GET /api/vms", s.snap(s.listVMs))
	mux.HandleFunc("GET /api/clusters", s.snapCached("clusters", func(ctx context.Context, t *topology.Snapshot) (any, error) {
		return t.Clusters(ctx)
	}))
	mux.HandleFunc("GET /api/vms/{vc}/{name}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return t.VM(r.Context(), r.PathValue("vc"), r.PathValue("name"))
	}))
	mux.HandleFunc("GET /api/vms/{vc}/{name}/latency", s.latency)
	mux.HandleFunc("GET /api/vms/{vc}/{name}/hops", s.hops)
	mux.HandleFunc("GET /api/vms/{vc}/{name}/diagnosis", s.diagnose)
	mux.HandleFunc("GET /api/estate", s.estate)
	mux.HandleFunc("GET /api/estate/slow", s.slowList)
	mux.HandleFunc("GET /api/estate/slow/shared", s.slowShared)
	mux.HandleFunc("GET /api/outliers", s.outliers)
	mux.HandleFunc("GET /api/contention", s.contention)
	mux.HandleFunc("GET /api/groupstats", s.groupStats)
	mux.HandleFunc("GET /api/fabric/health", s.fabricHealth)
	mux.HandleFunc("GET /api/fabric/congestion", s.congestion)
	mux.HandleFunc("GET /api/fabric/optics", s.optics)
	mux.HandleFunc("GET /api/replication", s.replication)
	mux.HandleFunc("GET /api/fabric/switch-health", s.switchHealth)
	mux.HandleFunc("GET /api/health/scores", s.healthScores)
	mux.HandleFunc("GET /api/problems", s.problems)
	mux.HandleFunc("GET /api/health/scores/{kind}/{name...}", s.healthScore)
	mux.HandleFunc("GET /api/flows", s.flows)
	mux.HandleFunc("GET /api/flows/luns", s.flowLUNs)
	mux.HandleFunc("GET /api/luns/{naa}/device-latency", s.deviceLatency)
	mux.HandleFunc("GET /api/luns/{naa}/health", s.deviceHealth)
	mux.HandleFunc("GET /api/vmstats", s.vmStats)
	mux.HandleFunc("GET /api/groups", s.snapCached("groups", func(ctx context.Context, t *topology.Snapshot) (any, error) {
		return t.ArrayGroups(ctx)
	}))
	mux.HandleFunc("GET /api/hosts", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		q := r.URL.Query()
		rows, total, err := t.ListHosts(r.Context(), q.Get("q"), q.Get("vc"), q.Get("cluster"), page(r))
		return list(rows, total), err
	}))
	mux.HandleFunc("GET /api/hosts/{vc}/{name}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return t.Host(r.Context(), r.PathValue("vc"), r.PathValue("name"))
	}))
	mux.HandleFunc("GET /api/luns", s.snap(s.listLUNs))
	// ONTAP volumes with no LUN in the LUN list (NAS volumes): the LUN list
	// of a NetApp cluster shows them under its table.
	mux.HandleFunc("GET /api/ontap/volumes", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		q := r.URL.Query()
		rows, total, err := t.ONTAPVolumesNoLUN(r.Context(), q.Get("cluster"), q.Get("q"), 100)
		return list(rows, total), err
	}))
	mux.HandleFunc("GET /api/luns/{naa}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return s.lunDetail(r.Context(), t, r.PathValue("naa"))
	}))
	mux.HandleFunc("GET /api/fabric", s.snapCached("fabric", func(ctx context.Context, t *topology.Snapshot) (any, error) {
		sw, err := t.Switches(ctx)
		if err != nil {
			return nil, err
		}
		fis, err := t.FIs(ctx)
		return map[string]any{"Switches": sw, "FIs": fis}, err
	}))
	mux.HandleFunc("GET /api/fabric/{switch}/config", s.snap(s.switchConfig))
	mux.HandleFunc("POST /api/fabric/{switch}/config/explain", s.configExplain)
	mux.HandleFunc("GET /api/config-compare", s.snap(s.configCompare))
	mux.HandleFunc("GET /api/fabric/{switch}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return t.SwitchPage(r.Context(), r.PathValue("switch"))
	}))
	mux.HandleFunc("GET /api/impact", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !slices.Contains(topology.ImpactKinds, q.Get("kind")) {
			writeErr(w, http.StatusBadRequest, errors.New("kind must be one of "+strings.Join(topology.ImpactKinds, ", ")))
			return
		}
		if q.Get("value") == "" {
			writeErr(w, http.StatusBadRequest, errors.New("value is required"))
			return
		}
		s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
			im, err := s.impCache.get(t, q.Get("kind")+"|"+q.Get("value"), func() (*topology.Impact, error) {
				// not the request's context: a cancelled first caller must not fail the requests waiting on it
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				return t.Impact(ctx, q.Get("kind"), q.Get("value"))
			})
			switch {
			case topology.IsUnknown(err):
				return nil, httpErr{http.StatusNotFound, err}
			case topology.IsBadElement(err):
				return nil, httpErr{http.StatusBadRequest, err}
			case err != nil:
				return nil, err
			}
			return impactPage(im, q.Get("cluster"), intParam(r, "access_offset", 0, 1<<30), intParam(r, "redundancy_offset", 0, 1<<30), intParam(r, "limit", 50, 500)), nil
		})(w, r)
	})
	s.ocpRoutes(mux)
	mux.HandleFunc("GET /api/changes", s.snap(s.changes))
	mux.HandleFunc("GET /api/ontap/events", s.ontapEvents)
	mux.HandleFunc("GET /api/rollouts", s.rollouts)
	mux.HandleFunc("POST /api/rollouts/note", s.rolloutNote)
	mux.HandleFunc("GET /api/checks", s.snap(s.checks))
	mux.HandleFunc("GET /api/checks/{id}", s.snap(s.checkFindings))
	mux.HandleFunc("GET /api/triage", s.getTriage)
	mux.HandleFunc("GET /api/expiries", s.expiryList)
	mux.HandleFunc("GET /api/protection", s.protection)
	mux.HandleFunc("POST /api/triage", s.postTriage)
	mux.HandleFunc("GET /api/insights", s.insights)
	mux.HandleFunc("GET /api/neighbours", s.neighbours)
	mux.HandleFunc("GET /api/capacity", s.capacity)
	mux.HandleFunc("GET /api/capacity/surges", s.surges)
	mux.HandleFunc("GET /api/ocp/pvcfull", s.pvcFull)
	s.capRoutes(mux)
	mux.HandleFunc("GET /api/heatmap", s.heatmap)
	mux.HandleFunc("GET /api/sources", s.sources)
	mux.HandleFunc("GET /api/freshness", s.freshness)
	mux.HandleFunc("GET /api/report", s.report)
	mux.HandleFunc("GET /api/export/estate.xlsx", s.exportXLSX)
	mux.HandleFunc("GET /api/export/estate/{sheet}", s.exportCSV)
	mux.HandleFunc("GET /api/brief", s.brief)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("POST /api/settings/metrics/test", s.testMetrics)
	mux.HandleFunc("POST /api/settings/auth/test", s.testAuth)
	mux.HandleFunc("GET /api/settings/metrics/stats", s.metricsStats)
	mux.HandleFunc("PUT /api/settings/{section}", s.putSettings)
	mux.HandleFunc("DELETE /api/settings/{section}", s.putSettings)
	mux.HandleFunc("GET /api/reclaim", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return s.reclaimPage(r, t)
	}))
	mux.HandleFunc("GET /api/reclaim/netapp", s.netappSizing)
	mux.HandleFunc("GET /api/reclaim/idle", s.idleInactive)
	s.upgradeRoutes(mux)
	s.advisoryRoutes(mux)
	s.ransomRoutes(mux)
	// /healthz also says the version and the loaded snapshot's schema (the
	// upgrade agent's health check reads them); the status codes are as before.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		vi := s.versionInfo()
		_, err := s.Snaps.Get()
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			if err != nil {
				vi["error"] = err.Error()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				json.NewEncoder(w).Encode(vi)
				return
			}
			vi["status"] = "ok"
			writeJSON(w, vi)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		// The upgrade agent reads the schema: every api of the new release
		// must serve a snapshot it built for (docs/upgrades.md, Health).
		sha, loaded := s.Snaps.Info()
		fmt.Fprintf(w, "ok version=%s topology_schema=%d snapshot_schema=%d snapshot=%s loaded=%s\n", vi["version"], vi["topology_schema"], vi["snapshot_schema"], short(sha), loaded.UTC().Format(time.RFC3339))
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		metrics.WritePrometheus(w)
		s.writeIncidentMetrics(w)
	})
	mux.HandleFunc("GET /api/incidents", s.incidentsList)
	mux.HandleFunc("GET /api/incidents/{id}", s.incidentGet)
	// Grafana's webhook contact point: its own token, not a sign-in (auth.Guard lets it through).
	mux.HandleFunc("POST /api/alerts/grafana", s.alertsGrafana)
	s.aiRoutes(mux)
	s.brainRoutes(mux)
	s.alertRoutes(mux)
	s.planRoutes(mux)
	s.followRoutes(mux)
	s.whatIfRoutes(mux)
	s.eventsRoutes(mux)
	s.routes = mux
	if s.MCP != nil {
		// Its own bearer tokens: the sign-in guard covers /api/ only.
		h := s.mcpHandler()
		for _, m := range []string{"POST", "GET", "DELETE"} {
			mux.Handle(m+" /mcp", h)
		}
	}
	if s.UI != nil {
		mux.Handle("GET /", spa(s.UI))
	}
	s.inner = mux // for Warm: the same routes without sign-in
	if s.Auth == nil {
		mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, map[string]any{"auth": false})
		})
		return timing(gzipped(sameOrigin(mux)))
	}
	mux.HandleFunc("POST /api/login", s.Auth.Login)
	mux.HandleFunc("POST /api/logout", s.Auth.Logout)
	mux.HandleFunc("GET /api/me", s.Auth.Me)
	return timing(gzipped(sameOrigin(s.Auth.Guard(mux))))
}

type handlerFunc func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error)

// snap gets the live snapshot, runs h and writes JSON or an error.
func (s *Server) snap(h handlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ref, err := s.Snaps.Acquire()
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		defer ref.Release()
		t := ref.Snap
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		v, err := h(w, r.WithContext(ctx), t)
		var he httpErr
		switch {
		case errors.As(err, &he):
			writeErr(w, he.code, he.err)
		case errors.Is(err, sql.ErrNoRows):
			writeErr(w, http.StatusNotFound, errors.New("not found"))
		case err != nil:
			slog.Error("api", "path", r.URL.Path, "err", err)
			writeErr(w, http.StatusInternalServerError, errors.New("query failed"))
		default:
			writeJSON(w, v)
		}
	}
}

// snapCached is snap for answers that depend on the snapshot alone: each is
// computed once per snapshot and kept until the next one is swapped in.
func (s *Server) snapCached(key string, load func(ctx context.Context, t *topology.Snapshot) (any, error)) http.HandlerFunc {
	return s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return s.pageCache.get(t, key, func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return load(ctx, t)
		})
	})
}

// latency returns the VM's latency and IOPS series for the chosen range.
func (s *Server) latency(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	rng, err := time.ParseDuration(r.URL.Query().Get("range"))
	if err != nil || rng <= 0 || rng > 31*24*time.Hour {
		rng = 6 * time.Hour
	}
	end := time.Now()
	step := max(rng/300, 5*time.Minute).Truncate(time.Minute)
	names := []string{"sanset_vm_write_latency_ms", "sanset_vm_read_latency_ms", "sanset_vm_write_latency_peak_ms", "sanset_vm_write_iops", "sanset_vm_read_iops"}
	res := make([][]Series, len(names))
	errs := make([]error, len(names))
	loads := make([]func(), len(names))
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var vi vmIndex
	if ref, err := s.Snaps.Acquire(); err == nil {
		vi = s.vmNameIndex(ref.Snap)
		ref.Release()
	}
	// This VM's series only (vCenter + name); max() joins its series from
	// before the vc label existed with the newer one into one line.
	sel := vi.sel1(r.PathValue("vc"), r.PathValue("name"))
	for i, m := range names {
		q := fmt.Sprintf(`max(%s%s)`, m, sel)
		loads[i] = func() { res[i], errs[i] = s.Metrics.QueryRange(ctx, q, end.Add(-rng), end, step) }
	}
	// The VM's hour-of-week normal over the range (anomaly.go): stored
	// hourly by the collector, so the band is two small reads.
	var normSer [2][]Series
	id := strconv.Quote(vmKey(r.PathValue("vc"), r.PathValue("name")))
	for i, m := range []string{NormalMetric, NormalStdMetric} {
		q := fmt.Sprintf(`max(%s{kind="vm",id=%s})`, m, id)
		loads = append(loads, func() { normSer[i], _ = s.Metrics.QueryRange(ctx, q, end.Add(-rng), end, step) })
	}
	parallel(loads...)
	out := map[string][]Series{}
	for i, m := range names {
		if errs[i] != nil {
			writeErr(w, http.StatusBadGateway, errs[i])
			return
		}
		out[m] = res[i]
	}
	if band := normalBand(normSer[0], normSer[1], lim()); band != nil {
		out["normal"], out["band_high"] = band[:1], band[1:]
	}
	writeJSON(w, map[string]any{"Range": rng.String(), "Step": step.String(), "Series": out})
}

type listResp[T any] struct {
	Rows  []T
	Total int
}

func list[T any](rows []T, total int) listResp[T] {
	if rows == nil {
		rows = []T{}
	}
	return listResp[T]{rows, total}
}

func page(r *http.Request) topology.Page {
	return topology.Page{Offset: intParam(r, "offset", 0, 1<<30), Limit: intParam(r, "limit", 50, 500), Sort: r.URL.Query().Get("sort")}
}

func intParam(r *http.Request, name string, def, maxV int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil || v < 0 {
		return def
	}
	return min(v, maxV)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"Error": err.Error()})
}

// spa serves the built UI, and index.html for client-side routes. Every file
// is read, hashed for its ETag and gzipped once here, not on each request.
// Hashed assets are cached for a year; index.html is revalidated (ETag) so a
// new build shows up at the next load.
func spa(ui fs.FS) http.Handler {
	files := map[string]*staticFile{}
	_ = fs.WalkDir(ui, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if f, err := loadStatic(ui, p); err == nil {
			files[p] = f
		} else {
			slog.Warn("ui file", "path", p, "err", err)
		}
		return nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		f := files[p]
		if f == nil {
			f = files["index.html"]
		}
		if f == nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		if strings.HasPrefix(p, "assets/") && f.path == p { // hashed file names: cache forever
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		h.Set("Content-Type", f.ctype)
		h.Set("ETag", f.etag)
		body := f.raw
		if f.gz != nil && r.Header.Get("Range") == "" && acceptsGzip(r) {
			h.Set("Content-Encoding", "gzip")
			body = f.gz
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	})
}

// staticFile is one UI file, ready to send.
type staticFile struct {
	path, ctype, etag string
	raw, gz           []byte // gz nil: sent as it is
}

func loadStatic(ui fs.FS, p string) (*staticFile, error) {
	raw, err := fs.ReadFile(ui, p)
	if err != nil {
		return nil, err
	}
	f := &staticFile{path: p, raw: raw, ctype: mime.TypeByExtension(path.Ext(p))}
	if f.ctype == "" {
		f.ctype = http.DetectContentType(raw)
	}
	sum := sha256.Sum256(raw)
	f.etag = `"` + hex.EncodeToString(sum[:12]) + `"`
	if len(raw) >= gzipMin && compressible(f.ctype) {
		var b bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
		zw.Write(raw)
		zw.Close()
		if b.Len() < len(raw)*9/10 {
			f.gz = b.Bytes()
		}
	}
	return f, nil
}

// timing records request durations for the API targets.
func timing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t0 := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			route := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/api/"), "/", 2)[0]
			metrics.Self.GetOrCreateHistogram(fmt.Sprintf(`sanset_api_request_duration_seconds{route=%q}`, route)).UpdateDuration(t0)
		}
	})
}
