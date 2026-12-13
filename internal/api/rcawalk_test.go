package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestDemoWalk runs the graph walk on the demo estate at site scale.
func TestDemoWalk(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL, Direct: dm}}
	h := srv.Handler()
	var sh sharedResp
	get(t, h, "/api/estate/slow/shared", &sh) // warms the slow set and path attributes
	t0 := time.Now()
	var w walkResp
	if code := get(t, h, "/api/rootcause/walk", &w); code != 200 {
		t.Fatalf("walk: %d", code)
	}
	took := time.Since(t0)
	for _, c := range w.Causes {
		t.Logf("%d %-60s %.3f %s", c.Rank, c.Element, c.Score, c.Text)
	}
	t.Logf("slow %d, elements %d, edges %d, iter %d, queries %d, took %v (%d ms inside), bubble %+v %s", w.SlowVMs, w.Elements, w.Edges, w.Iter, w.Queries, took, w.TookMs, w.Bubble, w.Agreement)
	t.Logf("verdict: %s", w.Verdict)
	if len(w.Errors) > 0 {
		t.Errorf("errors: %v", w.Errors)
	}
}

// TestDemoWalkBadDay: thousands of slow VMs (the thresholds lowered so a
// quarter of the estate counts slow) stay under 2 s.
//
// SlowMs is 1.0, not 1.6: at 1.6 the count followed the hour of day (8,000
// at 09:00 and 16:00, under 3,500 from 12:00 to 14:00, where the demo's VM
// latency is lower and few VMs reach 1.6 ms), and TestMain pins 14:00, so
// the test always saw 3,192. At 1.0 every hour gives the walk's 8,000 cap
// (walkMaxVMs).
func TestDemoWalkBadDay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	old := *lim()
	defer SetThresholds(old)
	th := old
	th.SlowMs, th.SlowRatio = 1.0, 1.01
	SetThresholds(th)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{Direct: dm}}
	h := srv.Handler()
	var sh sharedResp
	get(t, h, "/api/estate/slow/shared", &sh) // the slow set and path attributes, as the warm-up does
	ref, _ := snaps.Acquire()
	srv.elemIndex(ref.Snap)
	ref.Release()
	t0 := time.Now()
	var w walkResp
	if code := get(t, h, "/api/rootcause/walk", &w); code != 200 {
		t.Fatalf("walk: %d", code)
	}
	took := time.Since(t0)
	t.Logf("bad day: %d slow VMs, %d elements, %d edges, %d iterations, %d queries, %v (read %d ms, graph %d ms, walk %d ms)", w.SlowVMs, w.Elements, w.Edges, w.Iter, w.Queries, took, w.ReadMs, w.GraphMs, w.WalkMs)
	if w.SlowVMs < 4000 {
		t.Errorf("only %d slow VMs: not a bad day", w.SlowVMs)
	}
	// The graph and the walk: the reads depend on VictoriaMetrics (here a
	// fake in the same process, on a machine other agents share).
	if ms := w.GraphMs + w.WalkMs; ms > 2000 {
		t.Errorf("graph and walk took %d ms at %d slow VMs (all: %v)", ms, w.SlowVMs, took)
	}
}

// walkExpect: the element kind the walk should put first for each demo
// diagnosis case (docs/diagnosis.md), "" for causes outside its graph.
var walkExpect = map[string][]string{
	"pmax-fe-director": {"director"}, "pmax-fe-port": {"feport"}, "pmax-pool": {"srp"}, "pmax-write-pending": {"array"},
	"pmax-io-limit": {"sg"}, "pmax-group": {"sg"}, "pmax-group-load": {"sg"}, "pmax-group#large-io": {"sg"}, "pmax-srdf-sync": {"sg"},
	"fab-slow-drain-host": {"port"}, "fab-overload": {"port"}, "fab-credit-loss": {"port"}, "fab-crc": {"port"},
	"host-guest": {"host"}, "host-wide": {"host"}, "host-queue": {"host"}, "host-cpu": {"host"}, "host-psp-not-rr": {"host"},
	"host-peer-outlier": {"host"}, "host-queue-full": {"host"}, "path-dead-events": {"host"},
	"pf-rebuild": {"pfpool"}, "pf-degraded": {"pfpool"}, "pf-rebalance": {"pfpool"}, "pf-disk": {"pfpool"}, "pf-pool-load": {"pfvol", "pfpool"},
	"pf-volume": {"pfvol"}, "pf-sds-network": {"pfvol"},
}

