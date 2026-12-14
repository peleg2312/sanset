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
	"math"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/auth"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/fingerprint"
	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

// Server serves the API and the UI.
type Server struct {
	Snaps   *Snapshots
	Metrics *VMClient   // nil: latency endpoints answer 503; Routes = MetricsRoutes()
	noise   noiseJob    // the alert noise review (alerts.go)
	tuner   tunerJob    // the rule tuner (tuner.go)
	srpHits srpHitCache // PowerMax SRPs for search (search_srp.go)

	metricsRoutes metrics.Routes      // external VictoriaMetrics, Harvest's database (Settings)
	metricsMu     sync.Mutex          // guards metricsLive
	metricsLive   *config.MetricsLive // what metricsRoutes was built from
	metricsStamp  string              // and its CA files then (config.FileStamp)
	UI            fs.FS               // built web/dist; nil: no UI
	Sources       []config.Source     // configured sources, for the Sources page (no credentials)
	Auth          *auth.Handler       // nil: no sign-in (dev only)
	// CollectorURL is where on-demand reads go (SAN flow LUNs, device
	// latency): the collector Service, which hands them to the leader.
	CollectorURL string
	// CollectorClient sends those reads; nil means a plain client (40 s timeout).
	CollectorClient *http.Client

	// VCenterHosts: browser host name per vCenter (api.vcenter_hosts), guarded by srcMu.
	VCenterHosts map[string]string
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
	NewAI   func(config.AI) (*Assistant, error)
	aiMu    sync.RWMutex
	aiConf  *config.AI // what the running assistant was built from
	aiStamp string     // and its key and CA files then (config.FileStamp)
	// Brain is the storage team's Claude Code brain from GitLab (brain.go); nil: off.
	Brain *BrainConf
	// Plans keeps saved change plans for the follow-up (followup.go); nil: off.
	Plans *PlanBook
	// Views keeps the team's saved list views (views.go); nil: off.
	Views *ViewBook
	// Team keeps triage marks and maintenance windows in their own store
	// (teamstore.go, docs/triage.md); nil: in the Settings overlay.
	Team *TeamStore
	// Games keeps game day runs (gameday.go); nil: kept in memory on this replica.
	Games     *GameBook
	practice  practiceSet      // per-run practice views of simulated games (gameday_routes.go)
	gameBlind bool             // a practice view that hides SANset's verdict (detective game)
	gameSim   bool             // a simulated game's practice view: SAN Analytics flows are not simulated
	inGame    bool             // any practice view: nothing it serves writes or starts background work
	game      *gameFocus       // a simulated game's VMs and cause, put first on the estate pages (gameday_focus.go)
	gameOv    *gameday.Overlay // a simulated game's numbers, for reads that do not go through Metrics (vmlive.go)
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
	// fpinCache: FPIN notices from the arrays (fpin.go).
	fpinCache cache[fpinCached]
	// telCache: PowerMax telemetry state per array (pmaxtelemetry.go).
	telCache cache[telemetryResp]

	// Memory is the incident memory: records, notes, runbook drafts (api.memory); nil: off.
	Memory *MemoryConf
	// Investigations is the investigation agent (api.investigations); nil: off.
	Investigations *InvestigateConf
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

	storeCache cache[MetricsStorage] // metric storage disk and days left (metrics_storage.go)
	// Workload fingerprints from the collector (fingerprints.go).
	fpCache       cache[*fingerprint.Report]
	fpDetailCache cache[*fingerprint.Detail]
	decayCache    cache[*DecayReport] // slow decay report, hourly (decay.go)
	// QoS (qos.go, qos_plan.go): kept per server, not per snapshot, so a
	// topology swap never throws away the 30-day plan.
	qosC      cache[*qosAll]      // limits in place, 5 minutes
	planC     cache[*planBase]    // 30 days of daily VM numbers, until the next day is in
	planAns   cache[*QoSPlanResp] // whole plan answers per settings and scope
	qosRun    planRun             // the daily analysis run on demand (qos_run.go)
	qosRecent recentURLs          // plan settings people used lately: warmed with the rest

	// Interop is the interop (HCL) pack and imports (interop.go). nil: built
	// from config.yaml's api.interop, or the demo's sample.
	Interop  *InteropConf
	iopMu    sync.Mutex
	iopAuto  *InteropConf
	iopFrom  config.Interop
	iopDemo  bool
	iopCache cache[*iopSet]      // every host judged, per snapshot and state, 5 minutes
	iopHosts cache[*iopHostsSet] // every host's stack, per snapshot

	routes http.Handler // the /api routes without sign-in, for tools run in-process

	capCache   cache[*capacityResp]
	breakCache cache[*breakdown]

	capHistCache cache[*capHistResp] // capacity graphs per range and system (caphist.go)

	capFindCache cache[*capIndex] // capacity search rows per window and snapshot (capfind.go)

	headCache    cache[*headroomResp]     // performance headroom per window (headroom.go)
	heatPatCache cache[*heatPatternsResp] // recurring heatmap patterns, hourly (heatpatterns.go)

	heatCache  cache[*heatmapResp]
	srcCache   cache[*sourcesResp]
	freshCache cache[*freshnessResp]
	// impact answers per snapshot: a fabric's is ~36k VMs (a few MB), so at
	// most impactCacheMax of them (set in Handler)
	impCache snapCache[*topology.Impact]
	// summary, clusters, storage groups and fabric: once per snapshot
	pageCache   snapCache[any]
	listCache   snapCache[any]              // pages of lists that are not otherwise kept (hosts, NVMe): default size, own entries
	tmCache     snapCache[*TimeMachinePath] // time machine paths per snapshot (timemachine.go)
	hopsCache   cache[*HopHealth]
	estateCache cache[*Estate]
	normCache   cache[*storedSet]           // the collector's stored baselines (insights.go)
	slowCache   cache[*slowSet]             // slow VMs now, for Home and the slow list (slowvms.go)
	lastSlow    atomic.Pointer[lastSlowVMs] // slow VMs last read with Aria fresh (estate.go)
	// estate-wide VM metric maps for sorting the VM list by latency or IOPS
	vmMetricCache cache[map[string]float64]
	vmStatsCache  cache[map[string]VMStat] // /api/vmstats answers per asked VM set (estate.go)
	grpStatsCache cache[map[string]VMStat] // /api/groupstats answers per asked group set (estate.go)
	lunStatsCache cache[map[string]VMStat] // /api/lunstats answers per asked LUN set (lunstats.go)
	vmSortCache   cache[[]topology.VMKey]  // VM names in metric order, per filter
	lunSortCache  cache[lunSorted]
	lunListCache  cache[any]                  // LUN list pages by name, kind, hosts or slow-group rank, per filter
	lunOrderCache snapCache[[]string]         // LUNs by size or storage group, per filter
	pvKeyCache    snapCache[[]topology.PVKey] // PVs and their latency keys, per filter
	devCache      cache[*DeviceHealth]
	fabCache      cache[*FabricHealth]
	rolloutCache  cache[*rolloutsResp] // rollouts.go: per snapshot, 5 minutes
	diagCache     cache[*Diagnosis]
	flowCache     cache[*flowSet]
	pathCache     cache[*pathSet]                // per-path latency per window (pathlatency.go)
	trendCache    cache[map[string][][2]float64] // flow ECT trends per page of initiators and range
	insCache      cache[*insightsResp]
	seasCache     cache[map[string]Normal] // hour-of-week normals of groups and volumes (anomaly.go)
	surgeCache    cache[*surgesResp]       // capacity surges (surge.go)
	pvcCache      cache[*pvcFullResp]      // PVC fullness (pvcfull.go)
	neighCache    cache[*neighboursResp]
	naPressCache  cache[*naPressureResp] // NetApp headroom and CPs, estate-wide (netapp_pressure.go)
	naBoxCache    cache[*naBox]          // NetApp disks, aggregate and RAID state, HA partners (netapp_box.go)
	naVolCache    cache[*naVolFill]      // NetApp LUN volumes that will fill (netapp_volfill.go)
	naHACache     cache[*naHALoad]       // NetApp HA pair takeover load, per cluster (netapp_ha.go)
	outCache      cache[*outliersResp]   // peer outliers (outliers.go)
	shareCache    cache[*sharedResp]     // what the slow VMs share (bubbleup.go)
	contCache     cache[*contentionResp] // who is hurting it (contention.go)
	walkCache     cache[*walkResp]       // graph-walk root cause (rcawalk.go)
	congCache     cache[*congestionResp]
	opticsCache   cache[*opticsResp]
	forecastCache cache[*opticsForecastResp] // optics forecast (opticsforecast.go)
	replCache     cache[*replSet]
	naLunCache    cache[map[string]naLUN] // ONTAP LUNs by serial, for delete checks (deleteguard.go)
	shCache       cache[*switchHealthResp]
	islCache      cache[*islLive]               // ISL load for the fabric map (fabricmap.go)
	portHistCache cache[*PortHistory]           // one port's traffic per range (topports.go)
	topCache      cache[*topSet]                // every port's numbers per window (topports.go)
	portOffCache  cache[*portOffResp]           // ports off their hour-of-week normal (portnormals.go)
	portNormCache cache[*portNormalSet]         // their normals, per hour (portnormals.go)
	naSeenCache   cache[bool]                   // Harvest numbers in the store (present.go)
	vmNameCache   snapCache[vmIndex]            // VM name -> its only vCenter, per snapshot (vmkey.go)
	vmSetCache    snapCache[map[string]bool]    // every VM key of a snapshot (vmkey.go)
	vmDetails     snapCache[*topology.VMDetail] // one VM's topology, per snapshot (vmDetail)
	srpCache      cache[map[string][]string]    // PowerMax array -> its SRPs (vmsrp.go)
	naCache       cache[*naSizing]
	naExcl        []config.NetAppExclude    // Settings > NetApp in effect (settings_netapp.go)
	lab           labState                  // game days lab mode config in effect (gamelab.go)
	idleCache     cache[*idleSet]           // per snapshot, an hour (30-day windows)
	healthCache   cache[*healthSet]         // health scores, per snapshot
	objQueries    metrics.QueryCache        // object pages' range answers, 30 s (5 min for past windows) (obj.go)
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

	clusterCerts clusterCertState // SANset's own certificates (clustercerts.go)

	driftCache  cache[[]DriftItem]  // source answer changes (drift.go)
	fieldsCache cache[*fieldsSet]   // expected source fields found or missing (sourcefields.go)
	protCache   cache[*protResp]    // protection coverage gaps (protection.go)
	goldenRules []config.GoldenRule // golden config rules (api.golden_rules); under srcMu
	srcMu       sync.Mutex
	paused      []config.Source      // disabled sources (Sources page shows them paused)
	reportCache cache[*Report]       // the daily report, per day and snapshot (10 minutes)
	briefCache  cache[*Brief]        // the morning brief, per window and snapshot (5 minutes)
	periodCache cache[*PeriodReport] // the weekly and monthly report, per period, hour and snapshot (report_period.go)
	emsCache    cache[[]ontap.Event] // ONTAP EMS events, per window (ontapevents.go)
	dell        dellCaches           // PowerMax alerts, service levels, Dell capacity (dell_*.go)
	wiCache     cache[*WhatIfResp]   // what-if scenarios, per scenario and snapshot (whatif.go)
	replayCache cache[[]gamePoint]   // game day replays, per snapshot, VM and window (gameday_routes.go)

	// haCache: unplanned ONTAP takeovers, per window (takeover.go).
	haCache cache[[]defchange.Takeover]

	// WhatIfExamples are ready scenarios on the What if page (the demo's presets).
	WhatIfExamples []WhatIfExample

	warmMu sync.Mutex
	// peers is the host-against-peers grouping of every VM, built once per
	// snapshot and VM latency answer (outliers.go peerGroupsFor).
	peers   peerMemo
	warmReq chan struct{} // a warm pass now (settings changed); see warmSoon
	warmed  atomic.Bool   // the first warm pass has ended (/readyz)
	inner   http.Handler  // the routes without sign-in, for Warm
	// WarmParallel is how many warm URLs load at once (0: 3). See warm.go.
	WarmParallel int

	esxCache cache[[]esxInactive] // hosts with paths not active, Aria (esxpaths.go)

	haAlertCache cache[[]haAlert] // ONTAP HA pairs that cannot take over, Harvest Health (hacheck.go)
	// Fine: the 20 s store's copies (fine.go); empty: the VM chart's 20 s
	// line covers only the last hour, read from vCenter.
	Fine []*VMClient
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
	for _, c := range []interface{ setMax(int) }{&s.hopsCache, &s.diagCache, &s.devCache, &s.pageCache, &s.lunListCache, &s.vmDetails} {
		c.setMax(itemCacheMax)
	}
	s.listCache.setMax(256)
	// Answers built before the first array pull landed are rebuilt within
	// seconds of it, not after a minute plus a stale-served refresh.
	// No VM latency yet (Aria's first samples land after the arrays'): kept 20 s, not a minute, or the
	// VM page read "slow" on its chart beside a diagnosis that had no latency (UX round 5, vm01573).
	s.diagCache.setThin(diagThin)
	// A LUN sort missing a platform's numbers is kept for seconds, not a minute (lunlist.go).
	s.vmMetricCache.setThin(func(m map[string]float64) bool { return lunPartial(m) != "" })
	s.lunSortCache.setThin(func(l lunSorted) bool { return l.Partial != "" })
	s.estateCache.setThin(func(e *Estate) bool { return len(e.ArraysNotIn) > 0 })
	s.checksCache.setMax(4 + 8)                  // a few ignore-rule generations, and per site (site=)
	s.findCache.setMax(len(topology.Checks) + 1) // one per check
	mux := http.NewServeMux()
	s.inventoryRoutes(mux)
	s.perfRoutes(mux)
	s.qosRoutes(mux)     // QoS limits across the SAN (qos.go)
	s.qosPlanRoutes(mux) // QoS tier planning (qos_plan.go)
	s.fabricRoutes(mux)
	s.fiRoutes(mux)
	s.hostBladeRoutes(mux)
	s.opsRoutes(mux)
	s.ocpRoutes(mux)
	s.capacityRoutes(mux)
	s.arraysRoutes(mux)
	s.capRoutes(mux)
	s.upgradeRoutes(mux)
	s.advisoryRoutes(mux)
	s.interopRoutes(mux)
	s.ransomRoutes(mux)
	s.decayRoutes(mux)
	s.countsRoutes(mux) // headline counts, one definition each (counts.go)
	s.dellRoutes(mux)   // PowerMax alerts, service levels, Dell capacity (dell_routes.go)
	s.vsphereRoutes(mux)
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
	// /readyz is the pod's readiness (deploy/helm api.yaml): a snapshot is
	// loaded and the first warm pass has ended, or readyWarmMax has passed
	// since the snapshot came in. Without the wait a new pod (upgrade,
	// restart) took traffic with every cache empty: Home's first answers
	// took 10-25 s on the full-scale test estate while the warm pass ran.
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if _, err := s.Snaps.Get(); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if _, loaded := s.Snaps.Info(); !s.warmed.Load() && time.Since(loaded) < readyWarmMax {
			http.Error(w, "warming the first answers", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		metrics.WritePrometheus(w)
		s.writeIncidentMetrics(w)
		s.writeClusterCertMetrics(w) // sanset_cert_expiry_timestamp_seconds (clustercerts.go)
	})
	mux.HandleFunc("GET /api/incidents", s.incidentsList)
	mux.HandleFunc("GET /api/incidents/{id}", s.incidentGet)
	mux.HandleFunc("GET /api/incidents/{id}/layers", s.incidentLayersGet) // layer at fault (latency_budget_api.go)
	// Grafana's webhook contact point: its own token, not a sign-in (auth.Guard lets it through).
	mux.HandleFunc("POST /api/alerts/grafana", s.alertsGrafana)
	s.memRoutes(mux)
	s.aiRoutes(mux)
	s.aiDutyRoutes(mux) // AI on duty: controls, auto investigations, watches (aiduty.go)
	s.investigationRoutes(mux)
	s.brainRoutes(mux)
	s.alertRoutes(mux)
	s.tunerRoutes(mux)
	s.planRoutes(mux)
	s.followRoutes(mux)
	s.whatIfRoutes(mux)
	s.objRoutes(mux)
	s.timeMachineRoutes(mux)
	s.eventsRoutes(mux)
	s.fpinRoutes(mux) // FPIN notices from the arrays (fpin.go, docs/powermax-105.md)
	// PowerMax 10.5 telemetry intake (pmaxtelemetry.go, docs/powermax-telemetry.md).
	s.telemetryRoutes(mux)
	s.siteRoutes(mux)
	s.gamedayRoutes(mux)
	s.viewRoutes(mux)   // team views (views.go, docs/views.md)
	s.apiDocRoutes(mux) // OpenAPI reference (apidoc.go, docs/api.md)
	s.routes = mux
	s.mcpAdminRoutes(mux) // Settings > MCP server (mcp_admin.go, docs/mcp-plugin.md)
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
		return secHeaders(timing(gzipped(sameOrigin(goodQuery(s.listCSV(s.practiceView(s.siteFilter(mux))))))))
	}
	mux.HandleFunc("POST /api/login", s.Auth.Login)
	mux.HandleFunc("POST /api/logout", s.Auth.Logout)
	mux.HandleFunc("GET /api/me", s.Auth.Me)
	return secHeaders(timing(gzipped(sameOrigin(goodQuery(s.Auth.Guard(s.listCSV(s.practiceView(s.siteFilter(mux)))))))))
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
		case err != nil && r.Context().Err() != nil && errors.Is(err, context.Canceled):
			// The caller left (tab closed, page changed): nothing to answer, nothing wrong.
			slog.Debug("api: caller left before the answer", "route", routeOf(r))
		case err != nil && errors.Is(err, context.DeadlineExceeded):
			slog.Error("api: query ran out of time", "route", routeOf(r), "path", r.URL.Path, "limit", "10s", "err", err)
			writeErr(w, http.StatusGatewayTimeout, errors.New("the query took longer than 10 s"))
		case err != nil:
			slog.Error("api: query failed", "route", routeOf(r), "path", r.URL.Path, "err", err)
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

