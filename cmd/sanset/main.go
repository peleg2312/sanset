// Command sanset is the single SANset binary: collector | api | probe |
// upgrade-agent | upgrade | release.
package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"github.com/peleg2312/sanset/internal/gamelab"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/peleg2312/sanset/internal/ai"
	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/auth"
	"github.com/peleg2312/sanset/internal/brain"
	"github.com/peleg2312/sanset/internal/collector"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/memory"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sources/aria"
	"github.com/peleg2312/sanset/internal/sources/kupapi"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/ontaprest"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/sources/vast"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
	"github.com/peleg2312/sanset/internal/topology"
	"github.com/peleg2312/sanset/web"
)

// version is set at build time: -ldflags "-X main.version=..."
var version = "dev"

const usage = `sanset %s: offline SAN path and latency explorer

Usage:
  sanset probe     -config FILE [-source NAME] [-format text|markdown|json] [-summary]
                   [-capture DIR] [-kuparashit DIR] [-vm URL]   (site day: docs/site-day.md)
  sanset probe brain -config FILE [-no-mcp]   (the team brain in GitLab and its MCP servers)
  sanset topology  -kuparashit DIR [-inventory DIR] [-out topology.db]
  sanset collector -config FILE
  sanset api       -config FILE
  sanset upgrade-agent [-config /etc/sanset/upgrade-agent.yaml]   (one per node, systemd)
  sanset upgrade   apply FILE [-allow-downgrade] [-force] | status [-follow] | rollback
                   (also as sanset-upgrade apply|status|rollback; docs/upgrades.md)
  sanset release   keygen -out NAME | sign -key FILE -dir DIR -version V [...] | verify -keys FILE DIR|FILE
  sanset advisory-pack sample -dir DIR | build -key FILE -dir DIR -version V -out FILE | verify -keys FILE FILE
                   (signed advisory and end-of-support pack; docs/advisories.md)
  sanset interop-pack sample -dir DIR | build -key FILE -dir DIR -version V -out FILE | verify -keys FILE FILE
                   | convert FILE.csv|FILE.json   (signed interop/HCL pack; docs/interop.md)
  sanset config check -config FILE [-settings FILE]   (exit 0 ok, 1 invalid, 2 usage; docs/upgrades.md)
  sanset ai-eval  [-config FILE] [-model a,b|none|selftest] [-scenarios FILE] [-only ids] [-out FILE]
                   (scores the AI model on known questions; docs/ai-guardrails.md)
  sanset version
`

func main() {
	slog.SetDefault(logx.New(os.Stderr, os.Getenv)) // JSON or text, level, secrets removed, repeats summarised (internal/logx)
	if n := goMemLimit(os.Getenv); n > 0 {
		debug.SetMemoryLimit(n)
	}
	os.Args = upgradeAlias(os.Args)
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	startPprof()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "probe":
		err = runProbe(ctx, os.Args[2:], os.Stdout)
	case "topology":
		err = runTopology(ctx, os.Args[2:], os.Stdout)
	case "collector":
		err = runCollector(ctx, os.Args[2:])
	case "api":
		err = runAPI(ctx, os.Args[2:])
	case "upgrade-agent":
		err = runUpgradeAgent(ctx, os.Args[2:])
	case "upgrade":
		err = runUpgrade(ctx, os.Args[2:], os.Stdout)
	case "release":
		err = runRelease(os.Args[2:], os.Stdout)
	case "advisory-pack":
		err = runAdvisoryPack(os.Args[2:], os.Stdout)
	case "interop-pack":
		err = runInteropPack(os.Args[2:], os.Stdout)
	case "config":
		os.Exit(runConfig(os.Args[2:], os.Stdout, os.Stderr))
	case "ai-eval":
		err = runAIEval(ctx, os.Args[2:], os.Stdout)
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	if err != nil {
		if m := os.Args[1]; m == "upgrade" || m == "release" || m == "ai-eval" {
			fmt.Fprintln(os.Stderr, "error:", err) // commands people type: plain text
			os.Exit(1)
		}
		slog.Error("sanset failed", "mode", os.Args[1], "err", err)
		os.Exit(1)
	}
}

type prober interface {
	Probe(ctx context.Context, now time.Time) *probe.Report
}