// TestDemoWalkCases: each demo diagnosis case, walked from the slow VMs
// that share its VM's host or storage (as an incident on it would), must
// rank the planted element's kind first. Prints the evaluation table of
// docs/graph-rca.md with -v.
func TestDemoWalkCases(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{Direct: dm}}
	ref, err := snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	tp := ref.Snap
	idx, err := srv.elemIndex(tp)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := srv.slowFor(tp, false)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := srv.stored()
	vNorm := srv.vmNameIndex(tp).canon(st.vmW)
	end := time.Now().Truncate(5 * time.Minute)
	step := 5 * time.Minute
	start := end.Add(-3 * time.Hour)
	hit1, hit3, n := 0, 0, 0
	t.Logf("| Case | Expected | Walk #1 | Hit |")
	t.Logf("| --- | --- | --- | --- |")
	for _, sc := range e.Scenarios {
		want, ok := walkExpect[sc.Cause]
		if !ok {
			continue
		}
		key := sc.VC + "/" + sc.VM
		// The incident's scope: the VMs on its host for host and fabric
		// cases, on its storage for the others.
		scope := map[string]bool{"host": true}
		switch want[0] {
		case "sg", "srp", "array", "director", "feport":
			scope = map[string]bool{"sg": true}
		case "pfvol", "pfpool":
			scope = map[string]bool{"pfvol": true}
		}
		mine := map[string]bool{}
		for _, el := range idx.OfVM(sc.VC, sc.VM) {
			if k, _, _ := strings.Cut(el, ":"); scope[k] {
				mine[el] = true
			}
		}
		slow := []string{key}
		for _, k := range ss.slow {
			if k == key {
				continue
			}
			vc, name, _ := strings.Cut(k, "/")
			for _, el := range idx.OfVM(vc, name) {
				if mine[el] {
					slow = append(slow, k)
					break
				}
			}
		}
		g := &grid{s: srv, ctx: context.Background(), start: start, end: end, step: step, n: int(end.Sub(start)/step) + 1}
		out := &walkResp{Causes: []WalkCause{}}
		w, err := srv.walkGraph(context.Background(), tp, idx, out, g, slow, -1, vNorm, func(string) bool { return true }, "", time.Now())
		if err != nil || len(w.Causes) == 0 {
			t.Errorf("%s: %v %+v", sc.Cause, err, w)
			continue
		}
		n++
		got := ""
		// A cause in the VM or its host: nothing on the SAN path stands out.
		if want[0] == "host" && !w.Clear {
			got = "yes (nothing stands out)"
			hit1++
			hit3++
		}
		for i, c := range w.Causes[:min(3, len(w.Causes))] {
			if got != "" {
				break
			}
			if slices.Contains(want, c.Kind) {
				if i == 0 {
					hit1++
					got = "yes"
				} else if got == "" {
					got = fmt.Sprintf("#%d", i+1)
				}
				hit3++
				break
			}
		}
		if got == "" {
			got = "no"
		}
		top := w.Causes[0].Label + " " + w.Causes[0].Name
		if !w.Clear {
			top = "(nothing stands out) " + top
		}
		t.Logf("| %s (%d slow VMs) | %s | %s | %s |", sc.Cause, len(slow), strings.Join(want, " or "), top, got)
	}
	t.Logf("hit@1 %d of %d, hit@3 %d of %d", hit1, n, hit3, n)
	if n == 0 || float64(hit1) < 0.6*float64(n) {
		t.Errorf("hit@1 %d of %d", hit1, n)
	}
}

// TestDemoWalkIncident: the walk scoped to the open incident on the busy
// front end, a past window, and the bad requests.
func TestDemoWalkIncident(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	ic := &IncidentConf{Engine: &incidents.Engine{Store: &MemStore{}, Self: "api-0", ReadEvery: time.Nanosecond}, Seed: e.IncidentHistory(time.Now())}
	srv := &Server{Snaps: snaps, Metrics: &VMClient{Direct: dm}, Incidents: ic}
	h := srv.Handler()
	var est Estate
	if code := get(t, h, "/api/estate", &est); code != 200 || len(est.Causes) == 0 {
		t.Fatalf("estate: %d", code)
	}
	if err := srv.incidentCycle(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	var list incidentsResp
	get(t, h, "/api/incidents?state=open", &list)
	id := ""
	for _, r := range list.Incidents {
		if strings.Contains(r.Element, est.Causes[0].Array) {
			id = r.ID
		}
	}
	if id == "" {
		t.Fatalf("no incident on %s: %+v", est.Causes[0].Array, list.Incidents)
	}
	var w walkResp
	if code := get(t, h, "/api/rootcause/walk?incident="+id, &w); code != 200 || w.Incident != id || len(w.Causes) == 0 {
		t.Fatalf("walk on %s: %d %+v", id, code, w)
	}
	if c := w.Causes[0]; c.Kind != "director" || !strings.Contains(c.Element, est.Causes[0].Array) || !w.Clear {
		t.Errorf("incident %s: first %+v", id, c)
	}
	t.Logf("incident %s: %s", id, w.Verdict)
	// A past window: the VMs slow in it are found from their peaks.
	var past walkResp
	end := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	if code := get(t, h, "/api/rootcause/walk?window=1h&end="+end, &past); code != 200 || past.SlowVMs == 0 || len(past.Causes) == 0 {
		t.Fatalf("past window: %d %+v", code, past)
	}
	for _, bad := range []string{"window=2h", "end=yesterday", "incident=INC-nope"} {
		var x map[string]any
		if code := get(t, h, "/api/rootcause/walk?"+bad, &x); code != 400 && code != 404 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	// The MCP tool answers the same.
	v, err := srv.get(context.Background(), "/api/rootcause/walk", url.Values{"incident": {id}})
	if err != nil || v == nil {
		t.Errorf("tool route: %v", err)
	}
}