// stepEnd is the last point of a range query ending at t: t rounded up to a
// whole number of steps since the Unix epoch. That is the grid
// VictoriaMetrics aligns a cached range query to, and the last point's
// window (end-step, end] still holds t: truncating dropped up to a whole
// step of the newest data (5 h on 30 days). Never in the future: rounded
// down then (VictoriaMetrics' cached answer stops at now anyway, an
// uncached one drew a point whose window was mostly empty).
func stepEnd(t time.Time, step time.Duration) time.Time {
	return stepEndAt(t, step, time.Now())
}

func stepEndAt(t time.Time, step time.Duration, now time.Time) time.Time {
	s := int64(step / time.Second)
	if s <= 0 {
		return t
	}
	u := t.Unix()
	if r := u % s; r != 0 {
		u += s - r
		if u > now.Unix() {
			u -= s
		}
	}
	return time.Unix(u, 0)
}

// stepStart is the first point of a range of rng ending at end, on end's
// grid (cached and uncached answers then have the same points).
func stepStart(end time.Time, rng, step time.Duration) time.Time {
	if step <= 0 {
		return end.Add(-rng)
	}
	n := (rng + step - 1) / step
	return end.Add(-n * step)
}

// chartShortAfter: a chart whose newest point is older than this before its
// last step is short (VictoriaMetrics' cache offset, 30 min, and samples
// that land up to 10 min late).
const chartShortAfter = 45 * time.Minute

