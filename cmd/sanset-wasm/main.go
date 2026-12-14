//go:build js && wasm

// Command sanset-wasm is the clickable browser demo: the real `sanset api`
// handlers, the demo estate (internal/demo) and its fake metrics, all running
// inside the page. SQLite is SQLite's own WebAssembly build (internal/sqlitejs).
// The UI's fetch("/api/...") calls are routed to sansetFetch instead of a server.
// A developer tool, like sanset-demo: the chart and the air-gap bundle never ship it.
//
//	make demo-web   # builds web/dist-demo
package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"syscall/js"
	"time"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/brain"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/memory"
	"github.com/peleg2312/sanset/internal/topology"
)

var handler http.Handler

func main() {
	gcTune()
	js.Global().Set("sansetBoot", js.FuncOf(func(_ js.Value, args []js.Value) any {
		vms, hosts, prebuilt, progress := args[0].Int(), args[1].Int(), args[2].Bool(), args[3]
		return promise(func() (any, error) { return boot(vms, hosts, prebuilt, progress) })
	}))
	js.Global().Set("sansetFetch", js.FuncOf(func(_ js.Value, args []js.Value) any {
		method, url, body, practice := args[0].String(), args[1].String(), "", ""
		if len(args) > 2 && args[2].Type() == js.TypeString {
			body = args[2].String()
		}
		if len(args) > 4 && args[4].Type() == js.TypeString {
			practice = args[4].String() // a game day's practice view (docs/gamedays.md)
		}
		// done, when given, is called with the answer from Go itself. A promise
		// only settles once Go yields to the JS event loop, which it does not
		// while any other request is still being worked on: every answer then
		// waited for the slowest one. The worker's done posts it to the page at once.
		if len(args) > 3 && args[3].Type() == js.TypeFunction {
			done := args[3]
			go func() {
				v, err := serve(method, url, body, practice)
				if err != nil {
					done.Invoke(js.Null(), err.Error())
					return
				}
				done.Invoke(js.ValueOf(v))
			}()
			return nil
		}
		return promise(func() (any, error) { return serve(method, url, body, practice) })
	}))
	if cb := js.Global().Get("sansetLoaded"); cb.Type() == js.TypeFunction {
		cb.Invoke()
	}
	select {}
}

// promise runs fn off the JS event loop and resolves with its answer.
func promise(fn func() (any, error)) js.Value {
	return js.Global().Get("Promise").New(js.FuncOf(func(_ js.Value, a []js.Value) any {
		resolve, reject := a[0], a[1]
		go func() {
			v, err := fn()
			if err != nil {
				reject.Invoke(err.Error())
				return
			}
			resolve.Invoke(v)
		}()
		return nil
	}))
}

