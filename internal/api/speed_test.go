package api

// The speed check over every GET route (docs/testing.md, "Speed check over
// every route"): every GET pattern registered on the router (read from the
// router itself, not a hand list), its path and query parameters filled with
// real targets from the estate (a VM, a LUN, an array, a switch, a port, a
// host, an incident...), asked once to warm, then timed. A page answers
// within speedBudget; the exports have their own budget (speedExceptions).
//
//	go test ./internal/api -run TestSpeedEveryRoute -v -timeout 30m
//
// SANSET_SPEED_URL=http://host:port sends the same routes and fills to a
// running api over HTTP instead of the in-process demo estate
// (scripts/fullscale-smoke.sh). It only reads: it never starts a game or an
// investigation there, so their per-id routes are skipped when none exist.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/brain"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/memory"
	"github.com/peleg2312/sanset/internal/topology"
)

// speedBudget is a page's warm answer limit (CLAUDE.md: < 300 ms at full scale).
const speedBudget = 300 * time.Millisecond

// speedExceptions are the routes with their own budget, and why.
var speedExceptions = map[string]struct {
	budget time.Duration
	why    string
}{
	"GET /api/export/estate.xlsx":    {4 * time.Second, "the whole estate as an Excel workbook (5 MB at full scale): a download, built on each click (the 30-day profile is kept per hour)"},
	"GET /api/export/estate/{sheet}": {3 * time.Second, "one sheet of the workbook as CSV: a download"},
	"GET /metrics":                   {time.Second, "Prometheus text for Grafana's scrape (1.8 MB at full scale), not a page"},
}

// speedSkip are routes the check does not time, and why.
var speedSkip = map[string]string{
	"GET /":                              "the UI's files (not served by the test server)",
	"GET /api/vms/{vc}/{name}/live":      "a live stream: it answers until the page closes",
	"GET /api/brain/live":                "a live stream: it answers until the page closes",
	"GET /api/system/upgrade/parts/{id}": "an upload in progress only (passed on to the upgrade agent)",
	"GET /mcp":                           "the MCP server's event stream",
}

// speedCodes are routes that may answer other than 200, and why.
var speedCodes = map[string]struct {
	codes []int
	why   string
}{
	"GET /api/system/upgrade/check":      {[]int{404}, "404 while upgrades from the UI are off (api.upgrade.enabled)"},
	"GET /readyz":                        {[]int{503}, "503 until the first warm pass ended (a remote api may still be warming)"},
	"GET /api/me":                        {[]int{401}, "401 without a session when sign-in is on"},
	"GET /api/gameday/runs/{id}/check":   {[]int{403}, "403 while the player's simulated game runs (SANset's answer shows at the end)"},
	"GET /api/ai/activity":               {[]int{403}, "403 when the signed-in smoke user is not a SANset admin (full-scale run over HTTP)"},
	"GET /api/luns/{naa}/device-latency": {[]int{404}, "404 when the picked LUN is not a PowerMax device Unisphere reports per device"},
	"GET /api/fingerprints":              {[]int{503}, "503 until the first fingerprint run, within an hour of the collector's start (fresh full-scale estate)"},
}

