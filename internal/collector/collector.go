// Package collector is `sanset collector`: while this replica holds the
// Lease it polls every source on its own staggered schedule, writes samples
// to vmagent, re-emits last values, and rebuilds topology.db when the
// kuparashit exports change. It always serves /metrics and /healthz, and
// /topology.db for the API replicas.
package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/brain"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/fingerprint"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources"
	"github.com/peleg2312/sanset/internal/sources/aria"
	"github.com/peleg2312/sanset/internal/sources/kupapi"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/ontaprest"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/sources/vast"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
	"github.com/peleg2312/sanset/internal/topology"
)

// Offsets after each 5-minute boundary (CLAUDE.md load rules).
var offsets = map[string]time.Duration{
	config.TypeAria:       30 * time.Second, // Aria publishes just after the interval
	config.TypeUnisphere:  60 * time.Second, // Unisphere closes its interval a little later
	config.TypePowerFlex:  90 * time.Second, // windowed rates, no history: any free slot
	config.TypeOCP:        120 * time.Second,
	config.TypeUCS:        150 * time.Second,
	config.TypeKuparashit: 180 * time.Second, // hourly, three big downloads
	config.TypeVAST:       45 * time.Second,  // analytics of the closed interval, between Aria and Unisphere
	config.TypeONTAPRest:  210 * time.Second, // counters are cumulative: any free slot
	config.TypeVCenter:    45 * time.Second,  // real-time samples are ready at once; between Aria and Unisphere
}

// mdsSpread is the gap between two MDS switches' cycles.
const mdsSpread = 25 * time.Second

// offset gives each source its place in the interval. The n-th MDS switch
// (in config order) of nMDS runs n*25 s after the boundary; with more switches
// than 25 s slots in the interval (13+ at 5 minutes) the gap shrinks so each
// still has its own slot instead of two sharing one.
func offset(src config.Source, mdsIndex, nMDS int) time.Duration {
	if src.Type == config.TypeMDS {
		spread := mdsSpread
		if iv := src.Interval.Duration; nMDS > 0 && time.Duration(nMDS)*spread > iv {
			spread = iv / time.Duration(nMDS)
		}
		return (time.Duration(mdsIndex) * spread) % src.Interval.Duration
	}
	// Inside the interval: a 60 s PowerFlex with its 90 s slot would otherwise
	// tick at 150 s, 270 s ... (sched.nextTick truncates to the interval and
	// adds the offset), a pull every 2 minutes instead of every minute.
	off := offsets[src.Type] + jitter(src.Name)
	if iv := src.Interval.Duration; iv > 0 {
		off %= iv
	}
	return off
}

// sourceOffsets gives every source its offset. MDS slots follow config order, so
// adding or removing a switch moves the ones after it (their schedules
// restart in the new slot; each job and its state is kept).
func sourceOffsets(srcs []config.Source) map[string]time.Duration {
	out := make(map[string]time.Duration, len(srcs))
	total := 0
	for _, src := range srcs {
		if src.Type == config.TypeMDS {
			total++
		}
	}
	nMDS := 0
	nVC := 0
	for _, src := range srcs {
		out[src.Name] = offset(src, nMDS, total)
		if src.Type == config.TypeMDS {
			nMDS++
		}
		if src.Type == config.TypeVCenter {
			out[src.Name] = vcenterOffset(src, nVC)
			nVC++
		}
	}
	return out
}

// vcSpread is the gap between two vCenter sources' cycles: 14 vCenters
// start 45 s, 50 s ... 110 s after the boundary, each in its own 5-second
// slot (a name hash alone can put two in the same second).
const vcSpread = 5 * time.Second

func vcenterOffset(src config.Source, i int) time.Duration {
	off := offsets[config.TypeVCenter] + time.Duration(i)*vcSpread
	if iv := src.Interval.Duration; iv > 0 {
		off %= iv
	}
	return off
}

// maxJitter spreads sources of one type over a few seconds, so twenty
// PowerFlex gateways or five Unispheres do not all start in the same second.
// It is fixed per source name: a source keeps its place from cycle to cycle,
// so the time between its pulls stays exactly one interval.
const maxJitter = 10 * time.Second

func jitter(name string) time.Duration {
	h := fnv.New32a()
	h.Write([]byte(name))
	return time.Duration(h.Sum32()%uint32(maxJitter/time.Millisecond)) * time.Millisecond
}

// Collector holds what lives across leadership terms.
type Collector struct {
	cfg  *config.Config
	sink metrics.Sink
	lv   *metrics.LastValues
	// fine: the 20 s store (vcenter sources' VM samples at 20 s); nil: off.
	fine *metrics.Fine

	mu      sync.RWMutex
	leading bool
	topoSum string
	// termBuilt: this process built topology.db since it last took the lease.
	// Until then its file may be older than what the API replicas serve.
	termBuilt bool
	holder    func() string // current leader identity; nil without election
	schemaSum string        // checksum schemaVer was read for
	schemaVer int           // schema version of the snapshot on disk

	elector *sched.Elector // nil without election (selfhealth.go)

	srcMu     sync.Mutex
	srcs      []config.Source
	names     map[string]bool   // every configured source, disabled ones too (topology inputs)
	all       []config.Source   // the same as a list (disabled ones too): an unread paused source is unknown, not absent
	siteRules config.SiteRules  // sites and each source's site (topology inputs)
	reload    chan struct{}     // a new source list is waiting (capacity 1)
	active    []string          // names of the running source jobs
	th        config.Thresholds // api.thresholds, live (Settings > Thresholds)

	od ondemand // clients for on-demand reads (ondemand.go)

	live liveMetrics // external VictoriaMetrics and Harvest from Settings (metricslive.go)

	brain *brain.Syncer // the team's Claude Code brain from GitLab (docs/brain.md)

	// vCenter names of the last kuparashit read, which Aria's vCenters are
	// matched to (label vc on every VM sample).
	vcMu      sync.Mutex
	vcNames   []string
	vcTriedAt time.Time
	// vmVCs: lower-case VM name -> kuparashit vCenters with a VM of that
	// name, for Aria VMs whose VCID maps to no vCenter (aria vcfallback.go).
	vmVCs map[string][]string
	// kupHosts: the kuparashit ESXi hosts the Aria HostSystems are matched to.
	kupHosts []aria.KupHost

	fpOnce sync.Once
	fp     *fingerprint.Engine // workload fingerprints (fingerprints.go)
	vcLive vcLive              // vcenter sources, for live reads of one VM (vcenter.go)
	// vcCover: VMs with vCenter numbers; Aria's same numbers are not stored (vcenter.go)
	vcCover vcCover
	// tel: PowerMax 10.5 telemetry streams (telemetry.go); nil when collector.telemetry is off.
	tel *unisphere.Telemetry
}

// ariaHosts returns the kuparashit ESXi hosts (aria hosts.go).
func (c *Collector) ariaHosts() []aria.KupHost {
	c.vcenterNames() // reads the exports once before the first topology job
	c.vcMu.Lock()
	defer c.vcMu.Unlock()
	return c.kupHosts
}

// vmVCsOf returns the kuparashit vCenters that have a VM of this name.
func (c *Collector) vmVCsOf(name string) []string {
	c.vcenterNames() // reads the exports once before the first topology job
	c.vcMu.Lock()
	defer c.vcMu.Unlock()
	return c.vmVCs[strings.ToLower(strings.TrimSpace(name))]
}

func exportVMVCs(ex []*kuparashit.Export) map[string][]string {
	out := map[string][]string{}
	for _, e := range ex {
		for name := range e.VMs {
			k := strings.ToLower(strings.TrimSpace(name))
			if !slices.Contains(out[k], e.VC) {
				out[k] = append(out[k], e.VC)
			}
		}
	}
	return out
}

// vcenterNames are the kuparashit vCenter names. The topology job records
// them on every read; before its first one (start, failover warm-up) they are
// read here, at most every 10 minutes.
func (c *Collector) vcenterNames() []string {
	c.vcMu.Lock()
	defer c.vcMu.Unlock()
	dir := c.kupDir()
	if c.vcNames != nil || dir == "" || time.Since(c.vcTriedAt) < 10*time.Minute {
		return c.vcNames
	}
	c.vcTriedAt = time.Now()
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		slog.Warn("aria: kuparashit vCenter names", "err", err)
		return nil
	}
	ex = sameCaseVC(ex)
	c.vcNames = exportVCs(ex)
	c.vmVCs = exportVMVCs(ex)
	c.kupHosts = aria.HostsFromExports(ex)
	return c.vcNames
}

// ariaVCNames are the vCenter names Aria's VCURL mapping may name: the
// kuparashit ones, plus those of vcenter sources no kuparashit file names
// (the topology carries them under that name; without it their VMs got no
// vc label and their numbers only reached a VM whose name is unique).
func (c *Collector) ariaVCNames() []string {
	names := slices.Clone(c.vcenterNames())
	have := map[string]bool{}
	for _, n := range names {
		have[strings.ToLower(n)] = true
	}
	c.vcLive.mu.RLock()
	var direct []string
	for _, col := range c.vcLive.col {
		if n := col.VC(); n != "" && !have[strings.ToLower(n)] {
			direct = append(direct, n)
		}
	}
	c.vcLive.mu.RUnlock()
	sort.Strings(direct)
	return append(names, slices.Compact(direct)...)
}

// kupDir is the folder of kuparashit export files: collector.kuparashit_dir,
// or <inventory_dir>/kuparashit, where a kuparashit API source writes when
// kuparashit_dir is not set. With both a folder and an API source, the API
// source writes into the folder.
func (c *Collector) kupDir() string {
	if d := c.cfg.Collector.KuparashitDir; d != "" {
		return d
	}
	if d := c.cfg.Collector.InventoryDir; d != "" {
		return filepath.Join(d, "kuparashit")
	}
	return ""
}