func runProbe(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "brain" {
		return runProbeBrain(ctx, args[1:], out)
	}
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	cfgPath := fs.String("config", "/etc/sanset/config.yaml", "config file")
	only := fs.String("source", "", "probe only this source name (or kuparashit, harvest)")
	format := fs.String("format", "text", "text | markdown | json")
	summaryOnly := fs.Bool("summary", false, "print only the one line per source (OK, CHECK or FAILED and why)")
	captureDir := fs.String("capture", "", "save sanitized answers and a sanitized probe.md here (new or empty folder)")
	captureKB := fs.Int("capture-kb", 256, "largest captured file, KB")
	perCall := fs.Int("capture-per-call", 3, "files per kind of call per source instance")
	kupDir := fs.String("kuparashit", "", "kuparashit exports folder (default: collector.kuparashit_dir)")
	noExtra := fs.Bool("no-extra", false, "skip the few extra read-only calls of the site checks (Unisphere array details, Aria version and auth header)")
	vmURL := fs.String("vm", "", "VictoriaMetrics holding Harvest's metrics (default: api.vmauth_url, collector.vmauth_url, api.metrics_db.read_url)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	// Without -capture the Capture writes nothing; the field check still runs.
	capt, err := probe.NewCapture(*captureDir, *captureKB<<10, *perCall)
	if err != nil {
		return err
	}

	// One goroutine per source: sources are independent systems, and each
	// one's own budget limits the load on it.
	var (
		mu      sync.Mutex
		reports []*probe.Report
		checks  = map[*probe.Report]*probe.Checker{}
		sites   = map[*probe.Report]*probe.SiteObserver{}
		clock   = probe.NewClock()
		wg      sync.WaitGroup
	)
	for _, src := range cfg.Sources {
		if *only != "" && src.Name != *only {
			continue
		}
		var p prober
		// The clock's transport reads each answer's Date header (no extra call).
		rt, perr := clock.Transport(src)
		if perr == nil {
			switch src.Type {
			case config.TypeAria:
				p, perr = aria.New(src, rt)
			case config.TypeUnisphere:
				p, perr = unisphere.New(src, rt)
			case config.TypeMDS:
				p, perr = mds.New(src, rt)
			case config.TypePowerFlex:
				p, perr = powerflex.New(src, rt)
			case config.TypeOCP:
				p, perr = ocp.New(src, rt)
			case config.TypeUCS:
				p, perr = ucs.New(src, rt)
			case config.TypeKuparashit:
				p, perr = kupapi.New(src, rt)
			case config.TypeVAST:
				p, perr = vast.New(src, rt)
			case config.TypeONTAPRest:
				p, perr = ontaprest.NewProber(src, rt)
			case config.TypeVCenter:
				p, perr = vcenter.New(src, rt)
			}
		}
		if perr != nil {
			mu.Lock()
			reports = append(reports, &probe.Report{Source: src.Type, Instance: src.Name, Err: perr.Error(),
				Reason: "cannot start: " + httpx.ErrDetail(perr) + " (check the source's settings, password or token file and CA file)"})
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slog.Info("probing", "source", src.Type, "instance", src.Name)
			check := probe.NewChecker(probe.FieldsFor(src))
			obs := capt.For(src.Type, src.Name, check)
			octx := httpx.WithObserver(ctx, obs)
			r := safeProbe(octx, p, src, time.Now())
			if !*noExtra {
				r.Checks = append(r.Checks, probe.ExtraChecks(octx, src, rt)...)
			}
			mu.Lock()
			reports = append(reports, r)
			checks[r] = check
			sites[r] = obs.Site
			mu.Unlock()
		}()
	}
	if *only == "" || *only == "harvest" {
		if u, mr := probe.HarvestURL(cfg, *vmURL); u != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slog.Info("probing", "source", "harvest", "url", u)
				samples := 0
				if *captureDir != "" {
					samples = 3
				}
				r := probe.ProbeHarvest(httpx.WithObserver(ctx, capt.For("harvest", "victoriametrics", nil)), u, mr, samples, time.Now())
				mu.Lock()
				reports = append(reports, r)
				mu.Unlock()
			}()
		} else if *only == "harvest" {
			return errors.New("no VictoriaMetrics URL: set -vm or api.vmauth_url")
		}
	}
	wg.Wait()
	capt.Drain()
	for r, check := range checks {
		r.Fields = append(r.Fields, check.Results()...)
	}
	// Site checks (docs/site-day.md): what the answers say about versions,
	// limits and clocks, then the report's own steps and notes.
	for r, site := range sites {
		r.Checks = append(r.Checks, site.Checks()...)
		r.Checks = append(r.Checks, probe.ReportChecks(r)...)
		r.Checks = append(r.Checks, clock.Checks(r.Source, r.Instance)...)
		r.Checks = append(r.Checks, probe.LagChecks(r)...)
	}
	if *only == "" {
		reports = append(reports, probe.LocalClock(ctx))
	}
	// The folder probe: skipped when a kuparashit API source fills the
	// folder and it is still empty (no collector run yet), or when -source
	// named that API source.
	kupAPI, kupAPINamed := false, false
	for _, src := range cfg.Sources {
		if src.Type == config.TypeKuparashit {
			kupAPI = true
			kupAPINamed = kupAPINamed || src.Name == *only
		}
	}
	kupFolder := cmp.Or(*kupDir, cfg.Collector.KuparashitDir)
	if m, _ := filepath.Glob(filepath.Join(kupFolder, "*.json")); *kupDir == "" && kupAPI && len(m) == 0 {
		kupFolder = ""
	}
	if dir := kupFolder; dir != "" && !kupAPINamed && (*only == "" || *only == "kuparashit") {
		reports = append(reports, probe.ProbeKuparashit(dir, capt)...)
	}
	if len(reports) == 0 {
		return noSourceMatched(cfg, *only)
	}
	sort.SliceStable(reports, func(i, j int) bool {
		if reports[i].Source != reports[j].Source {
			return reports[i].Source < reports[j].Source
		}
		return reports[i].Instance < reports[j].Instance
	})

	// Site day (docs/site-day.md): each assumption as a check with its id,
	// the checks across sources, and one verdict per source.
	probe.Finalize(reports)

	switch *format {
	case "json":
		if err := probe.WriteJSON(out, reports); err != nil {
			return err
		}
	case "markdown":
		probe.WriteSummaryMarkdown(out, reports)
		if !*summaryOnly {
			probe.WriteMarkdown(out, reports)
		}
	default:
		probe.WriteSummary(out, reports)
		if !*summaryOnly {
			fmt.Fprintln(out, "\nDetails, per source:")
			probe.WriteText(out, reports)
		}
	}
	if *captureDir != "" {
		var md bytes.Buffer
		fmt.Fprintf(&md, "# SANset probe, %s (sanitized)\n\n", time.Now().UTC().Format("2006-01-02 15:04 UTC"))
		san := probe.SanitizeReports(capt.San, reports)
		probe.WriteSummaryMarkdown(&md, san)
		probe.WriteMarkdown(&md, san)
		if err := capt.Close(md.Bytes()); err != nil {
			return err
		}
		// With -format json stdout stays one JSON document.
		w := out
		if *format == "json" {
			w = os.Stderr
		}
		fmt.Fprintf(w, "\ncapture: %d files and probe.md in %s. Review before it leaves the site (README.txt).\n", capt.Files(), *captureDir)
	}
	for _, r := range reports {
		if r.Err != "" {
			return fmt.Errorf("probe of %s %s failed", r.Source, r.Instance)
		}
	}
	return nil
}