// speedFills are the URLs for routes that need path or query parameters,
// with {target} placeholders (pickTargets). A route not listed and without
// path parameters is asked as the UI asks it first (warmPaths), else bare.
var speedFills = map[string]string{
	"GET /api/vms/{vc}/{name}":                      "/api/vms/{vc}/{vm}",
	"GET /api/vms/{vc}/{name}/arrayview":            "/api/vms/{vc}/{vm}/arrayview",
	"GET /api/vms/{vc}/{name}/budget":               "/api/vms/{vc}/{vm}/budget",
	"GET /api/vms/{vc}/{name}/diagnosis":            "/api/vms/{vc}/{vm}/diagnosis",
	"GET /api/vms/{vc}/{name}/hops":                 "/api/vms/{vc}/{vm}/hops",
	"GET /api/vms/{vc}/{name}/latency":              "/api/vms/{vc}/{vm}/latency?range=6h",
	"GET /api/vms/{vc}/{name}/rises":                "/api/vms/{vc}/{vm}/rises",
	"GET /api/vsphere/vm-disks":                     "/api/vsphere/vm-disks?vc={vc}&vm={vm}",
	"GET /api/vms/{vc}/{name}/pflexlimits":          "/api/vms/{pfvc}/{pfvm}/pflexlimits",
	"GET /api/hosts/{vc}/{name}":                    "/api/hosts/{hvc}/{host}",
	"GET /api/hosts/{vc}/{name}/aria-paths":         "/api/hosts/{hvc}/{host}/aria-paths",
	"GET /api/hosts/{vc}/{name}/target-ports":       "/api/hosts/{hvc}/{host}/target-ports",
	"GET /api/hosts/{vc}/{name}/ucs-links":          "/api/hosts/{hvc}/{host}/ucs-links",
	"GET /api/luns/{naa}":                           "/api/luns/{naa}",
	"GET /api/luns/{naa}/device-latency":            "/api/luns/{naa}/device-latency",
	"GET /api/luns/{naa}/health":                    "/api/luns/{naa}/health",
	"GET /api/luns/{naa}/latency":                   "/api/luns/{naa}/latency?range=6h",
	"GET /api/luns/{naa}/load":                      "/api/luns/{naa}/load",
	"GET /api/luns/{naa}/netapp-qos":                "/api/luns/{nalun}/netapp-qos",
	"GET /api/arrays/{name}":                        "/api/arrays/{array}",
	"GET /api/fabric/{switch}":                      "/api/fabric/{switch}",
	"GET /api/fabric/{switch}/config":               "/api/fabric/{switch}/config",
	"GET /api/fabric/{switch}/hardware":             "/api/fabric/{switch}/hardware",
	"GET /api/fabric/fi/{domain}/{side}":            "/api/fabric/fi/{fidomain}/{fiside}",
	"GET /api/fabric/fi-load":                       "/api/fabric/fi-load?switch={switch}",
	"GET /api/fabric/port-history":                  "/api/fabric/port-history?switch={switch}&port={port}&range=24h",
	"GET /api/fabric/port-load":                     "/api/fabric/port-load?switch={switch}&port={port}",
	"GET /api/fabric/zones/detail":                  "/api/fabric/zones/detail?fabric={zfabric}&vsan={zvsan}&zone={zone}&site={zsite}",
	"GET /api/flows/luns":                           "/api/flows/luns?switch={fswitch}&fabric={ffabric}&side={fside}&port={fport}&vsan={fvsan}&initiator={finit}",
	"GET /api/impact":                               "/api/impact?kind=switch&value={switch}&limit=15",
	"GET /api/contention":                           "/api/contention?kind=vm&vc={vc}&name={vm}",
	"GET /api/groupstats":                           "/api/groupstats?g={array}/{sg}",
	"GET /api/lunstats":                             "/api/lunstats?l={naa}",
	"GET /api/lunload":                              "/api/lunload?l={naa}",
	"GET /api/vmstats":                              "/api/vmstats?vm={vc}/{vm}",
	"GET /api/search":                               "/api/search?q={vm}",
	"GET /api/obj/{kind}":                           "/api/obj/pmax-sg?array={array}&sg={sg}&range=6h",
	"GET /api/timemachine/{kind}/{key...}":          "/api/timemachine/vm/{vc}/{vm}?at={dayago}",
	"GET /api/export/estate/{sheet}":                "/api/export/estate/vms.csv",
	"GET /api/incidents/{id}":                       "/api/incidents/{incident}",
	"GET /api/incidents/{id}/layers":                "/api/incidents/{incident}/layers",
	"GET /api/memory/similar":                       "/api/memory/similar?incident={incident}&limit=5",
	"GET /api/memory/runbooks/{key}":                "/api/memory/runbooks/{runbook}",
	"GET /api/checks/{id}":                          "/api/checks/{check}",
	"GET /api/fingerprints/{kind}/{system}/{id...}": "/api/fingerprints/{fpkind}/{fpsys}/{fpid}",
	"GET /api/health/scores/{kind}/{name...}":       "/api/health/scores/{hkind}/{hname}",
	"GET /api/plans/{id}":                           "/api/plans/{plan}",
	"GET /api/investigations/{id}":                  "/api/investigations/{inv}",
	"GET /api/gameday/plan":                         "/api/gameday/plan?scenario={scenario}&vm={vc}/{vm}&mode=sim",
	"GET /api/gameday/replay":                       "/api/gameday/replay?vm={vc}/{vm}&from={hourago}&to={now}",
	"GET /api/gameday/runs/{id}":                    "/api/gameday/runs/{run}",
	"GET /api/gameday/runs/{id}/check":              "/api/gameday/runs/{run}/check",
	"GET /api/gameday/runs/{id}/lab":                "/api/gameday/runs/{run}/lab",
	"GET /api/ocp/pvs/why":                          "/api/ocp/pvs/why?cluster={ocp}&pv={pv}",
	"GET /api/brain/file":                           "/api/brain/file?path={brainfile}",
	"GET /api/advisories/docs/{id}":                 "/api/advisories/docs/{advdoc}",
	"GET /api/system/upgrade/check":                 "/api/system/upgrade/check?size=1000",
	"GET /api/arrays/{name}/decommission":           "/api/arrays/{array}/decommission",
	"GET /api/arrays/{name}/decommission/devices":   "/api/arrays/{array}/decommission/devices",
	"GET /api/hosts/{vc}/{name}/paths/io":           "/api/hosts/{hvc}/{host}/paths/io?range=1h",
	"GET /api/hosts/{vc}/{name}/paths/live":         "/api/hosts/{hvc}/{host}/paths/live",
	"GET /api/migrations/{id}":                      "/api/migrations/{migration}",
	"GET /api/migrations/{id}/csv":                  "/api/migrations/{migration}/csv",
	"GET /api/ticket":                               "/api/ticket?kind=incident&id={incident}",
}

