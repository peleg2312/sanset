package api

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/demo"
)

// The demo upgrades one ONTAP cluster to 9.18.1 (used space +20%) and one
// PowerMax array (write response time +50%, IOPS and MB/s unchanged): both
// are marked; nothing else is.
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
	if na.Status != defchange.Marked || na.To != "9.18.1" || na.Known == nil || na.ChangePct < 15 || na.ChangePct > 25 {
		t.Errorf("ONTAP capacity marker: %+v", na)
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
