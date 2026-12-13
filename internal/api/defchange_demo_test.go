package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The demo upgrades one ONTAP cluster to 9.18.1 HA pair by HA pair over two
// nights (used space +20% when the last node is done) and one PowerMax array
// (write response time +50%, IOPS and MB/s unchanged): both are marked, the
// cluster's at its last node with the mixed-version window; the partner's
// takeover load is left out; nothing else is marked.
func TestDemoDefChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("reads the demo estate's metrics")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 200, VMs: 1500})
	m := &demo.Metrics{E: e}
	vm := httptest.NewServer(m)
	defer vm.Close()
	cluster, array := m.DefChangePick()
	if cluster == "" || array == "" {
		t.Fatalf("demo pick: cluster %q array %q", cluster, array)
	}
	SetDefChange(config.DefChange{})
	defReset()
	srv := &Server{Metrics: &VMClient{URL: vm.URL}}
	var res DefChangesResp
	if code := get(t, srv.Handler(), "/api/defchanges?all=1", &res); code != 200 {
		t.Fatalf("defchanges: %d", code)
	}
	if len(res.Errors) > 0 {
		t.Errorf("errors: %v", res.Errors)
	}
	got := map[string]defchange.Marker{}
	for _, x := range res.Markers {
		t.Logf("%s %s %s %s: %s (%s)", x.Status, x.Platform, x.System, x.Family, x.Text, x.Why)
		got[x.Platform+"/"+x.System+"/"+x.Family] = x
	}
	na := got[defchange.PlatONTAP+"/"+cluster+"/"+defchange.FamCapacity]
	if na.Status != defchange.Marked || na.To != "9.18.1" || na.Known == nil || na.ChangePct < 15 || na.ChangePct > 25 || na.Scope != defchange.ScopeSystem {
		t.Errorf("ONTAP capacity marker: %+v", na)
	}
	// Marked when the last node is done; the window opens at the first node.
	if last := m.DefONTAPNodeAt(demo.DefONTAPNodes - 1); na.At.Sub(last).Abs() > 15*time.Minute {
		t.Errorf("ONTAP cluster marker at %s, want the last node's giveback %s", na.At, last)
	}
	if first := m.DefONTAPNodeAt(0); na.MixedFrom.Sub(first).Abs() > 20*time.Minute || na.MixedTo.Sub(na.At).Abs() > time.Minute {
		t.Errorf("ONTAP mixed window %s..%s, want from %s", na.MixedFrom, na.MixedTo, first)
	}
	// Every node is its own upgrade, at its own giveback.
	nodes := 0
	for _, u := range res.Upgrades {
		if u.Platform == defchange.PlatONTAP && u.System == cluster && u.Scope == defchange.ScopeObject {
			nodes++
			for i := range demo.DefONTAPNodes {
				if u.Object == demo.DefONTAPNode(cluster, i) && u.At.Sub(m.DefONTAPNodeAt(i)).Abs() > 15*time.Minute {
					t.Errorf("node %s upgraded at %s, want %s", u.Object, u.At, m.DefONTAPNodeAt(i))
				}
			}
		}
	}
	if nodes != demo.DefONTAPNodes {
		t.Errorf("%d node upgrades of %s, want %d", nodes, cluster, demo.DefONTAPNodes)
	}
	pm := got[defchange.PlatPowerMax+"/"+array+"/"+defchange.FamLatency]
	if pm.Status != defchange.Marked || pm.ChangePct < 15 || len(pm.Drivers) != 2 {
		t.Errorf("PowerMax latency marker: %+v", pm)
	}
	if want := m.DefChangeAt(demo.DefChangePMax); pm.At.Sub(want).Abs() > 15*time.Minute {
		t.Errorf("PowerMax upgrade at %s, want about %s", pm.At, want)
	}
	for k, x := range got {
		if x.Status == defchange.Marked && k != defchange.PlatONTAP+"/"+cluster+"/"+defchange.FamCapacity && k != defchange.PlatPowerMax+"/"+array+"/"+defchange.FamLatency {
			t.Errorf("unexpected marker %s: %s", k, x.Why)
		}
	}
	// The unplanned takeover on another cluster: a real event, not an upgrade, no marker.
	tcl, tnode, tpartner := m.DefTakeoverPick()
	unplanned := 0
	for _, o := range res.Takeovers {
		if o.System == tcl && o.Object == tnode && !o.Upgrade && o.Partner == tpartner {
			unplanned++
		} else if !o.Upgrade {
			t.Errorf("unexpected unplanned takeover %+v", o)
		}
	}
	if tcl == "" || unplanned != 1 {
		t.Errorf("demo takeover on %s/%s: %d found in %+v", tcl, tnode, unplanned, res.Takeovers)
	}
	for _, x := range res.Markers {
		if x.System == tcl {
			t.Errorf("a marker on the cluster with the failure: %+v", x)
		}
	}
	for _, u := range res.Upgrades {
		if u.System == tcl {
			t.Errorf("an upgrade on the cluster with the failure: %+v", u)
		}
	}
	// The baselines see them.
	set := DefChanges(context.Background(), srv.Metrics, time.Now())
	if f, ok := set.Factor(defchange.PlatPowerMax, array, defchange.FamLatency, time.Now().Add(-7*24*time.Hour), time.Now()); !ok || f < 1.15 {
		t.Errorf("PowerMax factor %v %v", f, ok)
	}
	if set.First(defchange.PlatONTAP, cluster, defchange.FamCapacity, time.Now().Add(-4*24*time.Hour), time.Now()) == nil {
		t.Error("ONTAP capacity marker not active")
	}
	// The runway of the upgraded cluster's aggregate is fitted from the change on.
	capr := srv.loadCapacity(context.Background(), "90d", 90, time.Now())
	seen := false
	for _, p := range capr.Pools {
		if p.Platform == defchange.PlatONTAP && p.Array == cluster {
			seen = true
			if p.DefChange == nil {
				t.Errorf("pool %s/%s: no definition change on its runway", p.Array, p.Name)
			}
		}
	}
	if !seen {
		t.Errorf("no ONTAP pool of %s on the Capacity page", cluster)
	}
}

