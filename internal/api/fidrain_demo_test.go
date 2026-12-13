package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The demo's NPV domain: vHBAs log in on the FI's F port-channel, one of
// them is a slow drainer the congestion and port pages name; the smart
// zoning and fcalias mistakes show as findings.
func TestDemoFIDrainAndSmartZones(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 4, Hosts: 400, VMs: 4000})
	if e.NPVCase.Host == "" {
		t.Fatalf("no NPV slow-drain case planted: %+v", e.NPVCase)
	}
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
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var cong congestionResp
	if code := get(t, h, "/api/fabric/congestion", &cong); code != 200 {
		t.Fatalf("congestion: %d", code)
	}
	found := false
	for _, p := range cong.Ports {
		if p.Switch == e.NPVCase.Switch && p.Port == e.NPVCase.PortChannel {
			found = true
			if p.Kind != "fi" || !strings.Contains(p.Drainer, "likely slow drainer: "+e.NPVCase.Host) {
				t.Errorf("FI port-channel row %+v", p)
			}
		}
	}
	if !found {
		t.Errorf("NPV port-channel %s %s not a congestion culprit", e.NPVCase.Switch, e.NPVCase.PortChannel)
	}
	var pl PortLoad
	if code := get(t, h, "/api/fabric/port-load?switch="+url.QueryEscape(e.NPVCase.Switch)+"&port="+url.QueryEscape(e.NPVCase.PortChannel), &pl); code != 200 {
		t.Fatalf("port-load: %d", code)
	}
	if pl.Drain == nil || pl.Drain.Likely == nil || pl.Drain.Likely.WWPN != e.NPVCase.WWPN || pl.HostsTotal < 3 {
		t.Errorf("port-load drain %+v hosts %d", pl.Drain, pl.HostsTotal)
	}
	s, _ := snaps.Get()
	res, err := s.CheckResults(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, r := range res {
		got[r.ID] = r.Findings
	}
	for _, id := range []string{"zone_smart_no_role", "zone_smart_role_wrong", "zone_smart_off", "fcalias_unused", "fcalias_empty", "fcalias_dead_member"} {
		if got[id] == 0 && (id != "zone_smart_off" || e.SmartCase.OffSwitch != "") { // dr has hosts from 14 vCenters on
			t.Errorf("%s: no finding", id)
		}
	}
	if got["zone_smart_no_role"] != 1 || got["zone_smart_role_wrong"] != 1 || got["fcalias_empty"] != 1 {
		t.Errorf("planted once each: %v", got)
	}
	t.Logf("smart case %+v, multi-initiator %d, fcalias unused %d dead %d", e.SmartCase, got["zone_multi_initiator"], got["fcalias_unused"], got["fcalias_dead_member"])
}