// boot makes the estate and the API. With prebuilt, the page has already put
// a topology.db built by `sanset-demo -vms N -hosts M` (same estate) at /topology.db,
// which loads much faster than building it here.
func boot(vms, hosts int, prebuilt bool, progress js.Value) (any, error) {
	say := func(s string) {
		if progress.Type() == js.TypeFunction {
			progress.Invoke(s)
		}
	}
	t0 := time.Now()
	say(fmt.Sprintf("Generating %d VMs on %d ESXi hosts…", vms, hosts))
	e := demo.Build(demo.Scale{VCenters: demo.Full.VCenters, Hosts: hosts, VMs: vms})
	const db = "/topology.db"
	if !prebuilt {
		say("Building the topology snapshot (SQLite)…")
		st, err := topology.BuildInPlace(context.Background(), db, e.Exports, e.Inputs)
		if err != nil {
			return nil, fmt.Errorf("build topology: %w", err)
		}
		log.Printf("topology built in %v: %+v", st.Duration.Round(time.Millisecond), st)
	}
	if prebuilt {
		// The prebuilt snapshot dates from the demo's build; the metrics are made for now.
		if err := rebase(db); err != nil {
			return nil, err
		}
	}
	say("Opening the API…")
	// One thread for the whole API: refresh estate-wide answers every 10
	// minutes, not every minute (the made-up metrics barely move).
	api.SetCacheTimes(10*time.Minute, time.Hour)
	snaps := &api.Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		return nil, err
	}
	srcs, cfg := sources(e)
	metrics := &demo.Metrics{E: e, Sources: srcs}
	s := &api.Server{
		Snaps:   snaps,
		Sources: api.SourceList(cfg),
		Owners:  demo.OwnerRules,
		Metrics: &api.VMClient{URL: "http://metrics.demo", Direct: metrics},
		// The 20 s store: DirectVC's VMs every 20 s (api/fine.go).
		Fine: []*api.VMClient{{URL: "http://fine.demo", Direct: demo.Fine{M: metrics}}},
		// On-demand reads (flow LUNs, device latency) go to a fake collector.
		CollectorURL:    "http://collector.demo",
		CollectorClient: &http.Client{Transport: local{&demo.OnDemand{M: metrics}}},
		// Syslog events: made-up lines about this estate (no VictoriaLogs).
		Events: demo.Events(e),
	}
	for _, x := range e.WhatIfExamples() {
		s.WhatIfExamples = append(s.WhatIfExamples, api.WhatIfExample{Title: x.Title, Req: api.WhatIfReq{Objects: x.Objects, Action: x.Action,
			Target: x.Target, Cluster: x.Cluster, Factor: x.Factor, IOPS: x.IOPS, MBs: x.MBs, SizeGB: x.SizeGB}})
	}
	// Settings: anyone may change them in the demo; changes stay in this tab.
	base := &config.Config{Sources: cfg}
	base.API.Owners = demo.OwnerRules
	base.API.VMAuthURL = "http://metrics.demo"
	base.Metrics.Harvest.SameDB = true // the demo serves Harvest's metrics itself
	base.API.MetricsDB = config.MetricsDB{Mode: config.MetricsBuiltin, Replicas: 2, Retention: "1y", Dedup: "1m", MinFreeDisk: "60GB", DiskSize: "300Gi", Release: "sanset", Namespace: "sanset"}
	for i := range base.Sources {
		base.Sources[i].Username, base.Sources[i].PasswordEnv = "ro", "DEMO_PW"
	}
	// Findings lifecycle and end dates (docs/triage.md, docs/expiry.md).
	if t, err := snaps.Get(); err == nil {
		fs, _ := t.Findings(context.Background(), "")
		base.API.Triage = demo.Triage(e, fs, time.Now())
	}
	base.API.Expiries = demo.Expiries(time.Now())
	base.API.ClusterCerts.Demo = true // made-up k3s certificates (docs/expiry.md)
	s.SetTriage(base.API.Triage)
	s.SetExpiries(base.API.Expiries)
	// The team brain: a built-in sample repository and in-process fake MCP servers.
	base.Brain = config.Brain{Demo: true}
	rt := brain.NewRuntime(base.Brain, "demo")
	s.Brain = &api.BrainConf{Runtime: rt, Token: func() string { return "" }}
	s.MCP = &api.MCPConfig{Store: &api.MemMCPStore{}, Version: "demo"} // Settings > MCP server: tokens in this tab's memory
	s.Settings = &api.SettingsConf{Demo: true, Store: &api.MemStore{}, Creds: &api.MemCredStore{}, Apply: func(c *config.Config) { s.ApplyConfig(c); rt.Apply(c.Brain) },
		Base: func() (*config.Config, error) { return base, nil }}
	// Team state in its own store (docs/triage.md), here in this tab's memory:
	// the demo's triage is moved into it as on a real first start.
	team := make([]api.SettingsStore, api.TeamShards)
	for i := range team {
		team[i] = &api.MemStore{}
	}
	s.Team = s.NewTeamStore(team, config.TeamStore{})
	s.StartTeam(context.Background(), false)
	// Incidents: a week of made-up history in this tab's memory; the live
	// cycle then groups the demo's root causes on the first visit.
	s.Incidents = &api.IncidentConf{Engine: &incidents.Engine{Store: &api.MemStore{}, Self: "demo"}, Tokens: []string{"demo"},
		Seed: e.IncidentHistory(time.Now())}
	// Saved change plans: the demo's samples, kept in this tab.
	s.Plans = &api.PlanBook{Store: &api.MemStore{}, Seed: func() []api.SavedPlan {
		var out []api.SavedPlan
		built := time.Now()
		if ref, err := snaps.Acquire(); err == nil {
			if sum, err := ref.Snap.Summary(context.Background()); err == nil {
				if t, err := time.Parse(time.RFC3339, sum.BuiltAt); err == nil {
					built = t
				}
			}
			ref.Release()
		}
		for _, p := range e.SamplePlans(built, time.Now()) {
			out = append(out, api.SavedPlan{ID: p.ID, Ticket: p.Ticket, Text: p.Text, From: p.From, To: p.To, By: p.By, Saved: time.Now()})
		}
		return out
	}}
	// Team views: the demo's three samples, kept in this tab.
	s.Views = &api.ViewBook{Store: &api.MemStore{}, Seed: func() []api.SavedView {
		var out []api.SavedView
		for _, v := range e.SampleViews() {
			out = append(out, api.SavedView{ID: v.ID, Name: v.Name, Path: v.Path, Query: v.Query, By: v.By, Saved: time.Now().UTC(), Watch: v.Watch})
		}
		return out
	}}
	// The migration tracker's sample (docs/migration.md), kept in this tab.
	s.SetMigrations(&api.MigrationBook{Store: &api.MemStore{}, Seed: func() []api.Migration {
		sm, ok := e.SampleMigration(time.Now())
		if !ok {
			return nil
		}
		return []api.Migration{{ID: "demo-web", Name: sm.Name, Old: []api.MigArray{{Platform: "powermax", Name: sm.Old}},
			New: []api.MigArray{{Platform: "powermax", Name: sm.New}}, Created: sm.Created, By: "demo"}}
	}})
	// Incident memory: past incidents built like today's, closed out with
	// fixes, and a few notes, so "Seen before" and a runbook draft show.
	s.Memory = &api.MemoryConf{Engine: &memory.Engine{Store: &api.MemStore{}}, Seed: e.MemoryWithTuner()}
	// Investigations: in this tab's memory; without a model, SANset's rules only.
	s.Investigations = &api.InvestigateConf{Book: &investigate.Book{Store: &api.MemStore{}}}
	handler = s.Handler()
	// The QoS tier plan reads 30 days of every VM (~10 s on this one thread):
	// load it once the first page has its answers, before anyone opens QoS.
	go func() {
		time.Sleep(20 * time.Second)
		s.WarmQoS(context.Background())
	}()
	return fmt.Sprintf("ready in %.1fs", time.Since(t0).Seconds()), nil
}