// kupStale says whether the export folder has no file newer than interval.
func kupStale(dir string, interval time.Duration, now time.Time) bool {
	m, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, f := range m {
		if st, err := os.Stat(f); err == nil && now.Sub(st.ModTime()) < interval {
			return false
		}
	}
	return true
}

// sameCaseVC gives exports that name one vCenter in different case ("VC-A",
// "vc-a") the name the topology keeps: that of the first file by name
// (topology mergeSameVC). Aria's and the vcenter source's mapping then reach
// the vCenter the pages show. The inputs are not changed.
func sameCaseVC(ex []*kuparashit.Export) []*kuparashit.Export {
	first := map[string]*kuparashit.Export{}
	for _, e := range ex {
		if e.Unread {
			continue
		}
		k := strings.ToLower(e.VC)
		if f := first[k]; f == nil || e.File < f.File {
			first[k] = e
		}
	}
	out := make([]*kuparashit.Export, len(ex))
	for i, e := range ex {
		out[i] = e
		if f := first[strings.ToLower(e.VC)]; !e.Unread && f != nil && f.VC != e.VC {
			cp := *e
			cp.VC = f.VC
			out[i] = &cp
		}
	}
	return out
}

func (c *Collector) setVCNames(ex []*kuparashit.Export) {
	ex = sameCaseVC(ex)
	n, vms := exportVCs(ex), exportVMVCs(ex)
	hosts := aria.HostsFromExports(ex)
	c.vcMu.Lock()
	c.vcNames, c.vmVCs = n, vms
	c.kupHosts = hosts
	c.vcMu.Unlock()
}

func exportVCs(ex []*kuparashit.Export) []string {
	out := make([]string, 0, len(ex))
	for _, e := range ex {
		if !slices.Contains(out, e.VC) {
			out = append(out, e.VC)
		}
	}
	return out
}

// New builds a collector. sink nil means vmagent at cfg.Collector.VMAgentURL.
func New(cfg *config.Config, sink metrics.Sink) (*Collector, error) {
	if sink == nil {
		if cfg.Collector.VMAgentURL == "" {
			return nil, errors.New("collector.vmagent_url is required")
		}
		sink = &metrics.Writer{URL: cfg.Collector.VMAgentURL}
	}
	if d := cfg.Collector.InventoryDir; d != "" {
		// Last good copy of each kuparashit export, so a file broken while
		// the collector restarts still has one (kuparashit.Loader).
		keep := filepath.Join(d, "kuparashit-last-good")
		if err := os.MkdirAll(keep, 0o755); err == nil {
			kuparashit.SetKeepDir(keep)
		} else {
			slog.Warn("kuparashit: no folder for last good copies", "err", err)
		}
	}
	tee := &metrics.Tee{Primary: sink}
	c := &Collector{cfg: cfg, sink: tee, lv: metrics.NewLastValues(cfg.Collector.RefillMax.Duration),
		srcs: config.Enabled(cfg.Sources), names: sourceNames(cfg.Sources), all: cfg.Sources, siteRules: cfg.SiteRules(), th: cfg.API.Thresholds, reload: make(chan struct{}, 1),
		live: liveMetrics{tee: tee, routes: &metrics.Routes{}}}
	c.applyMetrics(cfg)
	c.fine = metrics.NewFine(cfg.Collector.FineWriteURLs) // the 20 s store; nil: off
	if cfg.Collector.Telemetry.On() {
		c.tel = unisphere.NewTelemetry(cfg.Collector.Telemetry.ArrayAttribute)
	}
	api.SetDefChange(cfg.API.DefChange) // definition-changed markers the baselines ignore (api/defchange.go)
	c.brain = brain.NewSyncer(filepath.Join(filepath.Dir(cfg.Collector.TopologyPath), "brain.json"), cfg.Brain)
	// No GitLab token: the access key comes from the session key (brain.Key).
	c.brain.SharedKeyFile = cfg.API.Auth.SessionKeyFile
	return c, nil
}

// Reload takes a new config. Sources apply at once, also mid-term: only
// the changed ones restart. Collector settings (URLs, paths, lease) need a
// restart, so a change there is logged and otherwise ignored.
func (c *Collector) Reload(n *config.Config) {
	c.applyMetrics(n) // live: external VictoriaMetrics and Harvest
	c.brain.SetConfig(n.Brain)
	if !reflect.DeepEqual(n.Collector, c.cfg.Collector) {
		slog.Warn("collector settings changed; they apply after a restart, sources apply now")
	}
	c.srcMu.Lock()
	c.srcs = config.Enabled(n.Sources)
	c.names = sourceNames(n.Sources)
	c.all = n.Sources
	c.siteRules = n.SiteRules()
	c.th = n.API.Thresholds // anomaly and surge jobs: the same limits as the api replicas
	// Definition-changed markers the baselines ignore (api/defchange.go).
	api.SetDefChange(n.API.DefChange)
	c.srcMu.Unlock()
	select {
	case c.reload <- struct{}{}:
	default: // one is already pending; it will read the newest list
	}
}

// directKeep is the source names whose direct vCenter inventory file stays:
// the configured ones minus paused vcenter sources.
func directKeep(names map[string]bool, all []config.Source) map[string]bool {
	if names == nil {
		return nil
	}
	keep := make(map[string]bool, len(names))
	for n := range names {
		keep[n] = true
	}
	for _, s := range all {
		if s.Disabled && s.Type == config.TypeVCenter {
			delete(keep, s.Name)
		}
	}
	return keep
}

func sourceNames(srcs []config.Source) map[string]bool {
	m := make(map[string]bool, len(srcs))
	for _, s := range srcs {
		m[s.Name] = true
	}
	return m
}

// thresholds are the live api.thresholds (config.yaml or the Settings overlay).
func (c *Collector) thresholds() config.Thresholds {
	c.srcMu.Lock()
	defer c.srcMu.Unlock()
	return c.th
}

func (c *Collector) sources() []config.Source {
	c.srcMu.Lock()
	defer c.srcMu.Unlock()
	return c.srcs
}

// Run serves HTTP and, under leader election, runs the source jobs.
func (c *Collector) Run(ctx context.Context) error {
	// A crash between the two renames of a build leaves the checksum of one
	// build beside the file of another: every API replica without a
	// snapshot would download it every 5 s and reject it until the next
	// build (topology_warmup after a restart). Settle it before serving.
	// A file damaged on disk is removed: the topology job then builds at once.
	switch repaired, removed, err := topology.RepairChecksum(c.cfg.Collector.TopologyPath); {
	case err != nil:
		slog.Warn("topology checksum check failed", "err", err)
	case repaired:
		slog.Warn("topology checksum did not match the file (crash during a build); rewritten")
	case removed:
		slog.Warn("saved topology snapshot was damaged; removed, building a new one")
	}
	srv := &http.Server{Addr: c.cfg.Collector.Listen, Handler: c.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
	defer serveUntil(ctx, srv, 5*time.Second)()
	defer c.serveTelemetry(ctx)()
	go c.watchVolume(ctx)

	elect := c.cfg.Collector.Election == nil || *c.cfg.Collector.Election
	if _, err := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount/token"); err != nil && c.cfg.Collector.Election == nil {
		elect = false // not in Kubernetes and not asked for: run as the only collector
	}
	if !elect {
		slog.Warn("leader election off: this process polls every source")
		c.lead(ctx)
		return ctx.Err()
	}
	id, _ := os.Hostname()
	el, err := sched.InCluster("", c.cfg.Collector.LeaseName, id)
	if err != nil {
		return fmt.Errorf("leader election: %w", err)
	}
	el.OnTransition(countTransition(el.Name))
	c.mu.Lock()
	c.holder = el.Holder
	c.elector = el
	c.mu.Unlock()
	el.Run(ctx, c.lead)
	return ctx.Err()
}

// serveUntil serves srv until ctx ends, then shuts it down gracefully. The
// returned wait blocks until the shutdown has finished: Shutdown makes
// ListenAndServe return at once, so a process that exits then cuts the
// requests still in flight (an api's topology.db download, a live read).
// Returning early (an error before ctx ends) shuts the server down too.
func serveUntil(ctx context.Context, srv *http.Server, grace time.Duration) (wait func()) {
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server", "err", err)
		}
	}()
	return func() { stop(); <-done }
}

