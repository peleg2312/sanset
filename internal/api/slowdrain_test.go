package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestSlowDrainHostFPIN: the driver and ESXi table, never a guess.
func TestSlowDrainHostFPIN(t *testing.T) {
	site := []config.HostFPINRow{{Driver: "lpfc", MinVersion: "14.4.0", MinESXi: "8.0U3e", Note: "checked with Broadcom"}}
	for _, c := range []struct {
		esxi, drv string
		site      []config.HostFPINRow
		want      string
	}{
		{"", "nfnic 5.0.0.45", nil, sdUnknown},                                                     // no ESXi build
		{"7.0U3", "nfnic 5.0.0.45", nil, sdNo},                                                     // no FPIN in ESXi 7
		{"8.0", "nfnic 5.0.0.45", nil, sdNo},                                                       // 8.0 GA: before U2
		{"8.0U2", "nfnic 5.0.0.45", nil, sdBug},                                                    // the StorageFPIN bug
		{"8.0U3b", "nfnic 5.0.0.43", nil, sdBug},                                                   // the demo's hosts
		{"8.0U3d", "nfnic 5.0.0.46", nil, sdBug},                                                   // fixed only in U3e
		{"8.0U3e", "nfnic 5.0.0.45", nil, sdYes},                                                   // Cisco VIC 4.3(5)
		{"8.0U3e", "nfnic-5.0.0.50", nil, sdYes},                                                   // name-version form
		{"8.0U3e", "nfnic 5.0.0.43", nil, sdNo},                                                    // driver too old
		{"8.0U3e", "nfnic", nil, sdUnknown},                                                        // no driver version
		{"8.0U3e", "", nil, sdUnknown},                                                             // no driver
		{"8.0U3e", "lpfc 14.4.576.11", nil, sdUnknown},                                             // no documented minimum
		{"8.0U3e", "qlnativefc 5.4.81.2-1OEM.800", nil, sdUnknown},                                 // no documented minimum
		{"8.0U3e", "lpfc 14.4.576.11", site, sdYes},                                                // site row
		{"8.0U3b", "lpfc 14.4.576.11", site, sdBug},                                                // site row needs U3e
		{"8.0U3e", "lpfc 14.2.0.10", site, sdUnknown},                                              // below the site row
		{"9.0", "nfnic 5.0.0.45", nil, sdYes},                                                      // ESXi 9
		{"8.0.3-24022510", "nfnic 5.0.0.45", nil, sdBug},                                           // U3 GA by build
		{"8.0.3-24674464", "nfnic 5.0.0.45", nil, sdYes},                                           // U3e by build
		{"8.0.2-22380479", "nfnic 5.0.0.45", nil, sdBug},                                           // U2 GA by build
		{"7.0.3-21424296", "nfnic 5.0.0.45", nil, sdNo},                                            // 7.0 by build
		{"8.0U3e", "brcmfcoe 12.0", nil, sdUnknown},                                                // not in the table
		{"8.0U3e", "nfnic 5.0.0.45", []config.HostFPINRow{{Driver: "nfnic", Verdict: "no"}}, sdNo}, // site says no
	} {
		got, why, _ := hostFPIN(c.esxi, c.drv, c.site)
		if got != c.want || why == "" {
			t.Errorf("%s %q: %s (%s), want %s", c.esxi, c.drv, got, why, c.want)
		}
	}
}

// TestSlowDrainNXOS: FPIN and DIRL from 8.5(1).
func TestSlowDrainNXOS(t *testing.T) {
	for _, c := range []struct{ v, fpin, dirl string }{
		{"8.4(2c)", sdNo, sdNo}, {"8.5(1)", sdYes, sdYes}, {"9.3(2)", sdYes, sdYes}, {"9.4(2a)", sdYes, sdYes},
		{"8.2(1)", sdNo, sdNo}, {"", sdUnknown, sdUnknown}, {"n/a", sdUnknown, sdUnknown},
	} {
		f, d, _ := nxosCan(c.v)
		if f != c.fpin || d != c.dirl {
			t.Errorf("%s: fpin %s dirl %s", c.v, f, d)
		}
	}
	if _, _, note := nxosCan("8.5(1)"); !strings.Contains(note, "preview") {
		t.Errorf("8.5(1) note %q", note)
	}
}

