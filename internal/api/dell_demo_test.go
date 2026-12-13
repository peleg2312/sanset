package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The Dell gaps against the demo estate: alerts feed health, Home and the
// events block; service levels list the slow Diamond groups; capacity has
// DRR per SRP; the setup checks find the planted port group; PowerFlex shows
// its SDS in maintenance; components are never a quiet 100 when unread.
func TestDemoDellGaps(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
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
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()

	var al pmaxAlertsResp
	if code := get(t, h, "/api/powermax/alerts?array="+e.Arrays[0], &al); code != 200 || !al.Read || al.Total != 1 || al.Items[0].Object != "FA-2D" || al.Items[0].Level != "crit" {
		t.Fatalf("alerts: %d %+v", code, al)
	}
	var probs problemsResp
	get(t, h, "/api/problems", &probs)
	found := false
	for _, p := range probs.Problems {
		found = found || p.Rule == "pmax_alert"
	}
	if !found {
		t.Errorf("no array alert on Home: %+v", probs.Problems)
	}
	var sc HealthScore
	get(t, h, healthPathGo("powermax", e.Arrays[0]), &sc)
	if !hasRule(sc.Deductions, "pmax_alert") {
		t.Errorf("health of %s: %+v", e.Arrays[0], sc.Deductions)
	}
	pfs := e.Inputs.PowerFlex[0].System
	var pf HealthScore
	get(t, h, healthPathGo("powerflex", pfs), &pf)
	if !hasRule(pf.Deductions, "pflex_disk_error") {
		t.Errorf("health of %s: %+v", pfs, pf.Deductions)
	}
	var pf2 HealthScore // the SDS in maintenance is on the second system (dellgaps.go)
	get(t, h, healthPathGo("powerflex", e.Inputs.PowerFlex[1].System), &pf2)
	if !hasRule(pf2.Deductions, "pflex_sds_maint") {
		t.Errorf("health of %s: %+v", e.Inputs.PowerFlex[1].System, pf2.Deductions)
	}
	for _, c := range append(sc.Categories, pf.Categories...) {
		if c.Name == catComp && c.NotRead {
			t.Errorf("components marked not read where alerts and MDM are read: %+v", c)
		}
	}

	var slo sloResp
	if get(t, h, "/api/powermax/slo?status=over", &slo); slo.Total == 0 || slo.Rows[0].Level != "Diamond" {
		t.Errorf("slo over: %+v", slo)
	}
	var comp sloCompliance
	if get(t, h, "/api/powermax/slo/compliance", &comp); len(comp.Levels) == 0 || comp.Levels[0].Name != "Diamond" || comp.Levels[0].Pct > 95 {
		t.Errorf("compliance: %+v", comp)
	}
	var cp dellCapResp
	get(t, h, "/api/dell/capacity?array="+e.Arrays[0], &cp)
	if len(cp.Pools) == 0 || cp.Pools[0].DRR == nil || cp.Pools[0].SnapUsed == nil || cp.Pools[0].OvercommitPct == nil {
		t.Errorf("dell capacity: %+v", cp)
	}
	get(t, h, "/api/dell/capacity?array="+pfs+"", &cp)
	if len(cp.Pools) == 0 || cp.Pools[0].Subscribed == nil || cp.Pools[0].DRR != nil {
		t.Errorf("pflex capacity: %+v", cp)
	}
	var st topology.DellState
	get(t, h, "/api/powerflex/state?system="+pfs+"", &st)
	if len(st.MDM) != 1 || len(st.SDS) == 0 {
		t.Errorf("pflex state: %+v", st)
	}
	t2, _ := snaps.Get()
	fs, _ := t2.Findings(context.Background(), "pmax_pg_one_director")
	if len(fs) == 0 || !strings.Contains(fs[0].Object, "PG_BACKUP") {
		t.Errorf("pg on one director: %+v", fs)
	}
	fs, _ = t2.Findings(context.Background(), "pmax_sg_mixed_srdf")
	if len(fs) != 1 {
		t.Errorf("mixed srdf: %+v", fs)
	}
}

func healthPathGo(kind, name string) string { return "/api/health/scores/" + kind + "/" + name }

func hasRule(ds []HealthDeduction, rule string) bool {
	for _, d := range ds {
		if d.Rule == rule {
			return true
		}
	}
	return false
}

// Unread alerts: components "not read", never a clean 100.
func TestDellNotRead(t *testing.T) {
	in := healthInputs{arrays: map[string]string{"A1": "u1", "A2": "u2"}, dell: &dellHealthIn{alerts: &pmaxAlertSet{Read: map[string]bool{"u1": true}}}}
	set := buildHealth(in)
	for name, want := range map[string]bool{"A1": false, "A2": true} {
		o := set.by[hkey(hkPowerMax, name)]
		for _, c := range o.Categories {
			if c.Name == catComp && c.NotRead != want {
				t.Errorf("%s: NotRead %v", name, c.NotRead)
			}
		}
	}
}