// lead runs every job until ctx ends (shutdown or lost leadership).
func (c *Collector) lead(ctx context.Context) {
	c.mu.Lock()
	c.termBuilt = false
	c.mu.Unlock()
	// Last values from an earlier term are not this term's observations.
	c.lv.Reset()
	c.setLeading(true)
	defer c.setLeading(false)
	// Runs after every job has stopped (defers run last-in first-out): a
	// standby must not keep exporting its last term's per-source values.
	defer func() {
		c.srcMu.Lock()
		names := c.active
		c.active = nil
		c.srcMu.Unlock()
		for _, n := range names {
			metrics.ForgetInstance(n)
			c.od.drop(n) // a standby answers no live read (one poller per source)
			c.vcLive.drop(n)
		}
		pruneOutcomes(nil) // also the sources that could not start
	}()
	var wg sync.WaitGroup
	start := func(ctx context.Context, name string, interval, offset time.Duration, job sched.Job) {
		wg.Add(1)
		go func() {
			defer logx.Recover("collector:347")
			defer wg.Done()
			br := &sched.Breaker{Threshold: 3, Cooldown: interval, MaxCooldown: 30 * time.Minute}
			sched.Every(ctx, name, interval, offset, br, job)
		}()
	}
	// A source job's breaker exports when it is open, and why (outcome.go).
	startSource := func(ctx context.Context, src config.Source, offset time.Duration, job sched.Job, now bool) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			br := &sched.Breaker{Threshold: 3, Cooldown: src.Interval.Duration, MaxCooldown: 30 * time.Minute, OnChange: breakerState(src.Type, src.Name)}
			sched.EveryFrom(ctx, src.Name, src.Interval.Duration, offset, br, job, now)
		}()
	}
	defer wg.Wait()

	// Source jobs and the gap checker follow config reloads: a changed or
	// removed source stops, a new or changed one starts, the rest keep running
	// with their state (last stored interval, cached ids).
	type running struct {
		src    config.Source
		stamp  string // its password, token and CA files (config.FileStamp)
		off    time.Duration
		gc     *metrics.GapCheck
		cancel context.CancelFunc
		// job is kept across a slot move: its collector state (an MDS
		// switch's hourly inventory and 6-hour optics/health times) too.
		// It is the job before tracked(): a kept job is wrapped once more
		// each move otherwise (wrappers stack).
		job sched.Job
	}
	jobs := map[string]*running{}
	gapMem := &metrics.GapMemory{} // survives reloads: a hole asked for once is not asked again
	var stopGaps context.CancelFunc = func() {}
	gapsOn := false
	fixed := map[string]bool{} // restarted after a change while failing: run at once
	apply := func(srcs []config.Source) {
		changed := !gapsOn // the first apply starts the gap checker
		want := map[string]config.Source{}
		for _, src := range srcs {
			want[src.Name] = src
		}
		for name, r := range jobs {
			w, ok := want[name]
			reason := ""
			switch {
			case !ok:
				reason = "removed"
			case !reflect.DeepEqual(w, r.src):
				reason = "changed"
			case config.FileStamp(w) != r.stamp:
				// A rotated Secret or CA: clients read the CA (and some the
				// password) when built, so build them again.
				reason = "password, token or CA file changed"
			}
			if reason == "" {
				continue
			}
			if ok && reason != "removed" && reason != "changed" {
				// Only a file changed (rotated Secret, new CA). If the source
				// cannot be built from it (CA missing or not a certificate, a
				// half-written Secret), the running job still works: keep it
				// and say why, instead of stopping a working source until
				// someone fixes the file. The next change of the files tries
				// again (apply runs when their stamp changes).
				if _, _, err := c.sourceJob(w); err != nil {
					slog.Error("source kept running on its old password or CA: the changed file cannot be used", "source", name, "err", err)
					continue
				}
			}
			r.cancel()
			delete(jobs, name)
			changed = true
			if ok {
				clearRunning(w.Type, name) // a cycle stopped by the change never clears its own mark
			}
			if ok && hasOutcome(w.Type, name) {
				fixed[name] = true // someone changed a failing source: show the result now
			}
			c.od.drop(name) // live reads stop with the job (a changed one sets its new client)
			c.vcLive.drop(name)
			if !ok {
				c.lv.DropInstance(name)      // a removed source's values stop now
				metrics.ForgetInstance(name) // and its pull metrics leave /metrics
			}
			slog.Info("source stopped", "source", name, "reason", reason)
		}
		keep := map[string]bool{}
		for n := range want {
			keep[n] = true
		}
		pruneOutcomes(keep) // a removed source that never started has no job to stop
		offs := sourceOffsets(srcs)
		for _, src := range srcs {
			off := offs[src.Name]
			var kept *running
			if r, ok := jobs[src.Name]; ok {
				if r.off == off {
					continue
				}
				// An MDS switch added or removed before this one moved its
				// slot: restart its schedule there, so no two switches share
				// a slot. The job itself (client, session, inventory and
				// optics/health times) is kept: before, every later switch
				// re-read everything after one switch was added. A cycle
				// still running ends with the cancel (sched.Exclusive keeps
				// the two from overlapping).
				r.cancel()
				delete(jobs, src.Name)
				changed = true
				clearRunning(src.Type, src.Name) // the cancelled cycle leaves its mark otherwise
				kept = r
				slog.Info("source moved to a new slot", "source", src.Name, "offset", off, "kept_state", r.job != nil)
			}
			stamp := config.FileStamp(src)
			var job sched.Job
			var gc *metrics.GapCheck
			var err error
			if kept != nil && kept.job != nil {
				job, gc, stamp = kept.job, kept.gc, kept.stamp
			} else {
				job, gc, err = c.sourceJob(src)
			}
			if err != nil {
				// Tried again on the next reload: a password or CA file
				// that appears later (Secret mounted late) is one.
				// Shown on the Sources page (otherwise it stays "no pull
				// recorded yet" with no reason).
				slog.Error("source disabled", "source", src.Name, "err", err)
				setOutcome(src.Type, src.Name, &configErr{err}, time.Now())
				continue
			}
			// It could not start before and can now (Secret mounted, CA fixed): run at once.
			now := fixed[src.Name] || hasConfigOutcome(src.Type, src.Name)
			delete(fixed, src.Name)
			clearConfigOutcome(src.Type, src.Name)
			rawJob := job
			job = tracked(src.Type, src.Name, job)
			jctx, cancel := context.WithCancel(ctx)
			jobs[src.Name] = &running{src: src, stamp: stamp, off: off, gc: gc, cancel: cancel, job: rawJob}
			changed = true
			startSource(jctx, src, off, job, now)
			if !now && src.Type == config.TypeKuparashit && kupStale(c.kupDir(), src.Interval.Duration, time.Now()) {
				// The topology needs the files: on an hourly grid a fresh
				// install or a long-down collector would wait up to an hour.
				wg.Add(1)
				go func() {
					defer logx.Recover("collector:431")
					defer wg.Done()
					cctx, cancel := context.WithTimeout(jctx, src.Deadline())
					defer cancel()
					if err := job(cctx, time.Now()); err != nil && jctx.Err() == nil {
						slog.Error("kuparashit: first fetch failed", "source", src.Name, "err", err)
					}
				}()
			}
		}
		names := make([]string, 0, len(jobs))
		for n := range jobs {
			names = append(names, n)
		}
		sort.Strings(names)
		c.srcMu.Lock()
		c.active = names
		c.srcMu.Unlock()
		// No-gap rule 5: compare stored samples with what each source should have written.
		// Restarted only when a source job did (its refill hook is new): an
		// unrelated reload (a threshold saved) does not cut a running check short.
		if !changed {
			return
		}
		gapsOn = true
		stopGaps()
		stopGaps = func() {}
		var checks []metrics.GapCheck
		for _, src := range srcs {
			if r, ok := jobs[src.Name]; ok && r.gc != nil {
				checks = append(checks, *r.gc)
			}
		}
		if u := c.cfg.Collector.VMAuthURL; u != "" && len(checks) > 0 {
			q, err := metrics.NewVMClient(u, c.cfg.Collector.Metrics)
			if err != nil {
				slog.Error("gap checker off", "err", err)
				q = &metrics.VMClient{URL: u} // still try without credentials
			}
			gq := *q // its own copy: the insights and anomaly jobs keep the cache
			gq.NoCache = true
			gq.Replica = c.replicas(ctx, q)
			g := &metrics.GapChecker{Q: &gq, Checks: checks, Lookback: c.cfg.Collector.RefillMax.Duration, Mem: gapMem}
			gctx, cancel := context.WithCancel(ctx)
			stopGaps = cancel
			start(gctx, "gap-checker", 5*time.Minute, 4*time.Minute, func(ctx context.Context, now time.Time) error {
				for _, r := range g.Run(ctx, now) {
					if r.Err != nil {
						return r.Err
					}
				}
				return nil
			})
		} else if u == "" {
			slog.Warn("gap checker off: set collector.vmauth_url")
		}
	}
	apply(c.sources())

	if dir := c.kupDir(); dir != "" {
		tj := c.topologyJob(dir, c.cfg.Collector.InventoryDir)
		start(ctx, "topology", 30*time.Second, 0, func(ctx context.Context, now time.Time) error {
			err := tj(ctx, now)
			// 1 while builds fail (full disk, unreadable inventory): the API
			// keeps serving the last good snapshot, which then grows old
			// without any other sign (SansetTopologyBuildFailing).
			if err == nil || errors.Is(ctx.Err(), context.Canceled) {
				metrics.Gauge("sanset_topology_build_failing", 0)
			} else {
				metrics.Gauge("sanset_topology_build_failing", 1)
			}
			return err
		})
	}
	if u := c.cfg.Collector.VMAuthURL; u != "" {
		q, err := metrics.NewVMClient(u, c.cfg.Collector.Metrics)
		if err != nil {
			slog.Error("insights", "err", err)
			q = &metrics.VMClient{URL: u}
		}
		q.Routes = c.live.routes // Harvest reads go to Harvest's own database when one is set
		q.Replica = c.replicas(ctx, q)
		start(ctx, "insights", 15*time.Minute, 7*time.Minute, c.insightsJob(q))
		start(ctx, "anomaly", 5*time.Minute, 4*time.Minute, c.anomalyJob(q))
		start(ctx, "capacity-surge", time.Hour, 9*time.Minute, c.surgeJob(q))
		if !c.cfg.Collector.Fingerprints.Off {
			start(ctx, "fingerprints", 15*time.Minute, 6*time.Minute, c.fingerprintJob(q))
		}
		// NetApp inventory: Harvest's LUN and volume labels, hourly, for the topology.
		// It also runs once at start: on the hourly grid alone, a fresh install
		// would show no NetApp for up to an hour.
		// The run at start and the hourly tick (at :00) must not overlap:
		// both read Harvest and save the same file.
		oj := sched.Recover(sched.Exclusive("ontap-inventory", ontapJob(q, c.cfg.Collector.InventoryDir)))
		wg.Add(1)
		go func() {
			defer logx.Recover("collector:517")
			defer wg.Done()
			if err := oj(ctx, time.Now()); err != nil {
				slog.Warn("ontap-inventory at start", "err", err)
			}
		}()
		start(ctx, "ontap-inventory", time.Hour, 0, oj)
		start(ctx, "ontap-inventory-recheck", 10*time.Minute, 5*time.Minute, ontapRecheck(oj))
		// ONTAP EMS events (Harvest's EMS collector, docs/ems.md): one bounded
		// read of the database every 15 minutes, saved for the change history.
		start(ctx, "ontap-ems", 15*time.Minute, 2*time.Minute, emsJob(q, c.cfg.Collector.InventoryDir))
	}
	start(ctx, "harvest-exporters", time.Minute, 15*time.Second, c.harvestScrapeJob(exporterClient))
	// The team brain from GitLab: its own timer (brain.every) and Sync now.
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.brain.Run(ctx)
	}()
	// Self metrics (pull, last success, gaps, leader) reach the built-in
	// VictoriaMetrics through vmagent's scrape; an external one set on the
	// Settings screen gets them from here, once a minute, from the leader only.
	start(ctx, "self-metrics-extra", time.Minute, 20*time.Second, func(ctx context.Context, now time.Time) error {
		if c.live.tee.Extra() != "" {
			c.live.tee.WriteExtra(metrics.SelfSamples(now))
		}
		return nil
	})
	// Heartbeat: one sample a minute to every replica (vmagent writes both). A
	// replica that went read-only (disk below minFreeDiskSpace) stops getting
	// it; ReplicaPicker and the SansetMetricsBehind alert read that.
	start(ctx, "heartbeat", time.Minute, 10*time.Second, func(ctx context.Context, now time.Time) error {
		return c.sink.Write(ctx, []metrics.Sample{metrics.NewSample(metrics.HeartbeatMetric, float64(now.Unix()), now)})
	})
	reemit := c.cfg.Collector.Reemit.Duration
	start(ctx, "reemit", reemit, reemit/2, func(ctx context.Context, now time.Time) error {
		// In batches of the writer's size: the whole re-emit as one slice
		// was ~150 MB at the 5-minute mark, when the source cycles peak.
		n, err := c.lv.ReemitEach(now, reemit, reemitBatch, func(s []metrics.Sample) error {
			return c.sink.Write(ctx, s)
		})
		metrics.Gauge("sanset_reemit_series", float64(n))
		return err
	})
	for { // until leadership or the process ends; then the deferred Wait drains every job
		select {
		case <-ctx.Done():
			return
		case <-c.reload:
			apply(c.sources())
		}
	}
}