// TestSlowDrainParseConfig: the lines that matter, from the active edge policy only.
func TestSlowDrainParseConfig(t *testing.T) {
	base := mds.SampleConfig(mds.SampleSpec{Switch: "mds-a-01", Fabric: "A", VSAN: 10, Ports: 4})
	p := parseProtection(base)
	// The sample is Cisco's sample policy (docs/port-monitor.md): no portguard, slowport 1 ms.
	if !p.Known || p.FPM || len(p.Actions) != 0 || p.SlowportMs != 1 || p.CongDropMs != 200 || p.NoCreditDropMs != 100 || p.Version != "9.4(1)" {
		t.Errorf("sample: %+v", p)
	}
	if p := parseProtection(mds.SampleProtect(base, "flap", false)); len(p.Actions) != 1 || p.Actions[0] != "flap" || p.FPM {
		t.Errorf("flap: %+v", p)
	}
	p = parseProtection(mds.SampleProtect(base, "dirl+fpin", true))
	if !p.FPM || !p.has("DIRL") || !p.has("FPIN") || !p.has("congestion-signals") || p.has("flap") || p.SlowportMs != 10 || p.NoCreditDropMs != 300 {
		t.Errorf("dirl+fpin: %+v", p)
	}
	if p := parseProtection(mds.SampleProtect(base, "none", false)); len(p.Actions) != 0 || p.FPM {
		t.Errorf("none: %+v", p)
	}
	// An inactive policy, a core policy and core timeouts do not count; 8.x "mode F" does.
	cfg := `feature fpm
port-monitor name edge_off
  logical-type edge
  counter txwait poll-interval 1 delta rising-threshold 30 event 4 falling-threshold 10 event 4 portguard DIRL
port-monitor name core_pol
  logical-type core
  counter credit-loss-reco poll-interval 1 delta rising-threshold 1 event 4 falling-threshold 0 event 4 portguard errordisable
port-monitor name all_pol
  counter tx-credit-not-available poll-interval 1 delta rising-threshold 10 event 4 falling-threshold 0 event 4 portguard errordisable
port-monitor activate core_pol
port-monitor activate all_pol
system timeout congestion-drop 200 logical-type core
system timeout no-credit-drop 100 mode F
system timeout slowport-monitor 25 logical-type edge
`
	p = parseProtection(cfg)
	if p.has("DIRL") || !p.has("errordisable") || len(p.Policies) != 1 || p.CongDropMs != 500 || p.NoCreditDropMs != 100 || p.SlowportMs != 25 {
		t.Errorf("mixed: %+v", p)
	}
}