// chartShort says a chart's main series came back short: empty, ending well
// before end, starting well after start, or with steps missing between its
// first and last point (the shapes a cached answer has when samples were
// refilled after it was cached). A VM younger than the range, or one off
// for a while, is asked twice: one VM's few series, cheap.
func chartShort(main [][]Series, start, end time.Time, step time.Duration) bool {
	ts := map[float64]bool{}
	for _, ser := range main {
		for _, x := range ser {
			for _, p := range x.Points {
				ts[p[0]] = true
			}
		}
	}
	if len(ts) == 0 {
		return true
	}
	first, last := math.Inf(1), math.Inf(-1)
	for t := range ts {
		first, last = min(first, t), max(last, t)
	}
	sec := step.Seconds()
	if last < float64(end.Add(-chartShortAfter).Unix()) || first > float64(start.Unix())+2*sec {
		return true
	}
	want := (last-first)/sec + 1
	return sec > 0 && float64(len(ts)) < 0.9*want
}

// rangeParam reads a chart's range=: a Go duration ("6h", "168h") or whole
// days ("7d", "30d", as links and bookmarks write them). Anything else, or
// outside (0, 31 days], is 6 h.
func rangeParam(v string) time.Duration {
	rng, err := time.ParseDuration(v)
	if n, ok := strings.CutSuffix(v, "d"); err != nil && ok {
		if days, e := strconv.Atoi(n); e == nil {
			rng, err = time.Duration(days)*24*time.Hour, nil
		}
	}
	if err != nil || rng <= 0 || rng > 31*24*time.Hour {
		return 6 * time.Hour
	}
	return rng
}