// rebase moves the prebuilt snapshot's times to now (demo.Rebase), so a demo
// published days after its build does not say "Data 57 h old" and keeps its
// zoning and masking changes in the last 24 h, next to the metrics' incidents.
func rebase(path string) error {
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	d, err := demo.Rebase(context.Background(), db, time.Now())
	if err != nil {
		return err
	}
	log.Printf("topology times moved by %v", d.Round(time.Second))
	return nil
}

// sources is the same source list sanset-demo writes into its config.
func sources(e *demo.Estate) ([]demo.Source, []config.Source) {
	var srcs []demo.Source
	var cfg []config.Source
	add := func(typ, name string, every time.Duration) {
		srcs = append(srcs, demo.Source{Type: typ, Name: name})
		cfg = append(cfg, config.Source{Type: typ, Name: name, URL: "https://" + name + ".example.local", Interval: config.Duration{Duration: every}})
	}
	add("aria", "aria-01", 5*time.Minute)
	add("aria", "aria-02", 5*time.Minute)
	add("vcenter", demo.DirectSource, 5*time.Minute) // one vCenter read directly, not through Aria (demo/vcdirect.go)
	for i := 1; i <= 5; i++ {
		add("unisphere", fmt.Sprintf("unis%02d", i), 5*time.Minute)
		cfg[len(cfg)-1].Unisphere.PerfSource, cfg[len(cfg)-1].Unisphere.PerfSourceArrays = e.TelemetrySetting(cfg[len(cfg)-1].Name) // demo/telemetry.go
	}
	for _, sw := range e.MDS {
		add("mds", sw, 5*time.Minute)
	}
	add("ucs", "ucs-central", 24*time.Hour)
	for _, n := range demo.PFSystems {
		add("powerflex", n, 5*time.Minute)
	}
	for _, n := range demo.OCPClusters {
		add("openshift", n, time.Hour)
	}
	return srcs, cfg
}

// local is an http.RoundTripper that calls a handler in this process.
type local struct{ h http.Handler }

func (l local) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	l.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

// serve answers one UI request: {status, body}.
func serve(method, url, body, practice string) (any, error) {
	if handler == nil {
		return nil, fmt.Errorf("demo not booted")
	}
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Accept", "application/json")
	if practice != "" {
		req.Header.Set("X-SANset-Practice", practice)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Body)
	ct := rec.Header().Get("Content-Type")
	if strings.Contains(ct, "spreadsheetml") || strings.HasPrefix(ct, "application/octet-stream") {
		// Binary (the estate export): bytes, not a string, or the page gets mangled UTF-8.
		u := js.Global().Get("Uint8Array").New(len(b))
		js.CopyBytesToJS(u, b)
		return map[string]any{"status": rec.Code, "body": u, "type": ct}, nil
	}
	return map[string]any{"status": rec.Code, "body": string(b), "type": ct}, nil
}

// gcTune: the collector runs on the page's one thread, so every cycle
// stops the API; most of the heap is the snapshot's long-lived caches. Let
// the heap grow further between cycles, with a ceiling well under what a tab may use.
func gcTune() {
	pct := 400
	if v := js.Global().Get("sansetGOGC"); v.Type() == js.TypeNumber {
		pct = v.Int()
	}
	debug.SetGCPercent(pct)
	debug.SetMemoryLimit(1536 << 20)
}