// TestSlowDrainCoverage: what counts as protected.
func TestSlowDrainCoverage(t *testing.T) {
	for _, c := range []struct {
		c    sideCover
		want string
	}{
		{sideCover{DIRL: sdYes, SwitchFPIN: sdNo, Portguard: sdNo, HostFPIN: sdNo}, "protected"},
		{sideCover{DIRL: sdNo, SwitchFPIN: sdYes, Portguard: sdNo, HostFPIN: sdYes}, "protected"},
		{sideCover{DIRL: sdNo, SwitchFPIN: sdYes, Portguard: sdNo, HostFPIN: sdBug}, "unprotected"}, // the switch sends, the host must not act
		{sideCover{DIRL: sdNo, SwitchFPIN: sdNo, Portguard: sdNo, HostFPIN: sdYes}, "unprotected"},  // the host could act, nothing is sent
		{sideCover{DIRL: sdNo, SwitchFPIN: sdNo, Portguard: sdYes, HostFPIN: sdNo}, "portguard"},
		{sideCover{DIRL: sdNo, SwitchFPIN: sdYes, Portguard: sdNo, HostFPIN: sdUnknown}, "unknown"},
		{sideCover{DIRL: sdUnknown, SwitchFPIN: sdUnknown, Portguard: sdUnknown, HostFPIN: sdNo}, "unknown"},
		{sideCover{DIRL: sdNo, SwitchFPIN: sdNo, Portguard: sdNo, HostFPIN: sdUnknown}, "unprotected"},
	} {
		if got, _ := coverage(c.c); got != c.want {
			t.Errorf("%+v: %s, want %s", c.c, got, c.want)
		}
	}
	// The switch side: the release, feature fpm and the action all needed.
	dirl := parseProtection("feature fpm\nport-monitor name p\n  counter txwait poll-interval 1 delta rising-threshold 30 event 4 falling-threshold 10 event 4 portguard DIRL\nport-monitor activate p\n")
	noFPM := parseProtection("port-monitor name p\n  counter txwait poll-interval 1 delta rising-threshold 30 event 4 falling-threshold 10 event 4 portguard DIRL\nport-monitor activate p\n")
	for _, c := range []struct {
		ver  string
		p    switchProt
		dirl string
	}{
		{"9.3(2)", dirl, sdYes}, {"8.4(2c)", dirl, sdNo}, {"9.3(2)", noFPM, sdNo}, {"", dirl, sdUnknown}, {"9.3(2)", switchProt{}, sdUnknown}, {"8.4(2c)", switchProt{}, sdNo},
	} {
		if _, d, _ := switchSides(c.ver, c.p); d != c.dirl {
			t.Errorf("%s %+v: dirl %s, want %s", c.ver, c.p, d, c.dirl)
		}
	}
}