// latency returns the VM's latency and IOPS series for the chosen range.
func (s *Server) latency(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	rng := rangeParam(r.URL.Query().Get("range"))
	step := max(rng/300, 5*time.Minute).Truncate(time.Minute)
	// Points on the samples' 5-minute times (Aria's sample time), the newest
	// one included: time.Now() put them up to 5 minutes off the samples.
	end := stepEnd(time.Now().Truncate(5*time.Minute), step)
	start := stepStart(end, rng, step)
	names := []string{"sanset_vm_write_latency_ms", "sanset_vm_read_latency_ms", "sanset_vm_write_latency_peak_ms", "sanset_vm_write_iops", "sanset_vm_read_iops"}
	names = append(names, vmPeakSeries...) // peaks (worst 20 s of each 5 min) and throughput, arrayview.go
	// The CPU view: usage and the wait for a physical CPU (ready), from Aria or
	// the vcenter source, whichever feeds this VM (collector/vcenter.go vcCover).
	names = append(names, "sanset_vm_cpu_usage_pct", "sanset_vm_cpu_ready_pct")
	// the highest 5-min average per step, arrayview.go
	names = vmChartNames(names, step)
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
	qctx := ctx
	for i, m := range names {
		q := vmSeriesQuery(m, sel, step) // arrayview.go
		loads[i] = func() { res[i], errs[i] = s.Metrics.QueryRange(qctx, q, start, end, step) }
	}
	// The VM's hour-of-week normal over the range (anomaly.go): stored
	// hourly by the collector, so the band is two small reads.
	var normSer [2][]Series
	var normErr [2]error
	id := strconv.Quote(vmKey(r.PathValue("vc"), r.PathValue("name")))
	for i, m := range []string{NormalMetric, NormalStdMetric} {
		q := fmt.Sprintf(`max(%s{kind="vm",id=%s})`, m, id)
		loads = append(loads, func() { normSer[i], normErr[i] = s.Metrics.QueryRange(qctx, q, start, end, step) })
	}
	// A day or less: the 20 s store's samples, where it has them (fine.go).
	var fr *fineRead
	if step == fiveMin && rng <= fineRange {
		var fl []func()
		fl, fr = s.fineLoads(ctx, sel, start, end)
		loads = append(loads, fl...)
	}
	parallel(loads...)
	// VictoriaMetrics keeps answers older than -search.cacheTimestampOffset:
	// one computed before late or refilled samples arrived stays short
	// (a 7-day chart came back empty while 24 h and 30 days had points).
	// A chart answer that is empty, or ends well before its last step, is
	// asked again past the cache, once.
	if errors.Join(errs...) == nil && chartShort(res[:5], start, end, step) {
		qctx = metrics.WithNoCache(ctx)
		parallel(loads[:len(names)]...)
	}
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
	resp := map[string]any{"Range": rng.String(), "Step": step.String(), "Series": out}
	resp["Peaks"] = hasPeaks(out) // false: this Aria keeps no peak values (for this VM), the UI says so
	if fr != nil {
		if pts, err := fr.points(); err != nil {
			resp["FineError"] = "20 s store not readable: " + err.Error() // the 5-minute line stays
		} else if from := mergeFine(out, pts); from > 0 {
			resp["FineFrom"] = from // the first 20 s point: from here the lines are every 20 s
		}
	}
	if err := errors.Join(normErr[0], normErr[1]); err != nil {
		resp["NormalError"] = "normal band not readable: " + err.Error() // the chart still draws, without the band
	}
	writeJSON(w, resp)
}