// reemitBatch is the re-emit's batch (the metrics writer's request size).
const reemitBatch = 50000

// gapMetric is the metric each source writes for every object every cycle;
// the gap checker counts its series per bucket. Inventory-only sources have none.
var gapMetric = map[string]string{
	config.TypeAria:      "sanset_vm_read_latency_ms",
	config.TypeUnisphere: "sanset_powermax_storage_group_host_ios",
	config.TypeMDS:       "sanset_mds_port_rx_bytes_total",
	config.TypePowerFlex: "sanset_powerflex_volume_read_iops",
	config.TypeVCenter:   "sanset_vm_read_latency_ms",
	config.TypeVAST:      "sanset_vast_cluster_read_iops",
}

func (c *Collector) sourceJob(src config.Source) (sched.Job, *metrics.GapCheck, error) {
	gc := &metrics.GapCheck{Source: src.Type, Instance: src.Name, Metric: gapMetric[src.Type]}
	if src.Type == config.TypeAria {
		gc.By = "aria_id" // a VM gaining its vc label is one object, not two
	}
	if src.Type == config.TypeVCenter {
		gc.By = "moid"
	}
	if gc.Metric == "" {
		gc = nil
	}
	job, refill, err := c.sourceCycle(src)
	if job != nil {
		// Exclusive: a kuparashit first fetch at start runs next to the
		// scheduled tick; the two must not download and write at once.
		job = sched.Exclusive(src.Name, panicked(src, sched.Recover(c.driftWatch(src, job))))
	}
	if gc != nil {
		gc.Refill = refill
	}
	return job, gc, err
}

// panicked reports a source cycle that panicked (sched.Recover): a source
// problem with the panic's text, and a failed pull, so the Sources page and
// sanset_pull_failures_total show it. The error goes on to the breaker.
func panicked(src config.Source, job sched.Job) sched.Job {
	return func(ctx context.Context, now time.Time) error {
		err := job(ctx, now)
		var pe *sched.PanicError
		if errors.As(err, &pe) && !errors.Is(ctx.Err(), context.Canceled) { // sched.Every logs the stack
			sources.Problem(src.Type, src.Name, "cycle_panic", fmt.Sprintf("the cycle stopped on an answer SANset cannot read (%v); nothing stored this cycle", pe.Value))
			metrics.RecordPull(metrics.PullResult{Source: src.Type, Instance: src.Name, Interval: src.Interval.Duration})
		}
		return err
	}
}

// seeder returns a func, called at the start of each cycle, that on a new
// collector (a restart, or this replica just became leader) reads the newest
// stored sample of the source from the metrics store once and hands it to
// seed. Then the first cycle pulls the failover hole itself (within
// collector.refill_max) instead of the gap checker finding it 10-15 minutes
// later. Without collector.vmauth_url, or when the store does not answer, it
// tries again next cycle (one query) and meanwhile the collector behaves as
// before. Used from the job's goroutine only.
func (c *Collector) seeder(src config.Source, seed func(map[string]time.Time), by string) func(context.Context, time.Time) {
	metric := gapMetric[src.Type]
	u := c.cfg.Collector.VMAuthURL
	if metric == "" || u == "" {
		return func(context.Context, time.Time) {}
	}
	done, tries := false, 0
	return func(ctx context.Context, now time.Time) {
		if done || tries >= 6 { // a store that never answers is the gap checker's to report
			return
		}
		tries++
		q, err := metrics.NewVMClient(u, c.cfg.Collector.Metrics)
		if err != nil {
			q = &metrics.VMClient{URL: u}
		}
		q.NoCache = true
		look := c.cfg.Collector.RefillMax.Duration
		if look <= 0 {
			look = 24 * time.Hour
		}
		m, err := metrics.LastSampleTimes(ctx, q, metric, src.Name, by, look, now)
		if err != nil {
			slog.Warn("last stored sample not read; the gap checker will find any hole", "source", src.Name, "err", err)
			return
		}
		done = true
		if len(m) > 0 {
			seed(m)
			slog.Info("collector took over: refilling from the last stored sample", "source", src.Name, "series_groups", len(m))
		}
	}
}