// TestBuildSlowDrain: offenders, the shared UCS uplink and the ranking.
func TestBuildSlowDrain(t *testing.T) {
	day := func(ws ...float64) *sdHist {
		h := &sdHist{windows: map[int64]float64{}, loss: map[int64]float64{}}
		for i, w := range ws {
			h.windows[int64(20000+i)] = w
		}
		return h
	}
	cfgDIRL := mds.SampleProtect(mds.SampleConfig(mds.SampleSpec{Switch: "sw1", Fabric: "A", VSAN: 10, Ports: 4}), "dirl", false)
	cfgNone := mds.SampleProtect(mds.SampleConfig(mds.SampleSpec{Switch: "sw2", Fabric: "A", VSAN: 10, Ports: 4}), "none", false)
	in := slowDrainInput{
		switches: []topology.Switch{{Name: "sw1", Fabric: "A"}, {Name: "sw2", Fabric: "A"}, {Name: "sw3", Fabric: "B"}},
		ports: []topology.FabricPort{
			{Switch: "sw1", Fabric: "A", Port: "fc1/1", Mode: "F", State: "up", Logins: 1, WWPN: "w1", Host: "vc/h1"},
			{Switch: "sw2", Fabric: "A", Port: "fc1/2", Mode: "F", State: "up", Logins: 1, WWPN: "w2", Host: "vc/h2"},
			{Switch: "sw2", Fabric: "A", Port: "fc1/3", Mode: "F", State: "up", Logins: 3, WWPN: "fi", FIUplink: true},
			{Switch: "sw2", Fabric: "A", Port: "fc1/4", Mode: "F", State: "up", Logins: 1, WWPN: "w4", Host: "vc/h4"},
			{Switch: "sw3", Fabric: "B", Port: "fc1/1", Mode: "F", State: "up", Logins: 1, WWPN: "w5", Host: "vc/h5"},
		},
		logins: []topology.SlowDrainLogin{
			{Switch: "sw1", Port: "fc1/1", WWPN: "w1", Host: "vc/h1", VMs: 10},
			{Switch: "sw2", Port: "fc1/2", WWPN: "w2", Host: "vc/h2", VMs: 20},
			{Switch: "sw2", Port: "fc1/3", WWPN: "w3a", Host: "vc/h3a", VMs: 5},
			{Switch: "sw2", Port: "fc1/3", WWPN: "w3b", Host: "vc/h3b", VMs: 5},
			{Switch: "sw2", Port: "fc1/4", WWPN: "w4", Host: "vc/h4", VMs: 1},
			{Switch: "sw3", Port: "fc1/1", WWPN: "w5", Host: "vc/h5", VMs: 1},
		},
		hosts: []topology.InteropHost{
			{VC: "vc", Name: "h1", ESXi: "8.0U3b", HBAs: []topology.InteropHBA{{WWPN: "w1", Driver: "nfnic 5.0.0.43"}}},
			{VC: "vc", Name: "h2", ESXi: "8.0U3e", HBAs: []topology.InteropHBA{{WWPN: "w2", Driver: "nfnic 5.0.0.46"}}},
			{VC: "vc", Name: "h3a", ESXi: "8.0U3e", HBAs: []topology.InteropHBA{{WWPN: "w3a", Driver: "nfnic 5.0.0.46"}}},
			{VC: "vc", Name: "h3b", ESXi: "8.0U3b", HBAs: []topology.InteropHBA{{WWPN: "w3b", Driver: "nfnic 5.0.0.43"}}},
			{VC: "vc", Name: "h4", ESXi: "8.0U3e", HBAs: []topology.InteropHBA{{WWPN: "w4", Driver: "nfnic 5.0.0.46"}}},
		},
		configs:  map[string]topology.LatestConfig{"sw1": {Switch: "sw1", Day: "2026-12-10", Text: cfgDIRL}, "sw2": {Switch: "sw2", Day: "2026-12-10", Text: cfgNone}},
		versions: map[string]string{"sw1": "9.3(2)", "sw2": "9.3(2)"},
		hist: map[string]*sdHist{
			"sw1/fc1/1": day(3, 2),    // DIRL on sw1: protected
			"sw2/fc1/2": day(2, 2, 1), // no switch action: unprotected though the host could act
			"sw2/fc1/3": day(5, 5),    // UCS uplink, two hosts
			"sw2/fc1/4": day(9),       // one day only: not a repeat offender
			"sw3/fc1/1": day(2, 2),    // no config copy, no version: unknown
		},
		cfg: config.SlowDrainCfg{}.WithDefaults(),
	}
	sws, offs := buildSlowDrain(in)
	if len(sws) != 3 || len(offs) != 4 {
		t.Fatalf("%d switches, %d offenders: %+v", len(sws), len(offs), offs)
	}
	by := map[string]SlowDrainOffender{}
	for _, o := range offs {
		by[o.Switch+"/"+o.Port] = o
	}
	if o := by["sw1/fc1/1"]; o.Coverage != "protected" || o.DIRL != sdYes || o.HostFPIN != sdBug || o.Windows != 5 || o.Days != 2 || o.VMsOnSwitch != 10 || o.Score != 50 {
		t.Errorf("sw1: %+v", o)
	}
	if o := by["sw2/fc1/2"]; o.Coverage != "unprotected" || o.HostFPIN != sdYes || o.Host != "vc/h2" || o.VMsOnSwitch != 31 {
		t.Errorf("sw2 host: %+v", o)
	}
	if o := by["sw2/fc1/3"]; o.Kind != "fi" || !o.Shared || o.Hosts != 2 || o.HostFPIN != sdBug || o.Coverage != "unprotected" || o.Score != 10*31 {
		t.Errorf("uplink: %+v", o)
	}
	if o := by["sw3/fc1/1"]; o.Coverage != "unknown" {
		t.Errorf("sw3: %+v", o)
	}
	// Unprotected first, by score: the uplink (310) before the host port (155).
	if offs[0].Port != "fc1/3" || offs[1].Port != "fc1/2" || offs[3].Coverage != "protected" {
		t.Errorf("order: %s %s %s %s", offs[0].Port, offs[1].Port, offs[2].Coverage, offs[3].Coverage)
	}
	if sws[1].Unprotected != 2 || sws[1].Hosts != 4 || sws[1].HostFPIN[sdYes] != 3 || len(sws[1].Fix) == 0 || sws[2].ConfigDay != "" {
		t.Errorf("switches: %+v", sws)
	}
	v := slowDrainView(&slowDrainSet{switches: sws, offenders: offs}, slowDrainFilter{coverage: "unprotected"}, 0, 1)
	if v.Total != 2 || len(v.Offenders) != 1 || v.Coverage["protected"] != 1 || len(v.Fabrics) != 2 || len(v.Rules) == 0 {
		t.Errorf("view: total %d %+v", v.Total, v.Coverage)
	}
	if v := slowDrainView(&slowDrainSet{switches: sws, offenders: offs}, slowDrainFilter{fabric: "B"}, 0, 50); v.Total != 1 || len(v.Switches) != 1 {
		t.Errorf("fabric B: %d", v.Total)
	}
}

