// Command sanset-demo builds a made-up estate at the real site's scale and
// serves fake metrics for it, so the UI can be developed and screenshotted
// without any source. It is a developer tool: the chart and bundle never ship it.
//
//	sanset-demo -out /tmp/demo -listen 127.0.0.1:8428
//	sanset api -config /tmp/demo/config.yaml
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/memory"
	"github.com/peleg2312/sanset/internal/topology"
)

func main() {
	out := flag.String("out", "demo-data", "folder for topology.db and config.yaml")
	listen := flag.String("listen", "127.0.0.1:8428", "fake metrics address (empty: build only)")
	vms := flag.Int("vms", demo.Full.VMs, "VMs")
	hosts := flag.Int("hosts", demo.Full.Hosts, "ESXi hosts")
	history := flag.Bool("history", true, "build a week of change history first (one build per past change)")
	apiListen := flag.String("api-listen", "127.0.0.1:8081", "listen address written into config.yaml")
	flag.Parse()

	t0 := time.Now()
	scale := demo.Scale{VCenters: demo.Full.VCenters, Hosts: *hosts, VMs: *vms}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	db := filepath.Join(*out, "topology.db")
	// A week of change history first: the estate as it was before each change.
	_ = os.Remove(db)
	now := time.Now().Truncate(time.Minute)
	if *history {
		for _, p := range demo.Past(now) {
			past := demo.Build(scale)
			p.Shape(past)
			past.Inputs.At = p.At
			if _, err := topology.Build(context.Background(), db, past.Exports, past.Inputs); err != nil {
				log.Fatal(err)
			}
		}
	}
	e := demo.Build(scale)
	e.Inputs.At = now
	st, err := topology.Build(context.Background(), db, e.Exports, e.Inputs)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("built %s in %v: %+v", db, time.Since(t0).Round(time.Millisecond), st)

	// Saved change plans for the follow-up page (plans.json next to settings.yaml).
	{
		type plan struct {
			ID, Ticket, Text, By string
			From, To, Saved      time.Time
		}
		var ps []plan
		for _, p := range e.SamplePlans(now, now) {
			ps = append(ps, plan{p.ID, p.Ticket, p.Text, p.By, p.From, p.To, now})
		}
		b, _ := json.Marshal(map[string]any{"plans": ps})
		if err := os.WriteFile(filepath.Join(*out, "plans.json"), b, 0o644); err != nil {
			log.Fatal(err)
		}
	}
	// Team views (views.json next to settings.yaml, docs/views.md).
	{
		var vs []map[string]any
		for _, v := range e.SampleViews() {
			vs = append(vs, map[string]any{"ID": v.ID, "Name": v.Name, "Path": v.Path, "Query": v.Query, "By": v.By, "Saved": now, "Watch": v.Watch})
		}
		b, _ := json.Marshal(map[string]any{"views": vs})
		if err := os.WriteFile(filepath.Join(*out, "views.json"), b, 0o644); err != nil {
			log.Fatal(err)
		}
	}
	// Team state (docs/triage.md): team/ next to settings.yaml. Start it
	// empty, so this run's triage (written into config.yaml below) moves in.
	if err := os.RemoveAll(filepath.Join(filepath.Dir(db), "team")); err != nil {
		log.Fatal(err)
	}
	// The migration tracker's sample (docs/migration.md): migrations.json next to settings.yaml.
	if sm, ok := e.SampleMigration(now); ok {
		b, _ := json.Marshal(map[string]any{"migrations": []map[string]any{{"ID": "demo-web", "Name": sm.Name, "By": "demo", "Created": sm.Created,
			"Old": []map[string]string{{"Platform": "powermax", "Name": sm.Old}}, "New": []map[string]string{{"Platform": "powermax", "Name": sm.New}}}}})
		if err := os.WriteFile(filepath.Join(*out, "migrations.json"), b, 0o644); err != nil {
			log.Fatal(err)
		}
	}
	var srcs []demo.Source
	var cfg strings.Builder
	cfg.WriteString("metrics: {harvest: {same_db: true}}\n") // the demo serves Harvest's metrics itself
	cfg.WriteString("brain: {demo: true}\n")                 // a sample team brain with in-process fake MCP servers
	// collector_url only serves on-demand reads here (flow LUNs, device latency): topology_path wins for the snapshot.
	fmt.Fprintf(&cfg, "api:\n  listen: %q\n  topology_path: %q\n  vmauth_url: http://%s\n  collector_url: http://%s\n", *apiListen, db, *listen, *listen)
	fmt.Fprintf(&cfg, "  fine_read_urls: [http://%s/fine]\n", *listen)
	// Settings screen: anyone may change settings in this local demo; changes go next to the topology.
	// Syslog events: a fake VictoriaLogs query API on the same address (made-up lines).
	fmt.Fprintf(&cfg, "  events: {url: http://%s}\n", *listen)
	fmt.Fprintf(&cfg, "  settings: {editors: everyone, file: %q}\n", filepath.Join(filepath.Dir(db), "settings.yaml"))
	// Settings > System: made-up upgrades (a history, and a ~20 s run for any upload).
	cfg.WriteString("  upgrade: {demo: true}\n")
	// Incidents next to the topology; Grafana (or curl) may post alerts with the token "demo".
	tok := filepath.Join(*out, "grafana-webhook-token")
	if err := os.WriteFile(tok, []byte("demo\n"), 0o600); err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(&cfg, "  incidents: {file: %q, webhook_token_file: %q}\n", filepath.Join(*out, "incidents.state"), tok)
	cfg.WriteString("  advisories: {demo: true}\n") // a sample advisory pack (docs/advisories.md)
	fmt.Fprintf(&cfg, "  memory: {file: %q}\n", filepath.Join(*out, "memory.state"))
	// The rule tuner's three confirmed director overloads (docs/rule-tuner.md), once per memory file.
	if mp := filepath.Join(*out, "memory.state"); !fileExists(mp) {
		eng := &memory.Engine{Store: &api.FileStore{Path: mp}}
		if _, err := eng.Update(context.Background(), func(st *memory.State) (bool, error) {
			for _, r := range e.TunerRecords(time.Now()) {
				st.Records = append(st.Records, &r)
			}
			return true, nil
		}); err != nil {
			log.Printf("memory: tuner demo records: %v", err)
		}
	}
	fmt.Fprintf(&cfg, "  investigations: {file: %q}\n", filepath.Join(*out, "investigations.state"))
	cfg.WriteString("  owners:\n")
	for _, o := range demo.OwnerRules {
		fmt.Fprintf(&cfg, "    - {match: %q, owner: %q}\n", o.Match, o.Owner)
	}
	// Findings lifecycle and end dates (docs/triage.md, docs/expiry.md): JSON is YAML.
	if snap, err := topology.Open(db); err == nil {
		fs, _ := snap.Findings(context.Background(), "")
		tj, _ := json.Marshal(demo.Triage(e, fs, time.Now()))
		snap.Close()
		fmt.Fprintf(&cfg, "  triage: %s\n", tj)
	}
	ej, _ := json.Marshal(demo.Expiries(time.Now()))
	fmt.Fprintf(&cfg, "  expiries: %s\n", ej)
	// Made-up k3s certificates (docs/expiry.md).
	cfg.WriteString("  cluster_certs: {demo: true}\n")
	cfg.WriteString("\n" + demo.SitesYAML()) // data centers (docs/sites.md)
	cfg.WriteString("\nsources:\n")
	add := func(typ, name, extra string) {
		srcs = append(srcs, demo.Source{Type: typ, Name: name})
		fmt.Fprintf(&cfg, "  - {name: %s, type: %s, url: https://%s.example.local, username: ro, password_env: DEMO_PW, budget: {max_sessions: 1, max_calls_per_second: 5}%s}\n", name, typ, name, extra)
	}
	add("aria", "aria-01", "")
	add("aria", "aria-02", "")
	add("vcenter", demo.DirectSource, "") // one vCenter read directly, not through Aria (demo/vcdirect.go)
	for i := 1; i <= 5; i++ {
		add("unisphere", fmt.Sprintf("unis%02d", i), e.TelemetryYAML(fmt.Sprintf("unis%02d", i))) // PowerMax telemetry setting (demo/telemetry.go)
	}
	for _, sw := range e.MDS {
		add("mds", sw, fmt.Sprintf(", mds: {fabric: %s}", strings.ToUpper(sw[4:5])))
	}
	add("ucs", "ucs-central", ", interval: 24h")
	for _, n := range demo.PFSystems {
		add("powerflex", n, "")
	}
	for _, n := range demo.OCPClusters {
		add("openshift", n, ", interval: 1h")
	}
	if err := os.WriteFile(filepath.Join(*out, "config.yaml"), []byte(cfg.String()), 0o644); err != nil {
		log.Fatal(err)
	}
	if *listen == "" {
		return
	}
	m := &demo.Metrics{E: e, Sources: srcs}
	mux := http.NewServeMux()
	mux.Handle("/ondemand/", &demo.OnDemand{M: m})
	mux.Handle("/fine/", demo.Fine{M: m})             // the 20 s store (api.fine_read_urls)
	mux.Handle("/fingerprints", &demo.OnDemand{M: m}) // workload fingerprints (the collector's)
	mux.Handle("/fingerprints.json", &demo.OnDemand{M: m})
	mux.Handle("/fingerprints/", &demo.OnDemand{M: m})
	mux.Handle("/select/logsql/query", &events.FakeLogsQL{Store: demo.Events(e)})
	mux.Handle("/", m)
	log.Printf("fake metrics and on-demand reads on http://%s", *listen)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

// fileExists: path is there (a missing or unreadable file is not).
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