// sourceCycle builds a source's job and, where the source keeps history, its refill hook.
func (c *Collector) sourceCycle(src config.Source) (sched.Job, func(time.Time), error) {
	switch src.Type {
	case config.TypeVCenter:
		return c.vcenterCycle(src)
	case config.TypeAria:
		cl, err := aria.New(src, nil)
		if err != nil {
			return nil, nil, err
		}
		col := aria.NewCollector(cl)
		col.VCNames = c.ariaVCNames
		col.VMVCs = c.vmVCsOf
		col.Hosts = c.ariaHosts
		col.MaxRefill = c.cfg.Collector.RefillMax.Duration
		seed := c.seeder(src, func(m map[string]time.Time) { col.SeedLastEnd(m[""]) }, "")
		return func(ctx context.Context, now time.Time) error {
			seed(ctx, now)
			r, err := col.Cycle(ctx, now)
			sampleAge(r.Pull, r.Newest)
			r.Samples = c.vcCover.filter(r.Samples, time.Now()) // vCenter's own numbers win where present
			return c.store(ctx, r.Samples, r.State, r.Pull, err, r.Commit)
		}, col.RefillFrom, nil
	case config.TypeUnisphere:
		cl, err := unisphere.New(src, nil)
		if err != nil {
			return nil, nil, err
		}
		col := unisphere.NewCollector(cl)
		col.Tel = c.tel // nil without a receiver: every array polled
		c.od.setPMax(src.Name, cl, col.Serves)
		col.Dir = c.cfg.Collector.InventoryDir // devices and storage groups for the topology
		seed := c.seeder(src, col.SeedLastEnd, "array")
		return func(ctx context.Context, now time.Time) error {
			seed(ctx, now)
			r, err := col.Cycle(ctx, now)
			sampleAge(r.Pull, r.Newest)
			return c.store(ctx, r.Samples, r.State, r.Pull, err, r.Commit)
		}, col.RefillFrom, nil
	case config.TypePowerFlex:
		cl, err := powerflex.New(src, nil)
		if err != nil {
			return nil, nil, err
		}
		col := powerflex.NewCollector(cl, c.cfg.Collector.InventoryDir)
		return func(ctx context.Context, now time.Time) error {
			r, err := col.Cycle(ctx, now)
			return c.store(ctx, r.Samples, r.State, r.Pull, err, nil)
		}, nil, nil
	case config.TypeVAST:
		cl, err := vast.New(src, nil)
		if err != nil {
			return nil, nil, err
		}
		col := vast.NewCollector(cl, c.cfg.Collector.InventoryDir)
		col.MaxRefill = c.cfg.Collector.RefillMax.Duration
		seed := c.seeder(src, col.SeedLastEnd, "")
		return func(ctx context.Context, now time.Time) error {
			seed(ctx, now)
			r, err := col.Cycle(ctx, now)
			sampleAge(r.Pull, r.Newest)
			return c.store(ctx, r.Samples, r.State, r.Pull, err, nil)
		}, col.RefillFrom, nil
	case config.TypeUCS:
		cl, err := ucs.New(src, nil)
		if err != nil {
			return nil, nil, err
		}
		col := ucs.NewCollector(cl, c.cfg.Collector.InventoryDir)
		return func(ctx context.Context, now time.Time) error {
			r, err := col.Cycle(ctx, now)
			r.Pull.Progress = failedProgress(r.Pull.Progress, err)
			return c.store(ctx, nil, r.State, r.Pull, err, nil)
		}, nil, nil
	case config.TypeOCP:
		cl, err := ocp.New(src, nil)
		if err != nil {
			return nil, nil, err
		}
		col := ocp.NewCollector(cl, c.cfg.Collector.InventoryDir)
		return func(ctx context.Context, now time.Time) error {
			r, err := col.Cycle(ctx, now)
			r.Pull.Progress = failedProgress(r.Pull.Progress, err)
			// PVC fullness is read every 15 minutes: re-emitted until the next read.
			return c.store(ctx, nil, append(append(r.State, r.Perf...), r.NodeLat...), r.Pull, err, func() {
				c.lv.ObserveStateFor(r.Perf, 3*ocp.PVCStatsEvery)
			})
		}, nil, nil
	case config.TypeKuparashit:
		cl, err := kupapi.New(src, nil)
		if err != nil {
			return nil, nil, err
		}
		// The files land where the topology job reads; it sees the changed
		// hashes on its next tick (30 s) and rebuilds.
		col := kupapi.NewCollector(cl, c.kupDir())
		return func(ctx context.Context, now time.Time) error {
			r, err := col.Cycle(ctx, now)
			if r.Changed {
				slog.Info("kuparashit: export files updated", "instance", src.Name, "written", len(r.Sync.Written), "removed", len(r.Sync.Removed), "kept_absent", len(r.Sync.Kept))
			}
			return c.store(ctx, nil, r.State, r.Pull, err, nil)
		}, nil, nil
	case config.TypeONTAPRest:
		// The address may be a cluster, a Unified Manager, a Console agent
		// or a Harvest exporter: found on the first cycle (ontaprest.Auto).
		col := ontaprest.NewAuto(src, nil)
		return func(ctx context.Context, now time.Time) error {
			r, err := col.Cycle(ctx, now)
			sampleAge(r.Pull, r.Newest)
			return c.store(ctx, r.Samples, r.State, r.Pull, err, nil)
		}, nil, nil
	case config.TypeMDS:
		cl, err := mds.New(src, nil)
		if err != nil {
			return nil, nil, err
		}
		c.od.setMDS(src.Name, cl)
		// A changed inventory is saved to InventoryDir; the topology job picks it up.
		col := mds.NewCollector(cl, c.cfg.Collector.InventoryDir)
		return func(ctx context.Context, now time.Time) error {
			r, err := col.Cycle(ctx, now)
			return c.store(ctx, r.Samples, r.State, r.Pull, err, nil)
		}, nil, nil
	}
	return nil, nil, fmt.Errorf("unknown type %q", src.Type)
}

// sinkTimeout bounds one write to vmagent. The write does not use the
// cycle's deadline: a cycle that used its time on the source still stores
// what it got.
const sinkTimeout = 30 * time.Second

// sinkTimeoutFor gives a big write more time: 30 s for up to 250k samples,
// 15 s more per further 250k, at most 2 minutes. An Aria refill cycle of an
// 18k-VM instance writes ~1M samples; under a fixed 30 s it failed whenever
// the sink took in less than ~35k samples/s (twice-the-site test with a busy
// VictoriaMetrics), and since a failed write asks the same window again, the
// refill never got through.
func sinkTimeoutFor(n int) time.Duration {
	const step = 250_000
	extra := time.Duration(max(n-1, 0)/step) * 15 * time.Second
	return min(sinkTimeout+extra, 2*time.Minute)
}