// TestDemoSlowDrain: the demo has repeat offenders with and without
// protection, on switches with and without DIRL.
func TestDemoSlowDrain(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	var ds []demo.Source
	for _, sw := range e.MDS {
		ds = append(ds, demo.Source{Type: "mds", Name: sw})
	}
	vm := httptest.NewServer(&demo.Metrics{E: e, Sources: ds})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := s.Handler()
	var v slowDrainResp
	if code := get(t, h, "/api/fabric/slowdrain?limit=500", &v); code != 200 {
		t.Fatalf("slowdrain %d", code)
	}
	if len(v.Errors) != 0 {
		t.Errorf("errors: %v", v.Errors)
	}
	if len(v.Switches) != 12 || v.Total < 5 {
		t.Fatalf("%d switches, %d offenders", len(v.Switches), v.Total)
	}
	t.Logf("%d offenders, coverage %v", v.Total, v.Coverage)
	for _, o := range v.Offenders {
		t.Logf("%s %s %s %s windows %d days %d loss %d score %d: %s / host %s", o.Coverage, o.Switch, o.Port, o.Kind, o.Windows, o.Days, o.CreditLoss, o.Score, o.How, o.HostFPIN)
	}
	noDIRL, withDIRL := 0, 0
	for _, sw := range v.Switches {
		if sw.ConfigDay == "" || sw.Version == "" {
			t.Errorf("%s: no config or version: %+v", sw.Switch, sw)
		}
		switch sw.CanDIRL {
		case sdNo:
			noDIRL++
		case sdYes:
			withDIRL++
		}
		if strings.HasSuffix(sw.Switch, "-01") && (sw.DIRL != sdYes || sw.SendsFPIN != sdYes || sw.SlowportMs == 0) {
			t.Errorf("%s: %+v", sw.Switch, sw)
		}
		if strings.HasSuffix(sw.Switch, "-05") && (sw.CanDIRL != sdNo || sw.Portguard != sdYes) {
			t.Errorf("%s: %+v", sw.Switch, sw)
		}
	}
	if noDIRL == 0 || withDIRL == 0 {
		t.Errorf("releases: %d without DIRL, %d with", noDIRL, withDIRL)
	}
	if v.Coverage["unprotected"] == 0 || v.Coverage["protected"]+v.Coverage["portguard"] == 0 {
		t.Errorf("coverage: %+v", v.Coverage)
	}
	for _, o := range v.Offenders {
		if o.Windows+o.CreditLoss < v.MinWindows || o.Days < v.MinDays || o.Score <= 0 || o.HostFPIN == "" {
			t.Errorf("offender %+v", o)
		}
		if o.Kind != "array" && o.HostFPIN == sdYes {
			t.Errorf("demo hosts run 8.0U3b/c: %+v", o)
		}
	}
	// Filters: one switch, one coverage.
	var one slowDrainResp
	get(t, h, "/api/fabric/slowdrain?coverage=unprotected&limit=1", &one)
	if one.Total != v.Coverage["unprotected"] || len(one.Offenders) != 1 || one.Offenders[0].Coverage != "unprotected" {
		t.Errorf("filter: %d of %d", one.Total, v.Coverage["unprotected"])
	}
	// The MCP tool answers too.
	out, isErr, err := s.RunTool(context.Background(), "slow_drain_coverage", map[string]any{"coverage": "unprotected"})
	if err != nil || isErr || !strings.Contains(out, "Offenders") {
		t.Errorf("tool: %v %.200s", err, out)
	}
}