type listResp[T any] struct {
	Rows  []T
	Total int
}

// notedList is a list served another way than asked, and why: a latency order while the metrics
// database is not answering comes back in name order, so the list still opens.
type notedList[T any] struct {
	Rows  []T
	Total int
	Note  string
}

func noted[T any](rows []T, total int, note string) notedList[T] {
	if rows == nil {
		rows = []T{}
	}
	return notedList[T]{rows, total, note}
}

// metricsDown is a list's metric read that failed (the metrics database not answering): the list can
// still be served in its plain order.
func metricsDown(err error) (string, bool) {
	var he httpErr
	if errors.As(err, &he) && he.code == http.StatusBadGateway {
		return "Latency not readable now, so in name order: " + he.err.Error(), true
	}
	return "", false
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
	// Encode into memory first: an encode error (a NaN or ±Inf float) must be
	// a 500 with a reason, not a 200 with an empty body the UI cannot read.
	b, err := json.Marshal(denil(v))
	if err != nil {
		slog.Error("api: answer cannot be encoded", "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"Error": "answer cannot be encoded: " + err.Error()})
		return
	}
	w.Write(append(b, '\n'))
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
		if f == nil && strings.HasPrefix(p, "assets/") && path.Ext(p) != "" {
			// A page loaded before an upgrade asks for a chunk of the old build:
			// a 404, so the UI reloads itself (main.tsx, vite:preloadError).
			// Before, it got index.html as JavaScript and the page stayed broken.
			h := w.Header()
			h.Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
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
// goodQuery refuses an /api/ request whose query string does not parse: a
// bare "%" typed into the address bar ("?q=100%") or more than Go's 10,000
// parameters. r.URL.Query() drops such a query without a word, so the
// filter was silently gone and the answer was the whole list.
func goodQuery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.RawQuery != "" {
			if _, err := url.ParseQuery(r.URL.RawQuery); err != nil {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("bad query string (%v); encode %% as %%25", err))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func timing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t0 := time.Now()
		logFailures(w, r, t0, func(w http.ResponseWriter) { next.ServeHTTP(w, r) })
		if strings.HasPrefix(r.URL.Path, "/api/") {
			route := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/api/"), "/", 2)[0]
			metrics.Self.GetOrCreateHistogram(fmt.Sprintf(`sanset_api_request_duration_seconds{route=%q}`, route)).UpdateDuration(t0)
		}
	})
}

// vmDetail is t.VM, kept for the snapshot: a VM page asks for it three
// times (the page, its hops, its diagnosis), and hops read it before even
// looking in its own cache. Under load that was ~15% of the API's CPU.
// The answer is shared: callers must not change it.
func (s *Server) vmDetail(t *topology.Snapshot, vc, name string) (*topology.VMDetail, error) {
	d, err := s.vmDetails.get(t, vc+"/"+name, func() (*topology.VMDetail, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return t.VM(ctx, vc, name)
	})
	if err != nil || d == nil {
		return d, err
	}
	c := *d // the cached answer is shared: copy before changing the links
	c.URL, c.HostURL = s.vcenterLink(d.VC, d.URL), s.vcenterLink(d.VC, d.HostURL)
	if slices.ContainsFunc(d.Paths, func(p topology.PathRow) bool { return p.Platform == pmaxPlat }) {
		c.Paths = withSRPs(d.Paths, s.arraySRPs())
	}
	return &c, nil
}