// store writes whatever a cycle produced, even a partial one, then records
// pull metrics. commit (may be nil) moves the source's window forward and
// runs only after a good write, so a failed write asks for the same data
// again. A write error is vmagent's problem, not the source's: it is logged
// and counted (sanset_sink_errors_total) but never fed to the source breaker.
// The returned error is the cycle's, marked partial when the cycle made
// progress (see breakerErr).
func (c *Collector) store(ctx context.Context, perf, state []metrics.Sample, pull metrics.PullResult, cycleErr error, commit func()) error {
	all := append(append([]metrics.Sample{}, perf...), state...)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sinkTimeoutFor(len(all)))
	werr := c.sink.Write(wctx, all)
	cancel()
	// A job stopped while it wrote (source removed or changed, leadership
	// lost) keeps nothing for re-emit: apply already dropped a removed
	// source's last values (DropInstance), and observing them now put them
	// back, re-emitted as current for another 15 minutes (state) or until
	// refill_max (performance) for a source that is gone.
	stopped := errors.Is(ctx.Err(), context.Canceled)
	if werr == nil && !stopped {
		c.lv.Observe(perf, false)
		c.lv.ObserveStateFor(state, c.stateTTL(pull.Instance))
		if commit != nil {
			commit()
		}
	} else if werr != nil {
		metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_sink_errors_total{source=%q,instance=%q}`, pull.Source, pull.Instance)).Inc()
		slog.Error("sink write failed; the window is asked again next cycle", "source", pull.Source, "instance", pull.Instance, "samples", len(all), "err", werr)
	}
	// A job stopped mid-cycle (source removed or changed, leadership lost)
	// records nothing: its metrics were just dropped (ForgetInstance) and must
	// not come back frozen. A cycle that only ran out of time still records.
	// What the cycle missed although it read (pods refused, PVC fullness
	// not read, a switch's inventory kept from 3 h ago) and the source's own
	// words for a failure (pull.Reason) go to the one "why" of the Sources
	// page (outcome.go): a clean cycle with a Warn or Reason is partial,
	// which never opens the breaker.
	if cycleErr == nil {
		if w := joinWords(pull.Warn, pull.Reason); w != "" {
			cycleErr = sched.Partial(errors.New(w))
		}
	} else if pull.Reason != "" {
		cycleErr = &reasonErr{reason: pull.Reason, err: cycleErr}
	}
	if werr != nil && (pull.OK || pull.Partial) {
		// The numbers were pulled but not stored: not a success. Half
		// working (partial 1, a reason), the last success does not move, but
		// the source itself answered, so the breaker is not told (be below).
		pull.OK, pull.Partial, pull.WriteFailed = false, true, true
		msg := "metrics write failed: " + httpx.ErrDetail(werr)
		if cycleErr != nil {
			msg += "; " + cycleErr.Error()
		}
		cycleErr = sched.Partial(errors.New(msg))
	}
	be := breakerErr(cycleErr, pull.Progress)
	if !stopped {
		if pull.Interval == 0 {
			pull.Interval = c.sourceInterval(pull.Instance)
		}
		// A cycle that brought data despite an error (one array of a
		// Unisphere down) is partial: its data is fresh, so it is not
		// "never succeeded"; outcome.go keeps why for the Sources page.
		if !pull.OK && cycleErr != nil && sched.IsPartial(be) {
			pull.Partial = true
		}
		metrics.RecordPull(pull)
		metrics.NoteSourceLast(pull, time.Now())
	}
	return be
}

// stateTTL is how long a source's state values are re-emitted after their
// last observation: 3 of its intervals, at least the LastValues default.
func (c *Collector) stateTTL(instance string) time.Duration {
	return max(c.lv.StateTTL, 3*c.sourceInterval(instance))
}

// sourceInterval is the configured interval of the named source, or 0.
func (c *Collector) sourceInterval(instance string) time.Duration {
	for _, src := range c.sources() {
		if src.Name == instance {
			return src.Interval.Duration
		}
	}
	return 0
}

// breakerErr decides how a cycle error counts for the source breaker. A
// cycle that made progress (some arrays, categories, batches or objects
// came back) is partial: it does not open the breaker. No progress, or an
// auth refusal anywhere, counts as a real failure.
func breakerErr(err error, progress float64) error {
	if err == nil || sched.IsPartial(err) {
		return err
	}
	var se *httpx.StatusError
	if errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
		return err
	}
	if progress > 0 {
		return sched.Partial(err)
	}
	return err
}

// failedProgress: the UCS and OpenShift cycles start at progress 1 and do
// not lower it when their read fails (sign-in refused, cluster down). A
// failed read made no progress: with 1 the error counted as partial, so the
// breaker never opened, the Sources page said "partly failed" and
// sanset_pull_progress_ratio said 100%.
func failedProgress(p float64, err error) float64 {
	if err != nil && !sched.IsPartial(err) {
		return 0
	}
	return p
}

// sampleAge exports how far behind our clock the source's newest sample is.
// Normal is the source's publishing lag (Aria ~5-6 min, Unisphere one
// interval); far more means the source is behind, negative means its clock
// is ahead of ours. Named "age", not "clock skew": the normal lag is not a
// clock problem.
func sampleAge(p metrics.PullResult, newest time.Time) {
	if newest.IsZero() {
		return
	}
	metrics.Gauge(fmt.Sprintf(`sanset_source_newest_sample_age_seconds{source=%q,instance=%q}`, p.Source, p.Instance), time.Since(newest).Seconds())
}

// topologyJob rebuilds topology.db when any kuparashit export or saved
// switch inventory changed. After the first build it waits at least
// TopologyGap between builds: switch, UCS and array inventories arrive
// staggered over several minutes, and one build that takes them all in
// costs the API replicas one download instead of a dozen.
func (c *Collector) topologyJob(dir, invDir string) sched.Job {
	var lastKey string
	var lastBuild, first time.Time
	hadEx := false // this process has seen kuparashit exports
	var diskChecked, diskIntact bool
	gap := c.cfg.Collector.TopologyGap.Duration
	warm := c.cfg.Collector.TopologyWarmup.Duration
	return func(ctx context.Context, now time.Time) error {
		if lastKey != "" && now.Sub(lastBuild) < gap {
			return nil
		}
		// After a failover the new leader's saved inventories are as old as
		// its last term. Building at once would replace the API's snapshot
		// with an older, thinner one, so wait for one source cycle first.
		// A fresh install (no topology.db yet) builds at once.
		if first.IsZero() {
			first = now
		}
		// A file of another schema (after an upgrade) or a corrupt one is no
		// snapshot to keep: build at once.
		if lastKey == "" && now.Sub(first) < warm {
			if v, err := topology.FileSchema(c.cfg.Collector.TopologyPath); err == nil && v == topology.SchemaVersion {
				// Its checksum file must match too (checked once): a pair left
				// by a crash fails every API download until the next build.
				if !diskChecked {
					diskChecked, diskIntact = true, topology.SnapshotIntact(c.cfg.Collector.TopologyPath)
					if !diskIntact {
						slog.Warn("topology: the snapshot on disk does not match its checksum file, building a new one")
					}
				}
				if diskIntact {
					return nil
				}
			}
		}
		c.srcMu.Lock()
		vcKeep := directKeep(c.names, c.all)
		c.srcMu.Unlock()
		if vcKeep != nil && dir != "" {
			// A removed or paused vcenter source's inventory file leaves: a
			// paused vCenter must not keep feeding the topology (site
			// 2026-12-13); it writes the file again after it is resumed.
			vcenter.Prune(dir, vcKeep)
		}
		ex, err := kuparashit.LoadDir(dir)
		if err != nil {
			return err
		}
		if len(ex) > 0 {
			c.setVCNames(ex)
		}
		in, err := topology.LoadInputs(invDir)
		if err != nil {
			return err
		}
		// Only configured sources (a paused one keeps its last inventory): a
		// removed one's saved files stay on disk but leave the topology.
		c.srcMu.Lock()
		configured := c.names
		allSrcs := c.all
		rules := c.siteRules
		c.srcMu.Unlock()
		in = in.Only(configured)
		in.Sites = rules
		for _, s := range c.sources() { // the source of every vCenter, for its site
			if s.Type == config.TypeKuparashit && in.VCSource == "" {
				in.VCSource = s.Name
			}
		}
		in.MinQueueDepth = c.cfg.Collector.MinQueueDepth
		in.PortMonitor = c.cfg.Collector.PortMonitor
		in.VSphere = topology.VSphereLimitsFrom(c.cfg.Collector.VSphere)
		expectSources(&in, allSrcs)
		key := in.Key()
		for _, e := range ex {
			key += e.VC + ":" + e.Hash + ";"
		}
		if key == lastKey {
			return nil // diff only: nothing changed
		}
		if len(ex) > 0 {
			hadEx = true
		} else if !c.buildWithoutExports(hadEx, in, now.Sub(first)) {
			return nil // wait for the kuparashit exports
		}
		// The job ticks every 30 s, so its cycle deadline is 18 s; a full
		// build of the site's estate takes longer than that (about 23 s in
		// sansim on 4 cores). Build on its own budget, still stopped when
		// the collector stops or loses the lease.
		bctx, cancel := buildContext(ctx, topologyBuildTimeout)
		st, err := topology.Build(bctx, c.cfg.Collector.TopologyPath, ex, in)
		cancel()
		if err != nil {
			return fmt.Errorf("topology build: %w", err)
		}
		lastKey, lastBuild = key, now
		c.mu.Lock()
		c.topoSum = st.SHA256
		c.termBuilt = true
		c.mu.Unlock()
		slog.Info("topology rebuilt", "vcenters", st.VCenters, "vms", st.VMs, "luns", st.LUNs, "switches", st.Switches, "logins", st.Logins, "zones", st.Zones, "powerflex_volumes", st.PFVolumes, "powerflex_matched", st.PFMatched, "ocp_pvs", st.PVs, "ocp_pvs_matched", st.PVsMatched, "ucs_vhbas", st.VHBAs, "issues", st.Issues, "changes", st.Changes, "changes_took", st.ChangesTook, "took", st.Duration)
		state := []metrics.Sample{}
		for name, v := range map[string]int{"vcenters": st.VCenters, "hosts": st.Hosts, "vms": st.VMs, "datastores": st.Datastores, "luns": st.LUNs, "issues": st.Issues, "switches": st.Switches, "fabric_logins": st.Logins, "zones": st.Zones, "powerflex_volumes": st.PFVolumes, "ocp_pvs": st.PVs} {
			state = append(state, metrics.NewSample("sanset_topology_objects", float64(v), now, metrics.L("kind", name)))
		}
		err = c.store(ctx, nil, state, metrics.PullResult{Source: "kuparashit", Instance: dir, Duration: st.Duration, Objects: st.VMs + st.Hosts + st.LUNs, Progress: 1, OK: true,
			Interval: exportsInterval}, nil, nil)
		// The counts change only with a rebuild: keep them for the whole re-emit reach.
		c.lv.ObserveStateFor(state, c.cfg.Collector.RefillMax.Duration)
		return err
	}
}

// exportsInterval stands for the interval of the kuparashit export files,
// which rebuild only when they change: 3 of them (8 hours) without a
// rebuild is stale, as on the Sources page ("on change").
const exportsInterval = 8 * time.Hour / 3

// inventoryWait bounds how long a topology without kuparashit waits for the
// first source inventory: sources that never answer still get an (empty) topology.
const inventoryWait = 10 * time.Minute

// buildWithoutExports says whether the topology may be built with no
// kuparashit exports: a site without kuparashit (PowerMax, switches or
// OpenShift only) or a fresh install with no source at all still gets a
// topology, so the UI shows what is there instead of "No topology yet".
// It waits instead when sources are configured but none has saved an
// inventory yet, when a kuparashit API source is configured (its first
// download is on the way; up to inventoryWait: a kuparashit that does not
// answer on install day must not keep the UI, and so Settings > Sources where
// it is fixed, from ever opening), when this process has read exports before
// (an emptied folder is a hiccup, not a site without VMware), and when the
// saved topology has vCenters (same, across a restart).
func (c *Collector) buildWithoutExports(hadEx bool, in topology.Inputs, waited time.Duration) bool {
	if hadEx {
		return false
	}
	invSources := false // a source that saves an inventory (Aria saves none)
	for _, s := range c.sources() {
		switch s.Type {
		case config.TypeKuparashit:
			if waited < inventoryWait {
				return false
			}
		case config.TypeUnisphere, config.TypeMDS, config.TypeUCS, config.TypePowerFlex, config.TypeOCP, config.TypeVAST:
			invSources = true
		}
	}
	// Inventory sources configured but none has saved one yet: wait for the
	// first (up to inventoryWait), or the first build is empty and the next
	// one waits topology_gap.
	if invSources && waited < inventoryWait && len(in.Fabric)+len(in.PowerFlex)+len(in.OpenShift)+len(in.UCS)+len(in.PowerMax)+len(in.VAST) == 0 && in.ONTAP == nil {
		return false
	}
	n, err := topology.FileVCenters(c.cfg.Collector.TopologyPath)
	return err != nil || n == 0
}

func (c *Collector) setLeading(v bool) {
	c.mu.Lock()
	c.leading = v
	c.mu.Unlock()
	metrics.Gauge("sanset_collector_leader", map[bool]float64{true: 1, false: 0}[v])
}

// Handler serves /metrics, /healthz and /topology.db.
func (c *Collector) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		metrics.WritePrometheus(w)
	})
	// What the leader knows about each source's last cycle, from memory: the
	// api reads it when the metrics store cannot be read (sources.go).
	mux.HandleFunc("GET /status/sources", func(w http.ResponseWriter, r *http.Request) {
		if p := c.leaderProxy(r); p != nil {
			p.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(metrics.SourcesNow())
	})
	// PowerMax telemetry: pushes a standby proxied here, and the hub's view (telemetry.go).
	mux.HandleFunc("POST /v1/metrics", c.otlpMetrics)
	mux.HandleFunc("GET /status/telemetry", c.telemetryStatus)
	mux.HandleFunc("GET /status/self", c.selfStatus) // Settings > System health strip (selfhealth.go)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		c.mu.RLock()
		defer c.mu.RUnlock()
		fmt.Fprintf(w, "ok leader=%s\n", strconv.FormatBool(c.leading))
	})
	for path, h := range map[string]http.HandlerFunc{"GET /ondemand/mds/itl": c.itl, "GET /ondemand/powermax/device": c.device, "GET /ondemand/vcenter/vm": c.vcenterVM,
		"GET /ondemand/vcenter/paths": c.vcenterPaths} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if p := c.leaderProxy(r); p != nil {
				p.ServeHTTP(w, r)
				return
			}
			// A standby that knows no leader (failover: the old lease has
			// not run out, or nobody holds it) has no source clients: say
			// so instead of "no MDS source on this collector".
			if c.standbyWithoutLeader() {
				w.Header().Set("Retry-After", "20")
				odErr(w, http.StatusServiceUnavailable, errors.New("no collector is leading right now (failover in progress); live reads come back within a minute"))
				return
			}
			h(w, r)
		})
	}
	// The team brain (skills, notes, the brain's MCP server list) for the
	// api replicas; only the leader syncs it, a standby hands the request on.
	mux.HandleFunc("GET /brain.json", func(w http.ResponseWriter, r *http.Request) {
		if p := c.leaderProxy(r); p != nil {
			p.ServeHTTP(w, r)
			return
		}
		c.brain.ServeHTTP(w, r)
	})
	// Sync now (Settings > Brain): at most once a minute.
	mux.HandleFunc("POST /brain/sync", func(w http.ResponseWriter, r *http.Request) {
		if p := c.leaderProxy(r); p != nil {
			p.ServeHTTP(w, r)
			return
		}
		if !c.brain.Authorized(r) {
			http.Error(w, "brain: wrong or missing access key", http.StatusForbidden)
			return
		}
		if err := c.brain.Kick(false); err != nil {
			http.Error(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	// Workload fingerprints for the api replicas (fingerprints.go): the leader's.
	for _, path := range []string{"GET " + fingerprint.ReportPath, "GET " + fingerprint.ObjectPath} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if p := c.leaderProxy(r); p != nil {
				p.ServeHTTP(w, r)
				return
			}
			c.fpEngine().ServeHTTP(w, r)
		})
	}
	// API replicas poll this; the checksum header lets them skip unchanged
	// snapshots and verify the download before swapping it in.
	mux.HandleFunc("GET /topology.db", func(w http.ResponseWriter, r *http.Request) {
		// A Service spreads API polls over both collector pods. Only the
		// leader builds snapshots, so a standby hands the request on.
		if p := c.leaderProxy(r); p != nil {
			p.ServeHTTP(w, r)
			return
		}
		// New leader, nothing built yet: an API replica that already has a
		// snapshot keeps it (304); one that has none gets the file on disk.
		c.mu.RLock()
		built := c.termBuilt
		c.mu.RUnlock()
		if !built && r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		// An API replica that names its schema never downloads a file it
		// cannot open (mid-upgrade or rollback): 409, and it keeps its own.
		if want := r.Header.Get("X-Sanset-Schema"); want != "" {
			have, err := topology.SchemaVersion, error(nil)
			if !built {
				have, err = topology.FileSchema(c.cfg.Collector.TopologyPath)
			}
			if err == nil && want != strconv.Itoa(have) {
				http.Error(w, fmt.Sprintf("snapshot schema %d, you read %s", have, want), http.StatusConflict)
				return
			}
		}
		// File and checksum come from the same build (OpenSnapshot).
		f, sum, err := topology.OpenSnapshot(c.cfg.Collector.TopologyPath)
		if err != nil {
			http.Error(w, "no snapshot yet", http.StatusServiceUnavailable)
			return
		}
		defer f.Close()
		etag := `"` + sum + `"`
		w.Header().Set("ETag", etag)
		w.Header().Set("X-Sanset-SHA256", sum)
		// The schema lets an API replica of another version skip the download.
		if v := c.schemaOf(sum); v > 0 {
			w.Header().Set("X-Sanset-Schema", strconv.Itoa(v))
		}
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		var mod time.Time
		if fi, err := f.Stat(); err == nil {
			mod = fi.ModTime()
		}
		http.ServeContent(w, r, "topology.db", mod, f)
	})
	return mux
}

// schemaOf is the schema version of the snapshot with checksum sum (cached;
// 0 when unknown).
func (c *Collector) schemaOf(sum string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.schemaSum == sum {
		return c.schemaVer
	}
	v, err := topology.FileSchema(c.cfg.Collector.TopologyPath)
	if err != nil {
		return 0
	}
	c.schemaSum, c.schemaVer = sum, v
	return v
}

var peerTransport = &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 2, IdleConnTimeout: time.Minute}

// leaderProxy returns a proxy to the leader's /topology.db when this replica
// is a standby, or nil to serve the local file. A proxied request is never
// proxied again, so two pods that disagree on the leader cannot loop.
func (c *Collector) leaderProxy(r *http.Request) http.Handler {
	c.mu.RLock()
	leading, holder := c.leading, c.holder
	c.mu.RUnlock()
	peers := c.cfg.Collector.PeerService
	if leading || holder == nil || peers == "" || r.Header.Get("X-Sanset-Proxied") != "" {
		return nil
	}
	h := holder()
	if me, _ := os.Hostname(); h == "" || h == me {
		return nil
	}
	_, port, err := net.SplitHostPort(c.cfg.Collector.Listen)
	if err != nil || port == "" {
		port = "8080"
	}
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort(h+"."+peers, port)}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header.Set("X-Sanset-Proxied", "1")
		},
		Transport: peerTransport,
		// The default answer is a bare 502: the api logged "collector:
		// HTTP 502" and the UI showed that. Name the leader and why; the
		// usual cause is a leader that just died while its lease runs out.
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Retry-After", "20")
			odErr(w, http.StatusServiceUnavailable, fmt.Errorf("the leading collector %s does not answer (%v); if it just stopped, the standby takes over within a minute", h, err))
		},
	}
	return rp
}

// standbyWithoutLeader: under leader election, this replica does not lead
// and knows of no other replica that does.
func (c *Collector) standbyWithoutLeader() bool {
	c.mu.RLock()
	leading, holder := c.leading, c.holder
	c.mu.RUnlock()
	if leading || holder == nil {
		return false
	}
	h := holder()
	me, _ := os.Hostname()
	return h == "" || h == me
}

// insightsJob writes, for Grafana and the Insights page, each storage group's
// and volume's 4-week normal write latency (every 6 hours: it reads 28 days)
// and each pool's capacity runway (every 15 minutes). Both are state series, re-emitted
// every 5 minutes until the next run, so alerts never see a gap.
// Objects with less than api.BaselineMinAge of history get no baseline; while
// more than a tenth of them are that young (new install), it reruns hourly.
// BaselineTimeout bounds the 28-day baseline queries.
const BaselineTimeout = 3 * time.Minute

// ontapJob saves the ONTAP inventory Harvest reports (clusters, SVMs,
// volumes, LUNs) to the inventory dir when it changed; the topology job then
// links each LUN to its ESXi device. An empty answer keeps the last file:
// a Harvest outage must not empty the NetApp side of the topology.
func ontapJob(q ontap.Querier, dir string) sched.Job {
	return func(ctx context.Context, now time.Time) error {
		if vq, ok := q.(*metrics.VMClient); ok { // one small read: which clusters are at two sites
			if err := metrics.RefreshNetAppSites(ctx, vq, now); err != nil {
				slog.Warn("netapp datacenters not read; keys stay as they were", "err", err)
			}
			if err := metrics.RefreshNetAppDirect(ctx, vq, now); err != nil {
				slog.Warn("netapp clusters read directly: not refreshed", "err", err)
			}
		}
		readStart := time.Now()
		inv, err := ontap.FromHarvest(ctx, q, now)
		if err != nil {
			harvestDown.Store(true)
			if slowRead(err) {
				// The read ran out of time: asking again in 10 minutes with a
				// shorter deadline only repeats the same load (ontapRecheck).
				ontapSlowUntil.Store(now.Add(time.Hour).Unix())
			}
			return err
		}
		// What the read left out (bad sizes, deleted LUNs, a failed side
		// read) is reported, never fatal; Fill keeps the last good values.
		for _, line := range inv.Read.Lines() {
			sources.Problem("ontap", "harvest", "harvest_read", line)
		}
		if g := inv.Read.GoneLine(); g != "" {
			slog.Info("ontap-inventory", "note", g)
		}
		prev, _ := ontap.Load(dir)
		inv.Fill(prev)
		// LUNs of excluded NetApp clusters and SVMs, by NAA (Settings > NetApp):
		// the topology keeps them off the LUN lists. A failed read keeps the last.
		if ex, err := ontap.ExcludedLUNs(ctx, q, now); err == nil {
			inv.Excluded = ex
		} else if prev != nil {
			inv.Excluded = prev.Excluded
		}
		sts := inv.Status(prev, now)
		recordHarvestClusters(sts, time.Since(readStart)) // Settings > Sources: a "harvest" row per cluster (ontap_health.go)
		// No LUN performance for a cluster (RestPerf off, or not in yet after a
		// restart) also re-reads soon: else the note stays up to an hour.
		down := len(inv.LUNs)+len(inv.Volumes) == 0 || len(inv.Read.NoPerf) > 0
		for _, st := range sts {
			down = down || st.Down
		}
		harvestDown.Store(down)
		metrics.Gauge("sanset_ontap_inventory_luns", float64(len(inv.LUNs)))
		metrics.Gauge("sanset_ontap_inventory_fc_lifs", float64(len(inv.LIFs)))
		if len(inv.LUNs)+len(inv.Volumes) == 0 {
			return nil
		}
		old, err := ontap.Load(dir)
		if err == nil && old != nil && old.Hash() == inv.Hash() {
			return nil
		}
		return inv.Save(dir)
	}
}

// harvestDown: the last NetApp inventory read failed, was empty, had a
// cluster down or a cluster without LUN performance. Then ontapRecheck re-reads every 10 minutes instead of
// waiting for the hourly read, so a Harvest that is back (or whose metrics
// import finished after the read at start) stops showing failed within
// minutes, not up to an hour.
var harvestDown atomic.Bool

// ontapSlowUntil (unix seconds): until then ontapRecheck does not ask,
// because the last inventory read timed out.
var ontapSlowUntil atomic.Int64

// slowRead reports whether err is a read that ran out of time (ours or the
// database's own "timeout exceeded"), as opposed to one refused or unreachable.
func slowRead(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "timed out") || strings.Contains(m, "timeout") || strings.Contains(m, "deadline exceeded")
}

func ontapRecheck(oj sched.Job) sched.Job {
	return func(ctx context.Context, now time.Time) error {
		if !harvestDown.Load() {
			return nil
		}
		if now.Unix() < ontapSlowUntil.Load() {
			return nil // the last read timed out: the next hourly read asks again
		}
		return oj(ctx, now)
	}
}

// emsJob saves the storage EMS events Harvest exported (docs/ems.md) to the
// inventory dir, merged with the saved ones and resolved to LUN devices; the
// next topology build adds the new ones to the change history. The first
// read covers ontap.EMSKeep, later ones the last 24 hours (bookends that
// clear later update the saved event). Saving does not trigger a build.
func emsJob(q ontap.Querier, dir string) sched.Job {
	// window caps the read after one ran out of time: a quarter of the
	// window that timed out (at least an hour), doubling back after each
	// good read, never back up to a window that timed out in the last 24
	// hours. Without it the same 7-day read timed out every 15 minutes.
	var window, bad time.Duration
	var badAt time.Time
	return func(ctx context.Context, now time.Time) error {
		old, err := ontap.LoadEvents(dir)
		if err != nil {
			old = nil // a broken file is replaced
		}
		from := now.Add(-ontap.EMSKeep)
		var prev []ontap.Event
		if old != nil {
			prev = old.Events
			if now.Sub(old.Collected) < 23*time.Hour {
				from = now.Add(-24 * time.Hour)
			}
		}
		if window > 0 && now.Sub(from) > window {
			from = now.Add(-window)
		}
		cur, err := ontap.ReadEvents(ctx, q, from, now)
		if err != nil {
			if slowRead(err) {
				if w := now.Sub(from); now.Sub(badAt) >= 24*time.Hour || w < bad {
					bad = w
				}
				badAt = now
				window = max(bad/4, time.Hour)
				return fmt.Errorf("%w (the EMS read timed out; the next one asks for the last %s only)", err, window.Round(time.Hour))
			}
			return err
		}
		if window > 0 {
			window *= 2
			if now.Sub(badAt) < 24*time.Hour {
				window = min(window, max(bad*3/4, time.Hour))
			}
			if window >= ontap.EMSKeep {
				window = 0
			}
		}
		inv, _ := ontap.Load(dir)
		ontap.Resolve(cur, inv)
		all := ontap.MergeEvents(prev, cur, now)
		metrics.Gauge("sanset_ontap_ems_events", float64(len(all)))
		if len(all) == 0 && old == nil {
			return nil
		}
		return ontap.SaveEvents(dir, &ontap.EventsFile{Collected: now.UTC(), Events: all})
	}
}

// Baseline intervals: normal, and while history is young.
const (
	baselineEvery      = 6 * time.Hour
	baselineEveryYoung = time.Hour
)

// baselineDue says whether the baseline should run again.
func baselineDue(now, last time.Time, young, total int) bool {
	every := baselineEvery
	if total == 0 || young*10 > total {
		every = baselineEveryYoung
	}
	return now.Sub(last) >= every
}

func (c *Collector) insightsJob(q *metrics.VMClient) sched.Job {
	var lastBase time.Time
	var young, total int
	return func(ctx context.Context, now time.Time) error {
		var all []metrics.Sample
		var errs []error
		if baselineDue(now, lastBase, young, total) {
			// The 28-day median reads four weeks of every storage group and
			// volume: give it longer than an interactive query.
			bctx, cancel := context.WithTimeout(ctx, BaselineTimeout)
			b, y, n, err := api.BaselineSamples(bctx, q, now)
			cancel()
			all = append(all, b...)
			if err == nil {
				lastBase, young, total = now, y, n
			}
			errs = append(errs, err)
			metrics.Gauge("sanset_insights_baselines", float64(len(b)))
			metrics.Gauge("sanset_insights_baselines_young", float64(y))
		}
		nb := len(all) // baselines first, then runway
		r, err := api.RunwaySamples(ctx, q, now)
		all = append(all, r...)
		errs = append(errs, err)
		// Metric storage days left and free over floor, for the SansetMetricsDisk* rules.
		var mdb config.MetricsDB
		if c.cfg != nil {
			mdb = c.cfg.API.MetricsDB
		}
		all = append(all, api.MetricsStorageSamples(ctx, q, mdb, now)...)
		if len(all) > 0 {
			if werr := c.sink.Write(ctx, all); werr != nil {
				return werr
			}
			// Written rarely on purpose: re-emitted until the next run is due.
			c.lv.ObserveStateFor(all[:nb], baselineEvery+time.Hour)
			c.lv.ObserveStateFor(all[nb:], 45*time.Minute)
		}
		return errors.Join(errs...)
	}
}

// anomalyJob keeps the hour-of-week normals (recomputed when the hour
// changes: about 40 one-hour reads) and scores the latency now against them
// every 5 minutes (one read per family), for Grafana and Insights.
func (c *Collector) anomalyJob(q *metrics.VMClient) sched.Job {
	var hour time.Time
	var idx map[string]api.Normal
	var unsent []metrics.Sample // this hour's normals not stored yet
	return func(ctx context.Context, now time.Time) error {
		th := c.thresholds()
		var errs []error
		if h := now.Truncate(time.Hour); !h.Equal(hour) {
			nctx, cancel := context.WithTimeout(ctx, BaselineTimeout)
			ns, learning, err := api.SeasonalNormals(nctx, q, h, &th)
			cancel()
			errs = append(errs, err)
			if err == nil || len(ns) > 0 {
				hour, idx, unsent = h, api.NormalIndex(ns), api.NormalSamples(ns, h)
			}
			metrics.Gauge("sanset_anomaly_normals", float64(len(ns)))
			metrics.Gauge("sanset_anomaly_learning", float64(learning))
		}
		// A failed store is retried on every run (5 minutes) until it
		// works or the hour turns, without reading the normals again: the
		// hour's chart band and Grafana's anomaly rule are not blank for an hour.
		if len(unsent) > 0 {
			if werr := c.sink.Write(ctx, unsent); werr != nil {
				errs = append(errs, fmt.Errorf("store normals (retried next run): %w", werr))
			} else {
				c.lv.ObserveStateFor(unsent, 75*time.Minute)
				unsent = nil
			}
		}
		if len(idx) == 0 {
			return errors.Join(errs...)
		}
		sc, off, err := api.AnomalyScores(ctx, q, idx, now, &th)
		errs = append(errs, err)
		metrics.Gauge("sanset_anomaly_off_normal", float64(off))
		if len(sc) > 0 {
			if werr := c.sink.Write(ctx, sc); werr != nil {
				return werr
			}
			c.lv.ObserveStateFor(sc, 15*time.Minute)
		}
		return errors.Join(errs...)
	}
}

// surgeJob checks every pool for a capacity surge once an hour and writes
// the 3-hour growth and the surge flag (api.SurgeSamples) for Grafana.
func (c *Collector) surgeJob(q *metrics.VMClient) sched.Job {
	return func(ctx context.Context, now time.Time) error {
		th := c.thresholds()
		ss, err := api.SurgeSamples(ctx, q, now, &th)
		if len(ss) > 0 {
			if werr := c.sink.Write(ctx, ss); werr != nil {
				return werr
			}
			c.lv.ObserveStateFor(ss, 75*time.Minute)
		}
		return err
	}
}

// topologyBuildTimeout bounds one topology build, apart from the 30 s tick.
const topologyBuildTimeout = 10 * time.Minute

// buildContext drops ctx's deadline but keeps its cancellation: it ends
// when ctx is cancelled (shutdown, lost lease) or after d.
func buildContext(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d)
	stop := context.AfterFunc(ctx, func() {
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			cancel()
		}
	})
	return bctx, func() { stop(); cancel() }
}

// replicas starts the check (until ctx ends) that makes a read client prefer
// the fresher VictoriaMetrics replica (metrics/replicas.go) and returns the picker.
func (c *Collector) replicas(ctx context.Context, q *metrics.VMClient) *metrics.ReplicaPicker {
	rep := &metrics.ReplicaPicker{}
	pq := *q
	pq.Replica = nil
	go func() {
		defer logx.Recover("collector:replicas")
		rep.Run(ctx, &pq, 30*time.Second)
	}()
	return rep
}

// expectSources lists, in the topology inputs, the configured sources whose
// inventory must be read before a page may say "safe" or "nothing here": an
// unread array, system, switch or cluster is unknown, not absent. A paused
// (disabled) source counts too: it keeps its last inventory, and with none
// its devices are unknown, not gone.
func expectSources(in *topology.Inputs, all []config.Source) {
	for _, s := range all {
		switch s.Type {
		case config.TypeOCP:
			in.OCPExpected = append(in.OCPExpected, s.Name)
		case config.TypeUnisphere:
			in.PowerMaxExpected = append(in.PowerMaxExpected, s.Name)
		case config.TypePowerFlex:
			in.PowerFlexExpected = append(in.PowerFlexExpected, s.Name)
		case config.TypeMDS: // an unread switch leaves its HBAs' logins unknown
			in.MDSExpected = append(in.MDSExpected, s.Name)
			if len(s.MDS.VSANFabrics) > 0 {
				if in.VSANFabrics == nil {
					in.VSANFabrics = map[string]map[int]string{}
				}
				in.VSANFabrics[s.Name] = s.MDS.VSANFabrics
			}
		}
	}
}