// ESXi upgrades host by host (the demo's WEB-PROD rollout, a third of the
// hosts at a time, from the topology's version history): one upgrade per
// host at its own build, the cluster's window still open (hosts left on the
// old build). The demo plants no definition change there: nothing is marked.
func TestDemoDefChangesESXi(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate with history")
	}
	sc := demo.Scale{VCenters: 2, Hosts: 200, VMs: 1500}
	db := filepath.Join(t.TempDir(), "topology.db")
	now := time.Now().Truncate(time.Minute)
	for _, p := range demo.Past(now) {
		past := demo.Build(sc)
		p.Shape(past)
		past.Inputs.At = p.At
		if _, err := topology.Build(context.Background(), db, past.Exports, past.Inputs); err != nil {
			t.Fatal(err)
		}
	}
	e := demo.Build(sc)
	e.Inputs.At = now
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	SetDefChange(config.DefChange{})
	defReset()
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	start := time.Now()
	var res DefChangesResp
	if code := get(t, srv.Handler(), "/api/defchanges?all=1", &res); code != 200 {
		t.Fatalf("defchanges: %d", code)
	}
	took := time.Since(start)
	hosts := 0
	for _, u := range res.Upgrades {
		if u.Platform != defchange.PlatESXi {
			continue
		}
		hosts++
		if u.Scope != defchange.ScopeObject || u.Object == "" || u.Group != "WEB-PROD" || u.From != "8.0U3b" || u.To != "8.0U3c" ||
			u.Start.IsZero() || !u.Start.Before(u.At) || u.MixedFrom.IsZero() || u.MixedFrom.After(u.Start) {
			t.Errorf("ESXi upgrade %+v", u)
		}
	}
	if hosts == 0 {
		t.Fatal("no ESXi host upgrades from the topology's version history")
	}
	for _, x := range res.Markers {
		if x.Platform == defchange.PlatESXi && x.Status == defchange.Marked {
			t.Errorf("unexpected ESXi marker %s: %s", x.Object, x.Why)
		}
	}
	t.Logf("%d ESXi host upgrades, %d markers, first answer %s", hosts, len(res.Markers), took)
	// Cached: the page answers from memory.
	start = time.Now()
	if code := get(t, srv.Handler(), "/api/defchanges", &res); code != 200 || time.Since(start) > 300*time.Millisecond {
		t.Errorf("second answer %d in %s", code, time.Since(start))
	}
}