// safeProbe runs one source's probe; a panic on data nobody has seen yet
// (the reason the probe exists) becomes that source's FAILED line, with the
// place it happened, instead of killing the run and every other source's result.
func safeProbe(ctx context.Context, p prober, src config.Source, now time.Time) (r *probe.Report) {
	defer func() {
		if v := recover(); v != nil {
			slog.Error("probe panicked", "source", src.Type, "instance", src.Name, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			r = &probe.Report{Source: src.Type, Instance: src.Name, Started: now,
				Err: fmt.Sprintf("internal error while reading the answers (%v): send this line and the log line \"probe panicked\" to the SANset team", v)}
		}
	}()
	if r = p.Probe(ctx, now); r == nil {
		r = &probe.Report{Source: src.Type, Instance: src.Name, Started: now, Err: "internal error: the probe returned no report"}
	}
	return r
}

// noSourceMatched says which names -source takes, so a typo is one look away.
func noSourceMatched(cfg *config.Config, only string) error {
	names := []string{"harvest", "kuparashit"}
	for _, src := range cfg.Sources {
		names = append(names, src.Name)
	}
	if only == "" {
		return errors.New("no sources in the config: add a sources: list (or collector.kuparashit_dir, api.vmauth_url)")
	}
	return fmt.Errorf("no source named %q: -source takes one of %s", only, strings.Join(names, ", "))
}

// runTopology builds topology.db once from a folder of kuparashit exports and
// prints what it found, including data problems. Useful to try real exports.
func runTopology(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("topology", flag.ContinueOnError)
	dir := fs.String("kuparashit", "", "folder with one kuparashit JSON export per vCenter")
	invDir := fs.String("inventory", "", "optional folder of inventories saved by the collector (mds-*.json, powerflex-*.json, ocp-*.json, ucs-*.json)")
	dst := fs.String("out", "topology.db", "output file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("-kuparashit is required")
	}
	ex, err := kuparashit.LoadDir(*dir)
	if err != nil {
		return err
	}
	if len(ex) == 0 {
		return fmt.Errorf("no *.json exports in %s", *dir)
	}
	var in topology.Inputs
	if *invDir != "" {
		if in, err = topology.LoadInputs(*invDir); err != nil {
			return err
		}
	}
	st, err := topology.Build(ctx, *dst, ex, in)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s built in %s (sha256 %s)\n", *dst, st.Duration.Round(time.Millisecond), st.SHA256[:12])
	fmt.Fprintf(out, "  vCenters %d, hosts %d, HBAs %d, VMs %d, datastores %d, LUNs %d, host-LUN links %d, VM paths %d\n",
		st.VCenters, st.Hosts, st.HBAs, st.VMs, st.Datastores, st.LUNs, st.HostLUNs, st.Paths)
	if st.Switches > 0 {
		fmt.Fprintf(out, "  switches %d, fabric logins %d, zones %d\n", st.Switches, st.Logins, st.Zones)
	}
	if st.VHBAs > 0 {
		fmt.Fprintf(out, "  UCS vHBAs %d\n", st.VHBAs)
	}
	if st.PVs > 0 {
		fmt.Fprintf(out, "  OpenShift PVs %d, %d matched to a device, %d on ONTAP SAN (Trident)\n", st.PVs, st.PVsMatched, st.PVsONTAP)
	}
	if st.PFVolumes > 0 {
		fmt.Fprintf(out, "  PowerFlex volumes %d, %d matched to a host device\n", st.PFVolumes, st.PFMatched)
	}
	snap, err := topology.Open(*dst)
	if err != nil {
		return err
	}
	defer snap.Close()
	issues, err := snap.IssueCounts(ctx)
	if err != nil {
		return err
	}
	for k, n := range issues {
		fmt.Fprintf(out, "  issue %s: %d\n", k, n)
	}
	return nil
}

// runConfig is `sanset config check`: it reads config.yaml and the Settings
// overlay strictly (an overlay that does not parse or validate is an error,
// where a running pod would fall back to config.yaml alone) and prints a short
// summary. The upgrade agent runs the NEW binary's check against the live
// files before anything changes. Exit 0 ok, 1 invalid, 2 usage.
func runConfig(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(errOut, "usage: sanset config check -config FILE [-settings FILE]")
		return 2
	}
	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.SetOutput(errOut)
	cfgPath := fs.String("config", "/etc/sanset/config.yaml", "config file")
	ovPath := fs.String("settings", "", "Settings overlay (default: api.settings.file named in the config)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(errOut, "config check: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	st, cfg, err := config.LoadStrict(*cfgPath, *ovPath)
	if err != nil {
		fmt.Fprintf(errOut, "config check: INVALID: %v\n", err)
		return 1
	}
	byType := map[string]int{}
	paused := 0
	for _, s := range cfg.Sources {
		byType[s.Type]++
		if s.Disabled {
			paused++
		}
	}
	types := make([]string, 0, len(byType))
	for t := range byType {
		types = append(types, t)
	}
	sort.Strings(types)
	fmt.Fprintf(out, "config %s: ok (sanset %s)\n", *cfgPath, version)
	fmt.Fprintf(out, "  sources: %d (%d paused)", len(cfg.Sources), paused)
	for _, t := range types {
		fmt.Fprintf(out, ", %s %d", t, byType[t])
	}
	fmt.Fprintln(out)
	ov := cmp.Or(*ovPath, config.SettingsFile(st.Base))
	if secs := st.Overlay.Sections(); len(secs) > 0 || len(st.Overlay.History) > 0 {
		fmt.Fprintf(out, "  settings overlay %s: sections %s, %d changes in history\n", ov, strings.Join(secs, ", "), len(st.Overlay.History))
	} else {
		fmt.Fprintf(out, "  settings overlay %s: none or empty\n", ov)
	}
	return 0
}

func runCollector(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("collector", flag.ContinueOnError)
	cfgPath := fs.String("config", "/etc/sanset/config.yaml", "config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	c, err := collector.New(cfg, nil)
	if err != nil {
		return err
	}
	config.ReloadStatus = reloadStatusMetric
	go config.Watch(ctx, *cfgPath, 30*time.Second, c.Reload)
	err = c.Run(ctx)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func runAPI(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("api", flag.ContinueOnError)
	cfgPath := fs.String("config", "/etc/sanset/config.yaml", "config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	snaps := &api.Snapshots{Dir: cfg.API.SnapshotDir, MinHold: 2 * time.Minute}
	switch {
	case cfg.API.TopologyPath != "":
		if err := snaps.LoadFile(cfg.API.TopologyPath); err != nil {
			return err
		}
	case cfg.API.CollectorURL != "":
		go snaps.Follow(ctx, cfg.API.CollectorURL, cfg.API.Poll.Duration, nil)
	default:
		return errors.New("api: set collector_url (or topology_path for a local file)")
	}
	s := &api.Server{Snaps: snaps, UI: web.Dist(), CollectorURL: cfg.API.CollectorURL, WarmParallel: cfg.API.WarmParallel, Version: version}
	// Built-in VictoriaMetrics through vmauth; the Settings screen may route
	// reads to an external one or Harvest's database (live, see ApplyConfig).
	if u := firstNonEmpty(cfg.API.VMAuthURL, cfg.Metrics.URL); u != "" {
		vc, err := metrics.NewVMClient(u, cfg.API.Metrics)
		if err != nil {
			return err
		}
		vc.Routes = s.MetricsRoutes()
		if cfg.API.VMAuthURL != "" { // the built-in pair behind vmauth: read the fresher replica
			vc.Replica = &metrics.ReplicaPicker{}
			pq := *vc
			pq.Replica, pq.Routes = nil, nil
			go vc.Replica.Run(ctx, &pq, 30*time.Second)
		}
		s.Metrics = vc
		for _, u := range cfg.API.FineReadURLs { // the 20 s store's copies (api/fine.go)
			fc, err := metrics.NewVMClient(u, config.MetricsRead{})
			if err != nil {
				return fmt.Errorf("api.fine_read_urls: %w", err)
			}
			s.Fine = append(s.Fine, fc)
		}
		go func() { // same cluster name at two sites: key the two apart (metrics/netappsites.go)
			defer logx.Recover("api:netapp-sites")
			for {
				rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				if err := metrics.RefreshNetAppSites(rctx, vc, time.Now()); err != nil {
					slog.Debug("netapp datacenters not read", "err", err)
				}
				if err := metrics.RefreshNetAppDirect(rctx, vc, time.Now()); err != nil {
					slog.Debug("netapp clusters read directly: not refreshed", "err", err)
				}
				cancel()
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Minute):
				}
			}
		}()
	}
	// Sign-in is always wired: Settings can turn it on or change it live.
	s.Auth = &auth.Handler{Revoked: &auth.Revocations{}}
	// Sign-out holds on every replica through a shared list (docs/signin.md).
	if name := os.Getenv("SANSET_SIGNOUT_CONFIGMAP"); name != "" {
		if cm, err := api.InClusterConfigMap(cfg.API.Settings.Namespace, name, ""); err == nil {
			s.Auth.Revoked.Store = api.SignoutConfigMap{CM: cm}
		} else {
			slog.Warn("sign-out holds on this pod only", "err", err)
		}
	}
	go s.Auth.Revoked.Run(ctx)
	go s.WatchVolumes(ctx) // sanset_volume_free_bytes for the snapshot dir (selfhealth.go)
	// The AI gateway (api.ai) is built here and again by ApplyLive whenever
	// Settings changes it. A bad key or CA file must not stop the api: Ask
	// falls back to SANset's own answers.
	s.NewAI = func(a config.AI) (*api.Assistant, error) {
		m, err := ai.New(a)
		if err != nil {
			return nil, err
		}
		return api.NewAssistant(m), nil
	}
	s.ApplyLive(cfg)
	if !cfg.API.Auth.Enabled() {
		slog.Warn("api.auth is not set: anyone who reaches the UI can use it until sign-in is set in Settings")
	}
	config.ReloadStatus = reloadStatusMetric
	go config.Watch(ctx, *cfgPath, 30*time.Second, s.ApplyLive)
	{
		st := cfg.API.Settings
		var store api.SettingsStore = &api.FileStore{Path: st.File}
		if st.ConfigMap != "" {
			cm, err := api.InClusterConfigMap(st.Namespace, st.ConfigMap, filepath.Base(st.File))
			if err != nil {
				return err
			}
			store = cm
		}
		path := *cfgPath
		s.Settings = &api.SettingsConf{Store: store, Editors: st.Editors, Apply: s.ApplyLive,
			Base: func() (*config.Config, error) {
				st, err := config.LoadState(path)
				if err != nil {
					return nil, err
				}
				return st.Base, nil
			}}
		// Passwords typed on Settings > Sources: the credentials Secret (the
		// chart sets SANSET_CREDENTIALS_SECRET and lets the api patch it), or
		// the secrets folder itself in one-process mode.
		if name := os.Getenv("SANSET_CREDENTIALS_SECRET"); name != "" {
			if cs, err := api.InClusterCredSecret(st.Namespace, name); err == nil {
				s.Settings.Creds = cs
			} else {
				slog.Warn("settings: passwords cannot be typed on Settings", "err", err)
			}
		} else if st.ConfigMap == "" {
			s.Settings.Creds = &api.FileCredStore{Dir: st.SecretsDir}
		}
		slog.Info("settings screen", "editors", st.Editors, "saved_in", store.Where())
		// Saved change plans (docs/change-followup.md): <release>-plans, or plans.json next to the overlay.
		var plans api.SettingsStore = &api.FileStore{Path: filepath.Join(filepath.Dir(st.File), "plans.json")}
		if st.ConfigMap != "" {
			cm, err := api.InClusterConfigMap(st.Namespace, strings.TrimSuffix(st.ConfigMap, "-settings")+"-plans", "plans.json")
			if err != nil {
				return err
			}
			plans = cm
		}
		s.Plans = &api.PlanBook{Store: plans}
		// Game day runs (docs/gamedays.md): <release>-gamedays, or gamedays.json next to the overlay.
		var games api.SettingsStore = &api.FileStore{Path: filepath.Join(filepath.Dir(st.File), "gamedays.json")}
		if st.ConfigMap != "" {
			cm, err := api.InClusterConfigMap(st.Namespace, strings.TrimSuffix(st.ConfigMap, "-settings")+"-gamedays", "gamedays.json")
			if err != nil {
				return err
			}
			games = cm
		}
		s.Games = &api.GameBook{Store: games}
		// Team views (docs/views.md): <release>-views, or views.json next to the overlay.
		var views api.SettingsStore = &api.FileStore{Path: filepath.Join(filepath.Dir(st.File), "views.json")}
		if st.ConfigMap != "" {
			cm, err := api.InClusterConfigMap(st.Namespace, strings.TrimSuffix(st.ConfigMap, "-settings")+"-views", "views.json")
			if err != nil {
				return err
			}
			views = cm
		}
		s.Views = &api.ViewBook{Store: views}
		// Team state (docs/triage.md): <release>-team-0 ... -7, made by the api
		// (not Helm), or team/ next to the overlay; moved from the overlay once.
		team := make([]api.SettingsStore, api.TeamShards)
		tdir := cfg.API.TeamStore.Dir
		if tdir == "" {
			tdir = filepath.Join(filepath.Dir(st.File), "team")
		}
		for i := range team {
			team[i] = &api.FileStore{Path: filepath.Join(tdir, fmt.Sprintf("team-%d.json", i))}
		}
		if st.ConfigMap != "" {
			cms, err := api.NewTeamConfigMaps(st.Namespace, strings.TrimSuffix(st.ConfigMap, "-settings"))
			if err != nil {
				return err
			}
			team = cms
		}
		s.Team = s.NewTeamStore(team, cfg.API.TeamStore)
		s.StartTeam(ctx, true)
		slog.Info("team state", "kept_in", team[0].Where())
		// Migrations (docs/migration.md): <release>-migrations, or migrations.json next to the overlay.
		var migs api.SettingsStore = &api.FileStore{Path: filepath.Join(filepath.Dir(st.File), "migrations.json")}
		if st.ConfigMap != "" {
			cm, err := api.InClusterConfigMap(st.Namespace, strings.TrimSuffix(st.ConfigMap, "-settings")+"-migrations", "migrations.json")
			if err != nil {
				return err
			}
			migs = cm
		}
		s.SetMigrations(&api.MigrationBook{Store: migs})
	}
	incDone := make(chan struct{})
	if cfg.API.Incidents.Disabled {
		close(incDone)
	}
	if ic := cfg.API.Incidents; !ic.Disabled {
		var store incidents.Store = &api.FileStore{Path: cmp.Or(ic.File, filepath.Join(cfg.API.SnapshotDir, "incidents.state"))}
		if ic.ConfigMap != "" {
			cm, err := api.InClusterConfigMap(ic.Namespace, ic.ConfigMap, "state")
			if err != nil {
				return err
			}
			store = cm
		}
		self, _ := os.Hostname()
		s.Incidents = &api.IncidentConf{Engine: &incidents.Engine{Store: store, Self: self}, TokenFile: ic.WebhookTokenFile}
		go func() {
			s.RunIncidents(ctx) // gives up the incident lease when ctx ends
			close(incDone)
		}()
		slog.Info("incidents", "kept_in", store.Where(), "webhook", ic.WebhookTokenFile != "")
	}
	if mc := cfg.API.Memory; !mc.Disabled {
		// Incident memory (docs/memory.md): SANset's own store, never GitLab or a source.
		var store memory.Store = &api.FileStore{Path: cmp.Or(mc.File, filepath.Join(cfg.API.SnapshotDir, "memory.state"))}
		if mc.ConfigMap != "" {
			cm, err := api.InClusterConfigMap(mc.Namespace, mc.ConfigMap, "state")
			if err != nil {
				return err
			}
			store = cm
		}
		s.Memory = &api.MemoryConf{Engine: &memory.Engine{Store: store}}
		slog.Info("incident memory", "kept_in", store.Where())
	}
	if ic := cfg.API.Investigations; !ic.Disabled {
		// Saved where incidents are: the same ConfigMap (key
		// "investigations", the Role already allows it) or a file.
		var store incidents.Store = &api.FileStore{Path: cmp.Or(ic.File, filepath.Join(cfg.API.SnapshotDir, "investigations.state"))}
		if inc := cfg.API.Incidents; !inc.Disabled && inc.ConfigMap != "" {
			cm, err := api.InClusterConfigMap(inc.Namespace, inc.ConfigMap, "investigations")
			if err != nil {
				return err
			}
			store = cm
		}
		s.Investigations = &api.InvestigateConf{Book: &investigate.Book{Store: store}, DailyAt: ic.DailyAt, DailyTop: ic.DailyTop}
		go s.RunInvestigationsDaily(ctx)
		slog.Info("investigations", "kept_in", store.Where(), "daily_at", ic.DailyAt)
	}
	go s.RunAIDuty(ctx)              // AI on duty: auto investigations of new incidents and watched lists (docs/ai-duty.md)
	api.NewLabExecutor = gamelab.New // game days lab mode: the only code that changes a system (internal/gamelab)
	go s.RunGameLabUndo(ctx)         // game days lab mode: undo changes whose time is up (docs/gamedays.md)
	go s.RunGameDayWarm(ctx)         // game days: quiet VMs known before the first pick (gameday_quiet.go)
	{
		// SANset as a read-only MCP server at /mcp (docs/ai.md, docs/mcp-plugin.md):
		// on/off and tokens from Settings > MCP server (a Secret, or a file in
		// one-process mode), plus api.mcp.tokens_file when set.
		m := cfg.API.MCP
		s.MCP = &api.MCPConfig{TokensFile: m.TokensFile, PerClient: m.PerClient, Version: version}
		if name := os.Getenv("SANSET_MCP_SECRET"); name != "" {
			if st, err := api.InClusterMCPSecret(cfg.API.Settings.Namespace, name); err == nil {
				s.MCP.Store = st
			} else {
				slog.Warn("mcp: tokens cannot be made on Settings", "err", err)
			}
		} else if cfg.API.Settings.ConfigMap == "" {
			s.MCP.Store = &api.FileMCPStore{Path: filepath.Join(cfg.API.SnapshotDir, "mcp-clients.json")}
		}
		slog.Info("MCP server on /mcp", "tokens_file", m.TokensFile, "settings", s.MCP.Store != nil)
	}
	{
		// The team brain from GitLab (docs/brain.md): synced by the collector,
		// read here every 30 s; the token typed on Settings goes to a Secret.
		bc := cfg.Brain.WithDefaults()
		rt := brain.NewRuntime(cfg.Brain, version)
		tokFile := bc.TokenFile
		token := func() string {
			b, err := os.ReadFile(tokFile)
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(b))
		}
		s.Brain = &api.BrainConf{Runtime: rt, Token: token, SharedKeyFile: cfg.API.Auth.SessionKeyFile}
		if name := os.Getenv("SANSET_BRAIN_SECRET"); name != "" {
			if st, err := api.InClusterSecret(cfg.API.Settings.Namespace, name); err == nil {
				s.Brain.TokenStore = st
			} else {
				slog.Warn("brain: the token cannot be set from Settings", "err", err)
			}
		} else if cfg.API.Settings.ConfigMap == "" {
			s.Brain.TokenStore = &api.FileTokenStore{Path: tokFile}
		}
		switch {
		case cfg.API.CollectorURL != "":
			go rt.Follow(ctx, cfg.API.CollectorURL, func() string { return brain.Key(token(), cfg.API.Auth.SessionKeyFile) })
		case cfg.Brain.On() && !cfg.Brain.Demo:
			// One process, no collector (dev): sync here.
			sy := brain.NewSyncer(filepath.Join(cfg.API.SnapshotDir, "brain.json"), cfg.Brain)
			go sy.Run(ctx)
			go func() {
				for {
					rt.Set(&brain.State{Status: sy.State().Status, Bundle: sy.State().Bundle})
					select {
					case <-ctx.Done():
						return
					case <-time.After(15 * time.Second):
					}
				}
			}()
		}
	}
	if ev := cfg.API.Events; ev.URL != "" {
		c, err := events.NewLogsQL(events.Read{URL: ev.URL, Username: ev.Username, PasswordFile: ev.PasswordFile,
			BearerTokenFile: ev.BearerTokenFile, CAFile: ev.CAFile, InsecureSkipVerify: ev.InsecureSkipVerify})
		if err != nil {
			slog.Error("events off: VictoriaLogs client", "err", err)
		} else {
			s.Events, s.EventsMaxLines = c, ev.MaxLines
			slog.Info("events from VictoriaLogs", "url", ev.URL)
		}
	}
	if a := cfg.API.Auth; a.Enabled() && !s.Auth.On() {
		// A bad CA or key file at start is fatal, as before; later edits only log.
		if err := s.Auth.Configure(a); err != nil {
			return err
		}
	}
	srv := &http.Server{Addr: cfg.API.Listen, Handler: httpx.IdleReads(s.Handler(), 60*time.Second),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second} // no ReadTimeout/WriteTimeout: uploads and streams run as long as data moves
	// Keep the heavy estate-wide answers loaded after each swap and 5-minute tick (docs/backend.md).
	go s.Warm(ctx)
	// Shutdown makes serve return at once; wait for it to finish the
	// requests in flight before the process exits (net/http Server.Shutdown).
	shutDone := make(chan struct{})
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
		close(shutDone)
	}()
	slog.Info("api listening", "addr", cfg.API.Listen, "https", cfg.API.TLS.Enabled())
	serve := srv.ListenAndServe
	if t := cfg.API.TLS; t.Enabled() {
		// A renewed certificate (tls Secret updated) is served without a restart.
		cr, err := newCertReloader(t.CertFile, t.KeyFile)
		if err != nil {
			return fmt.Errorf("api.tls: %w", err)
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: cr.get}
		serve = func() error { return srv.ListenAndServeTLS("", "") }
	}
	if err := serve(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-shutDone
	select { // let another replica take the incidents over at once
	case <-incDone:
	case <-time.After(6 * time.Second):
	}
	return nil
}

// goMemLimit returns the Go soft memory limit to set: 85% of the container's
// memory limit, which the Helm chart passes in SANSET_MEMORY_LIMIT (bytes,
// from resourceFieldRef). The rest is for SQLite's own allocations and
// mapped pages, which the Go runtime does not count. 0 = leave it alone
// (GOMEMLIMIT set explicitly, or no limit given).
func goMemLimit(getenv func(string) string) int64 {
	if getenv("GOMEMLIMIT") != "" {
		return 0
	}
	n, err := strconv.ParseInt(getenv("SANSET_MEMORY_LIMIT"), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n / 100 * 85
}

func firstNonEmpty(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
	}
	return ""
}