// routeMuxPatterns reads every pattern registered on mux from the router
// itself: http.ServeMux keeps them in its routing tree and has no public
// list. It fails loudly if the standard library's layout changes.
func routeMuxPatterns(t testing.TB, h http.Handler) []string {
	t.Helper()
	mux, ok := h.(*http.ServeMux)
	if !ok {
		t.Fatalf("routes: %T is not a *http.ServeMux", h)
	}
	tree := reflect.ValueOf(mux).Elem().FieldByName("tree")
	if !tree.IsValid() {
		t.Fatal("routes: http.ServeMux has no routing tree (Go changed its layout): update routeMuxPatterns")
	}
	seen := map[string]bool{}
	var walk func(n reflect.Value)
	node := func(v reflect.Value) {
		if v.IsValid() && !v.IsNil() {
			walk(v.Elem())
		}
	}
	walk = func(n reflect.Value) {
		if p := n.FieldByName("pattern"); p.IsValid() && !p.IsNil() {
			seen[p.Elem().FieldByName("str").String()] = true
		}
		if ch := n.FieldByName("children"); ch.IsValid() {
			if s := ch.FieldByName("s"); s.IsValid() {
				for i := range s.Len() {
					node(s.Index(i).FieldByName("value"))
				}
			}
			if m := ch.FieldByName("m"); m.IsValid() {
				for it := m.MapRange(); it.Next(); {
					node(it.Value())
				}
			}
		}
		node(n.FieldByName("multiChild"))
		node(n.FieldByName("emptyChild"))
	}
	walk(tree)
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	if len(out) < 50 {
		t.Fatalf("routes: found only %d patterns in the router (Go changed its layout?)", len(out))
	}
	return out
}

// TestRouteMuxPatterns: the router walk finds every route the source
// registers, and every fill names a real route.
func TestRouteMuxPatterns(t *testing.T) {
	s := &Server{Snaps: &Snapshots{}}
	s.Handler()
	got := routeMuxPatterns(t, s.inner)
	for _, p := range routePatterns(t) {
		if p == "POST /api/login" || p == "POST /api/logout" || p == "GET /api/me" {
			continue // with sign-in only
		}
		if !slices.Contains(got, p) {
			t.Errorf("router walk missed %q", p)
		}
	}
	for p := range speedFills {
		if !slices.Contains(got, p) {
			t.Errorf("speedFills names %q: no such route", p)
		}
	}
}

// speedGetter asks one path and returns status, body and time taken.
type speedGetter func(path string) (int, []byte, time.Duration)

func inProcessGetter(h http.Handler) speedGetter {
	return func(p string) (int, []byte, time.Duration) {
		t0 := time.Now()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		return rec.Code, rec.Body.Bytes(), time.Since(t0)
	}
}

func remoteGetter(base string) speedGetter {
	cl := &http.Client{Timeout: 2 * time.Minute}
	return func(p string) (int, []byte, time.Duration) {
		t0 := time.Now()
		res, err := cl.Get(strings.TrimRight(base, "/") + p)
		if err != nil {
			return 0, []byte(err.Error()), time.Since(t0)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		return res.StatusCode, b, time.Since(t0)
	}
}

// jpath walks a decoded JSON value: a string key (any case) or a list index.
func jpath(v any, keys ...any) any {
	for _, k := range keys {
		switch k := k.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			x, ok := m[k]
			if !ok {
				for mk, mv := range m {
					if strings.EqualFold(mk, k) {
						x = mv
					}
				}
			}
			v = x
		case int:
			l, ok := v.([]any)
			if !ok || k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func jstr(v any, keys ...any) string {
	switch x := jpath(v, keys...).(type) {
	case string:
		return x
	case float64:
		return fmt.Sprint(x)
	}
	return ""
}

// pickTargets asks the api for one real object of each kind.
func pickTargets(t testing.TB, get speedGetter) map[string]string {
	t.Helper()
	ask := func(p string) any {
		code, b, _ := get(p)
		if code != 200 {
			t.Logf("targets: %s: %d %.200s", p, code, b)
			return nil
		}
		var v any
		json.Unmarshal(b, &v)
		return v
	}
	tg := map[string]string{}
	set := func(k, v string) {
		if v != "" {
			tg[k] = v
		}
	}
	now := time.Now().UTC().Truncate(time.Minute)
	set("now", now.Format(time.RFC3339))
	set("hourago", now.Add(-time.Hour).Format(time.RFC3339))
	set("dayago", now.Add(-24*time.Hour).Format(time.RFC3339))
	vms := ask("/api/vms?sort=-lat&offset=0&limit=1")
	set("vc", jstr(vms, "Rows", 0, "VC"))
	set("vm", jstr(vms, "Rows", 0, "Name"))
	hosts := ask("/api/hosts?sort=name&offset=0&limit=1")
	set("hvc", jstr(hosts, "Rows", 0, "VC"))
	set("host", jstr(hosts, "Rows", 0, "Name"))
	luns := ask("/api/luns?sort=-lat&offset=0&limit=1")
	set("naa", jstr(luns, "Rows", 0, "NAA"))
	set("array", jstr(luns, "Rows", 0, "Array"))
	set("sg", jstr(luns, "Rows", 0, "Group"))
	if l, ok := jpath(ask("/api/arrays?platform=ontap"), "Arrays").([]any); ok { // a NetApp LUN (netapp-qos)
		for _, a := range l {
			if n, _ := jpath(a, "LUNs").(float64); n > 0 {
				set("nalun", jstr(ask("/api/luns?platform=ontap&array="+url.QueryEscape(jstr(a, "Name"))+"&sort=-lat&offset=0&limit=1"), "Rows", 0, "NAA"))
				break
			}
		}
	}
	// A VM with a PowerFlex RDM (pflexlimits): the PowerFlex volume rows carry
	// System and the VM's name; its vCenter from the VM list.
	if l, ok := jpath(ask("/api/luns?kind=rdm&platform=powerflex&offset=0&limit=200"), "Rows").([]any); ok {
		for _, r := range l {
			if name, _, _ := strings.Cut(jstr(r, "RDMNames"), ","); jstr(r, "System") != "" && name != "" {
				vms := ask("/api/vms?q=" + url.QueryEscape(strings.TrimSpace(name)) + "&rdm=1&offset=0&limit=1")
				if jstr(vms, "Rows", 0, "Name") == strings.TrimSpace(name) {
					set("pfvc", jstr(vms, "Rows", 0, "VC"))
					set("pfvm", jstr(vms, "Rows", 0, "Name"))
					break
				}
			}
		}
	}
	fab := ask("/api/fabric")
	set("switch", jstr(fab, "Switches", 0, "Name"))
	set("fidomain", jstr(fab, "FIs", 0, "Domain"))
	set("fiside", jstr(fab, "FIs", 0, "Side"))
	if sw := tg["switch"]; sw != "" {
		set("port", jstr(ask("/api/fabric/"+url.PathEscape(sw)), "PortList", 0, "Port"))
	}
	zones := ask("/api/fabric/zones?offset=0&limit=1")
	set("zfabric", jstr(zones, "Rows", 0, "Fabric"))
	set("zvsan", jstr(zones, "Rows", 0, "VSAN"))
	set("zone", jstr(zones, "Rows", 0, "Name"))
	set("zsite", jstr(zones, "Rows", 0, "Site")) // zone names repeat across sites
	flows := ask("/api/flows?range=6h&offset=0&limit=1")
	set("fswitch", jstr(flows, "Rows", 0, "Switch"))
	set("ffabric", jstr(flows, "Rows", 0, "Fabric"))
	set("fside", jstr(flows, "Rows", 0, "Side"))
	set("fport", jstr(flows, "Rows", 0, "Port"))
	set("fvsan", jstr(flows, "Rows", 0, "VSAN"))
	set("finit", jstr(flows, "Rows", 0, "Initiator", "FCID"))
	set("incident", jstr(ask("/api/incidents"), "Incidents", 0, "ID"))
	if l, ok := jpath(ask("/api/checks"), "Checks").([]any); ok {
		for _, c := range l {
			if n, _ := jpath(c, "Findings").(float64); n > 0 {
				set("check", jstr(c, "ID"))
				break
			}
		}
	}
	fp := ask("/api/fingerprints")
	set("fpkind", jstr(fp, "types", 0, "medoid", "Kind"))
	set("fpsys", jstr(fp, "types", 0, "medoid", "System"))
	set("fpid", jstr(fp, "types", 0, "medoid", "ID"))
	hs := ask("/api/health/scores?offset=0&limit=1")
	set("hkind", jstr(hs, "Scores", 0, "Kind"))
	set("hname", jstr(hs, "Scores", 0, "Name"))
	set("runbook", jstr(ask("/api/memory/runbooks"), "Runbooks", 0, "Key"))
	set("plan", jstr(ask("/api/plans"), "Plans", 0, "ID"))
	set("inv", jstr(ask("/api/investigations"), "Rows", 0, "ID"))
	gd := ask("/api/gameday")
	set("scenario", jstr(gd, "scenarios", 0, "id"))
	set("run", jstr(gd, "runs", 0, "run", "id"))
	pvs := ask("/api/ocp/pvs?sort=-lat&offset=0&limit=1")
	set("ocp", jstr(pvs, "Rows", 0, "Cluster"))
	set("pv", jstr(pvs, "Rows", 0, "PV"))
	set("brainfile", jstr(ask("/api/brain"), "Docs", 0, "Path"))
	set("advdoc", jstr(ask("/api/advisories"), "Docs", 0, "ID"))
	set("migration", jstr(ask("/api/migrations"), "Migrations", 0, "ID"))
	return tg
}

var speedPlaceholder = regexp.MustCompile(`\{[a-z]+\}`)

// fillRoute is the URL to time for a GET pattern, or what it lacks.
func fillRoute(pattern string, tg map[string]string) (u, missing string) {
	tmpl, ok := speedFills[pattern]
	if !ok {
		_, p, _ := strings.Cut(pattern, " ")
		if strings.Contains(p, "{") {
			return "", "no fill in speedFills"
		}
		for _, w := range warmPaths { // as the UI asks it first
			if wp, _, _ := strings.Cut(w, "?"); wp == p {
				return w, ""
			}
		}
		return p, ""
	}
	path, query, _ := strings.Cut(tmpl, "?")
	sub := func(s string, esc func(string) string) string {
		return speedPlaceholder.ReplaceAllStringFunc(s, func(k string) string {
			v, ok := tg[strings.Trim(k, "{}")]
			if !ok {
				missing = strings.Trim(k, "{}")
			}
			return esc(v)
		})
	}
	u = sub(path, func(v string) string { // names with "/" (health scores) keep it
		parts := strings.Split(v, "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		return strings.Join(parts, "/")
	})
	if query != "" {
		u += "?" + sub(query, url.QueryEscape)
	}
	if missing != "" {
		return "", "no " + missing + " in this estate"
	}
	return u, ""
}

type speedRow struct {
	pattern, url string
	code         int
	first, took  time.Duration // first answer after the warm pass; warm answer
	budget       time.Duration
	bytes        int
}

// demoSpeedServer is a demo estate in-process, wired like the browser demo
// (cmd/sanset-wasm): fake metrics and collector, Settings, brain, incidents,
// plans, memory, investigations and game days in memory.
func demoSpeedServer(t testing.TB, sc demo.Scale) (*Server, http.Handler) {
	t.Helper()
	t0 := time.Now()
	e := demo.Build(sc)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	// The fake metrics over HTTP, as sanset-demo serves them to "sanset api":
	// the answers are encoded and decoded as in production.
	dm := &demo.Metrics{E: e}
	vm := httptest.NewServer(dm)
	t.Cleanup(vm.Close)
	col := httptest.NewServer(&demo.OnDemand{M: dm})
	t.Cleanup(col.Close)
	s := &Server{
		Snaps:        snaps,
		Owners:       demo.OwnerRules,
		Metrics:      &VMClient{URL: vm.URL},
		CollectorURL: col.URL,
		Events:       demo.Events(e),
	}
	base := &config.Config{}
	base.Brain = config.Brain{Demo: true}
	rt := brain.NewRuntime(base.Brain, "demo")
	s.Brain = &BrainConf{Runtime: rt, Token: func() string { return "" }}
	s.Settings = &SettingsConf{Demo: true, Store: &MemStore{}, Apply: s.ApplyConfig, Base: func() (*config.Config, error) { return base, nil }}
	s.Incidents = &IncidentConf{Engine: &incidents.Engine{Store: &MemStore{}, Self: "demo"}, Seed: e.IncidentHistory(time.Now())}
	s.Plans = &PlanBook{Store: &MemStore{}, Seed: func() []SavedPlan {
		var out []SavedPlan
		for _, p := range e.SamplePlans(time.Now(), time.Now()) {
			out = append(out, SavedPlan{ID: p.ID, Ticket: p.Ticket, Text: p.Text, From: p.From, To: p.To, By: p.By, Saved: time.Now()})
		}
		return out
	}}
	s.Memory = &MemoryConf{Engine: &memory.Engine{Store: &MemStore{}}, Seed: e.MemoryWithTuner()}
	s.Investigations = &InvestigateConf{Book: &investigate.Book{Store: &MemStore{}}}
	s.Games = &GameBook{Store: &MemStore{}}
	// The migration tracker's sample, as the browser demo seeds it (cmd/sanset-wasm).
	s.SetMigrations(&MigrationBook{Store: &MemStore{}, Seed: func() []Migration {
		sm, ok := e.SampleMigration(time.Now())
		if !ok {
			return nil
		}
		return []Migration{{ID: "demo-web", Name: sm.Name, Old: []MigArray{{Platform: "powermax", Name: sm.Old}},
			New: []MigArray{{Platform: "powermax", Name: sm.New}}, Created: sm.Created, By: "demo"}}
	}})
	h := s.Handler()
	t.Logf("demo estate %+v ready in %v", sc, time.Since(t0).Round(time.Millisecond))
	return s, h
}

// speedSeed saves one game day run and one investigation in the in-process
// estate (memory only), so their per-id routes have a target.
func speedSeed(t testing.TB, h http.Handler, get speedGetter) {
	t.Helper()
	post := func(p string, body any) (int, string) {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, p, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	// A game refuses VMs that are no good for one (the demo's case VMs, a
	// path that already shows a warning or fault): try VMs until one fits,
	// the quiet ones (lowest latency) first, as a player picks a test VM.
	// The lowest-latency VMs cluster on a few hosts, storage groups and FI
	// port-channels, and the demo's standing faults sit on some of those: a
	// simulated game refuses every VM behind one (gameday.go pathTrouble).
	// So one VM per host, and page on until one fits (at most 400 VMs).
	var inc any
	started, last, tried := false, "", 0
	hostDone := map[string]bool{}
	for off := 0; off < 400 && !started; off += 50 {
		var vms any
		_, b, _ := get(fmt.Sprintf("/api/vms?sort=lat&offset=%d&limit=50", off))
		json.Unmarshal(b, &vms)
		rows, _ := jpath(vms, "Rows").([]any)
		for _, r := range rows {
			if hk := jstr(r, "VC") + "/" + jstr(r, "Host"); !hostDone[hk] {
				hostDone[hk] = true
				tried++
				code, body := post("/api/gameday/runs", map[string]string{"mode": "sim", "scenario": "random", "vm": jstr(r, "VC") + "/" + jstr(r, "Name")})
				if code < 300 {
					started = true
					break
				}
				last = fmt.Sprintf("%d %.200s", code, body)
			}
		}
		if len(rows) < 50 {
			break
		}
	}
	if !started {
		t.Logf("seed /api/gameday/runs: no game fits any of %d VMs: %s", tried, last)
	}
	_, b, _ := get("/api/incidents")
	json.Unmarshal(b, &inc)
	if code, body := post("/api/investigations", map[string]string{"Incident": jstr(inc, "Incidents", 0, "ID")}); code >= 300 {
		t.Logf("seed /api/investigations: %d %.200s", code, body)
	}
	for range 100 { // the investigation runs in the background
		if _, b, _ := get("/api/investigations"); !bytes.Contains(b, []byte(`"running"`)) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestSpeedEveryRoute(t *testing.T) {
	base := os.Getenv("SANSET_SPEED_URL")
	if testing.Short() && base == "" {
		t.Skip("builds the full-size demo estate")
	}
	var (
		patterns []string
		get      speedGetter
		local    http.Handler
	)
	if base != "" {
		// The router only: a server with no data registers the same routes.
		s := &Server{Snaps: &Snapshots{}}
		s.Handler()
		patterns = routeMuxPatterns(t, s.inner)
		get = remoteGetter(base)
		t.Logf("asking %s", base)
	} else {
		sc := demo.Full
		if os.Getenv("SANSET_SPEED_SMALL") != "" {
			sc = demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400}
		}
		s, h := demoSpeedServer(t, sc)
		patterns = routeMuxPatterns(t, s.inner)
		t0 := time.Now()
		s.warmOnce(context.Background()) // the api's own warm pass, as after a topology swap
		t.Logf("warm pass %v", time.Since(t0).Round(time.Millisecond))
		get = inProcessGetter(h)
		local = h
	}
	// The first answer per URL after the warm pass, whoever asked it first
	// (pickTargets asks some lists itself).
	firsts := map[string]time.Duration{}
	timed := get
	get = func(p string) (int, []byte, time.Duration) {
		code, b, d := timed(p)
		if _, ok := firsts[p]; !ok {
			firsts[p] = d
		}
		return code, b, d
	}
	if local != nil {
		speedSeed(t, local, get)
	}
	tg := pickTargets(t, get)
	t.Logf("targets: %v", tg)
	var (
		rows    []speedRow
		skipped []string
	)
	only := regexp.MustCompile(os.Getenv("SANSET_SPEED_ONLY")) // e.g. "xlsx|port-load"
	for _, pat := range patterns {
		if method, _, _ := strings.Cut(pat, " "); method != http.MethodGet || !only.MatchString(pat) {
			continue
		}
		if why, ok := speedSkip[pat]; ok {
			skipped = append(skipped, pat+": "+why)
			continue
		}
		u, missing := fillRoute(pat, tg)
		if missing != "" {
			if strings.HasPrefix(missing, "no fill") || local != nil { // a new route with path parameters; the demo has every target
				t.Errorf("%s: %s (add its URL to speedFills and its target to pickTargets, or a reason to speedSkip)", pat, missing)
			}
			skipped = append(skipped, pat+": "+missing)
			continue
		}
		get(u) // warm
		first := firsts[u]
		code, b, took := get(u)
		if code == 200 { // the better of two warm answers: other work shares the cores
			if _, _, t2 := get(u); t2 < took {
				took = t2
			}
		}
		budget := speedBudget
		if ex, ok := speedExceptions[pat]; ok {
			budget = ex.budget
		}
		for i := 0; code == 200 && took > budget && i < 3; i++ { // over: ask again, the cores may have been busy
			if _, _, t2 := get(u); t2 < took {
				took = t2
			}
		}
		rows = append(rows, speedRow{pat, u, code, first, took, budget, len(b)})
	}
	slices.SortFunc(rows, func(a, b speedRow) int { return cmp.Compare(b.took, a.took) })
	var tab strings.Builder
	fmt.Fprintf(&tab, "%-9s %-9s %-7s %-4s %9s  %s\n", "warm", "first", "budget", "code", "bytes", "url")
	var over, bad, slowFirst []string
	for _, r := range rows {
		mark := ""
		if r.took > r.budget {
			mark = "  OVER"
			over = append(over, fmt.Sprintf("%s: %v (budget %v)", r.url, r.took.Round(time.Millisecond), r.budget))
		}
		if r.first > time.Second && r.first > r.budget {
			slowFirst = append(slowFirst, fmt.Sprintf("%s: %v", r.url, r.first.Round(time.Millisecond)))
		}
		if r.code != 200 && !slices.Contains(speedCodes[r.pattern].codes, r.code) {
			bad = append(bad, fmt.Sprintf("%s -> %d", r.url, r.code))
		}
		fmt.Fprintf(&tab, "%-9s %-9s %-7s %-4d %9d  %s%s\n", r.took.Round(100*time.Microsecond), r.first.Round(time.Millisecond), r.budget, r.code, r.bytes, r.url, mark)
	}
	t.Logf("%d GET routes timed, %d skipped (warm: the better of two answers after one warm-up; first: the first answer after the api's warm pass)\n%s", len(rows), len(skipped), tab.String())
	for _, s := range skipped {
		t.Logf("skipped %s", s)
	}
	for _, s := range slowFirst {
		t.Logf("slow first answer (not warmed by the api): %s", s)
	}
	for _, b := range bad {
		t.Errorf("unexpected status: %s", b)
	}
	for _, o := range over {
		t.Errorf("over budget: %s", o)
	}
}
