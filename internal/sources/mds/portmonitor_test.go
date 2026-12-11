package mds

import (
	"os"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

func readPMon(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/pmon/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestParsePortMonitorReleases: the three syntaxes (6.2 port-type and mode E/F,
// 8.4 logical-type, 9.4 alerts/portguard/FPIN/DIRL) parse to the same model.
func TestParsePortMonitorReleases(t *testing.T) {
	for _, tc := range []struct {
		file, release    string
		edge, core       string
		slowEdge, slowCo int // -1: not set
		policies         int
		unknown          int // top-level unknown lines
		check            func(t *testing.T, c *PMonConfig)
	}{
		{file: "nxos-6.2.cfg", release: "6.2(13a)", edge: "EdgeOld", core: "CoreOld", slowEdge: 10, slowCo: -1, policies: 2,
			check: func(t *testing.T, c *PMonConfig) {
				if c.CongDrop["edge"] != 200 || c.NoCreditDrop["edge"] != 100 {
					t.Errorf("mode F timeouts: %v %v", c.CongDrop, c.NoCreditDrop)
				}
				if c.Policy("EdgeOld").Type != "edge" || c.Policy("CoreOld").Type != "core" {
					t.Error("port-type access-port/trunks not mapped to edge/core")
				}
				if k := c.Policy("EdgeOld").Counter("state-change"); k == nil || k.Monitored {
					t.Error("no monitor counter state-change not read")
				}
				if c.AtLeast(8, 1) {
					t.Error("6.2 is not 8.1+")
				}
			}},
		{file: "nxos-8.4.cfg", release: "8.4(2c)", edge: "EdgePorts", core: "CorePorts", slowEdge: 1, slowCo: 1, policies: 2,
			check: func(t *testing.T, c *PMonConfig) {
				k := c.Policy("EdgePorts").Counter("tx-slowport-oper-delay")
				if k.Mode != "absolute" || k.Rising != 50 || k.Poll != 1 || k.RisingEvent != 4 || k.Alerts != nil {
					t.Errorf("slowport counter: %+v", k)
				}
				if k := c.Policy("CorePorts").Counter("err-pkt-to-xbar"); k == nil || !k.Monitored || k.Rising != 50 {
					t.Errorf("monitor counter + counter line: %+v", k)
				}
				if c.TypeOverrides["fc1/1"] != "edge" || c.PortChannels != 1 || !c.NPIV {
					t.Errorf("interfaces: %v pc=%d npiv=%v", c.TypeOverrides, c.PortChannels, c.NPIV)
				}
				if len(c.Deactivated) != 1 || c.Deactivated[0] != "default" {
					t.Errorf("deactivated: %v", c.Deactivated)
				}
			}},
		{file: "nxos-9.4.cfg", release: "9.4(2a)", edge: "fabricmon_edge", core: "default", slowEdge: 5, slowCo: -1, policies: 1, unknown: 1,
			check: func(t *testing.T, c *PMonConfig) {
				p := c.Policy("fabricmon_edge")
				k := p.Counter("credit-loss-reco")
				if k.Portguard != "errordisable" || strings.Join(k.Alerts, ",") != "syslog,rmon" {
					t.Errorf("credit-loss-reco: %+v", k)
				}
				k = p.Counter("invalid-crc")
				if k.Warning != 2 || k.Portguard != "flap" {
					t.Errorf("invalid-crc: %+v", k)
				}
				k = p.Counter("txwait")
				if k.WarnSignal != 40 || k.AlarmSignal != 60 || k.Portguard != "congestion-signals" || k.Poll != 0 {
					t.Errorf("txwait FPIN: %+v", k)
				}
				if k := p.Counter("rx-datarate-burst"); k.Datarate != 90 || len(k.Alerts) != 3 {
					t.Errorf("burst: %+v", k)
				}
				if k := p.Counter("tx-overutilization"); len(k.Unknown) != 1 || k.Unknown[0] != "shiny-new-keyword" {
					t.Errorf("unknown token: %+v", k)
				}
				if len(p.Unknown) != 1 || p.Unknown[0] != "some-future-line 7" {
					t.Errorf("unknown policy line: %v", p.Unknown)
				}
				if len(c.FPM) != 5 || c.CheckInterval != 30 {
					t.Errorf("fpm %v check %d", c.FPM, c.CheckInterval)
				}
				if p.Effective("timeout-discards") != nil {
					t.Error("no monitor counter timeout-discards still monitored")
				}
				if e := p.Effective("sync-loss"); e == nil || e.Explicit {
					t.Error("sync-loss: default counter on default values")
				}
			}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			c := ParsePortMonitor(readPMon(t, tc.file))
			if c.Release != tc.release {
				t.Errorf("release %q", c.Release)
			}
			if p := c.Active("edge"); p == nil || p.Name != tc.edge {
				t.Errorf("edge active %+v", p)
			}
			if p := c.Active("core"); p == nil || p.Name != tc.core {
				t.Errorf("core active %+v", p)
			}
			for typ, want := range map[string]int{"edge": tc.slowEdge, "core": tc.slowCo} {
				got, ok := c.Slowport[typ]
				if !ok {
					got = -1
				}
				if got != want {
					t.Errorf("slowport %s = %d, want %d", typ, got, want)
				}
			}
			if len(c.Policies) != tc.policies || len(c.Unknown) != tc.unknown {
				t.Errorf("policies %d unknown %v", len(c.Policies), c.Unknown)
			}
			tc.check(t, c)
		})
	}
}

func TestParsePortMonitorOffAndNone(t *testing.T) {
	c := ParsePortMonitor("version 9.4(1)\nno port-monitor enable\n")
	if c.Enabled || c.Active("edge") != nil {
		t.Fatal("port monitor off")
	}
	c = ParsePortMonitor("version 9.4(1)\nno port-monitor activate default\n")
	if c.Active("edge") != nil || c.Active("core") != nil {
		t.Fatal("nothing active")
	}
	c = ParsePortMonitor("version 9.4(1)\nport-monitor name all1\n  logical-type all\nport-monitor activate all1\n")
	if c.Active("edge").Name != "all1" || c.Active("core").Name != "all1" {
		t.Fatal("all-type policy covers both")
	}
}

func kinds(fs []PMonFinding) map[string][]PMonFinding {
	m := map[string][]PMonFinding{}
	for _, f := range fs {
		m[f.Kind] = append(m[f.Kind], f)
	}
	return m
}

func one(configs map[string]string) []*PMonSwitch {
	fab := map[string]string{}
	for n := range configs {
		fab[n] = "A"
	}
	return AuditPortMonitor(configs, fab, NewPMonReference(config.PortMonitor{}), nil)
}

func TestAuditMatchesCiscoSample(t *testing.T) {
	r := one(map[string]string{"mds-a-01": readPMon(t, "nxos-8.4.cfg")})[0]
	if len(r.Findings) != 0 {
		t.Fatalf("Cisco's own sample should pass clean, got %+v", r.Findings)
	}
}

func TestAuditFindings94(t *testing.T) {
	r := one(map[string]string{"mds-a-01": readPMon(t, "nxos-9.4.cfg")})[0]
	k := kinds(r.Findings)
	want := map[string]string{ // kind -> severity of the first finding
		PMonDefaultOnly: "warn", PMonPortguardDown: "warn", PMonLooser: "warn", PMonNoSyslog: "info",
		PMonPortguardFlap: "info", PMonMissing: "warn", PMonSlowportHigh: "info", PMonSlowportOff: "warn",
		PMonUnknown: "info", PMonImplicit: "info",
	}
	for kind, sev := range want {
		if len(k[kind]) == 0 {
			t.Errorf("no %s finding", kind)
			continue
		}
		if k[kind][0].Severity != sev {
			t.Errorf("%s: severity %s, want %s (%s)", kind, k[kind][0].Severity, sev, k[kind][0].Text)
		}
	}
	lo := k[PMonLooser][0]
	if lo.Counter != "tx-credit-not-available" || !strings.Contains(lo.Text, "×4.0") {
		t.Errorf("looser: %+v", lo)
	}
	if fix := strings.Join(lo.Fix, "\n"); !strings.Contains(fix, "rising-threshold 10 event 4 falling-threshold 0 event 4 alerts syslog rmon") {
		t.Errorf("9.4 fix line has alerts: %s", fix)
	}
	if m := k[PMonMissing][0]; m.Counter != "timeout-discards" {
		t.Errorf("missing: %+v", m)
	}
	if pg := k[PMonPortguardDown][0]; strings.Contains(strings.Join(pg.Fix, " "), "portguard") {
		t.Errorf("fix should drop portguard: %v", pg.Fix)
	}
	if n := k[PMonNoSyslog][0]; !strings.Contains(n.Fix[1], "alerts syslog rmon") {
		t.Errorf("no-syslog fix: %v", n.Fix)
	}
	if u := k[PMonUnknown][0]; !strings.Contains(u.Text, "future-knob") || !strings.Contains(u.Text, "shiny-new-keyword") || !strings.Contains(u.Text, "some-future-line") {
		t.Errorf("unknown: %s", u.Text)
	}
	if r.Crit != 0 || r.Edge != "fabricmon_edge" || r.Core != "default" {
		t.Errorf("summary: crit %d edge %s core %s", r.Crit, r.Edge, r.Core)
	}
}

func TestAuditOldReleaseFixSyntax(t *testing.T) {
	r := one(map[string]string{"mds-a-01": readPMon(t, "nxos-6.2.cfg")})[0]
	k := kinds(r.Findings)
	off := k[PMonSlowportOff]
	if len(off) != 1 || off[0].Type != "core" || off[0].Fix[0] != "system timeout slowport-monitor 1 mode E" {
		t.Fatalf("slowport off on core with mode E fix: %+v", off)
	}
	for _, f := range r.Findings {
		for _, l := range f.Fix {
			if strings.Contains(l, "alerts") || strings.Contains(l, "logical-type") {
				t.Errorf("6.2 fix uses newer syntax: %s", l)
			}
		}
	}
}

func TestAuditOffNoneAndOneForAll(t *testing.T) {
	for _, tc := range []struct {
		name, cfg, kind, sev string
	}{
		{"off", "version 9.4(1)\nno port-monitor enable\n", PMonNotEnabled, "crit"},
		{"none npiv", "version 9.4(1)\nfeature npiv\nno port-monitor activate default\n", PMonNoPolicy, "crit"},
		{"none", "version 9.4(1)\nno port-monitor activate default\n", PMonNoPolicy, "warn"},
		{"default only", "version 9.4(1)\n", PMonDefaultOnly, "warn"},
		{"one for all", "version 9.4(1)\nport-monitor name P\n  logical-type all\nport-monitor activate P\n", PMonOneForAll, "info"},
		{"named core on edge", "version 9.4(1)\nport-monitor name CorePol\n  logical-type edge\nport-monitor activate CorePol\n", PMonEdgeCore, "warn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := one(map[string]string{"s": tc.cfg})[0]
			f := kinds(r.Findings)[tc.kind]
			if len(f) == 0 || f[0].Severity != tc.sev {
				t.Fatalf("want %s/%s, got %+v", tc.kind, tc.sev, r.Findings)
			}
		})
	}
}

func TestLooseness(t *testing.T) {
	rv := func(poll int, rising int64) PMonRefValue {
		return PMonRefValue{Poll: poll, Mode: "delta", Rising: rising}
	}
	for _, tc := range []struct {
		counter string
		poll    int
		rising  int64
		ref     PMonRefValue
		want    float64
	}{
		{"credit-loss-reco", 60, 4, rv(60, 4), 1},
		{"credit-loss-reco", 60, 8, rv(60, 4), 2},  // twice the count per interval
		{"credit-loss-reco", 30, 4, rv(60, 4), 2},  // same count in half the time: twice the rate
		{"credit-loss-reco", 120, 8, rv(60, 4), 1}, // same rate
		{"txwait", 1, 40, rv(1, 20), 2},            // percent: threshold ratio
		{"txwait", 5, 20, rv(1, 20), 5},            // percent over a 5x longer poll: short stalls averaged away
		{"txwait", 1, 10, rv(1, 20), 0.5},          // stricter
		{"txwait", 2, 10, rv(1, 20), 1},            // stricter threshold, longer poll: net same
		{"tx-slowport-oper-delay", 1, 100, rv(1, 50), 2},
	} {
		got := pmonLooseness(tc.counter, &PMonCounter{Poll: tc.poll, Rising: tc.rising}, tc.ref)
		if got < tc.want-1e-9 || got > tc.want+1e-9 {
			t.Errorf("%s poll %d rising %d: %v, want %v", tc.counter, tc.poll, tc.rising, got, tc.want)
		}
	}
}

func TestAuditPeersAndOverride(t *testing.T) {
	base := readPMon(t, "nxos-8.4.cfg")
	odd := strings.Replace(base, "counter txwait poll-interval 1 delta rising-threshold 20 event 4 falling-threshold 0 event 4\n  no monitor counter state-change\n  no monitor counter rx-datarate\nport-monitor name CorePorts",
		"counter txwait poll-interval 1 delta rising-threshold 30 event 4 falling-threshold 0 event 4\n  no monitor counter state-change\n  no monitor counter rx-datarate\nport-monitor name CorePorts", 1)
	if odd == base {
		t.Fatal("fixture edit failed")
	}
	configs := map[string]string{"mds-a-01": base, "mds-a-02": base, "mds-b-01": base, "mds-b-02": odd}
	fab := map[string]string{"mds-a-01": "A", "mds-a-02": "A", "mds-b-01": "B", "mds-b-02": "B"}
	twin := func(s string) string { return TwinOf(s, fab) }
	res := AuditPortMonitor(configs, fab, NewPMonReference(config.PortMonitor{}), twin)
	by := map[string]*PMonSwitch{}
	for _, r := range res {
		by[r.Switch] = r
	}
	if m := kinds(by["mds-b-02"].Findings)[PMonMajority]; len(m) != 1 || m[0].Counter != "txwait" || !strings.Contains(m[0].Text, "3 of 4") {
		t.Errorf("majority: %+v", by["mds-b-02"].Findings)
	}
	if tw := kinds(by["mds-a-02"].Findings)[PMonTwin]; len(tw) != 1 || !strings.Contains(tw[0].Text, "twin mds-b-02 (fabric B)") {
		t.Errorf("twin side: %+v", by["mds-a-02"].Findings)
	}
	if len(by["mds-a-01"].Findings) != 0 {
		t.Errorf("mds-a-01 clean: %+v", by["mds-a-01"].Findings)
	}
	// With the site's reference at 30 the odd one is the reference: the others are now stricter.
	ref := NewPMonReference(config.PortMonitor{Reference: []config.PortMonitorRef{{Type: "edge", Counter: "txwait", Poll: 1, Mode: "delta", Rising: 30, Event: 4}}})
	if ref.Overrides != 1 {
		t.Fatal("override not applied")
	}
	res = AuditPortMonitor(configs, fab, ref, twin)
	for _, r := range res {
		k := kinds(r.Findings)
		if r.Switch == "mds-b-02" && len(k[PMonLooser])+len(k[PMonStricter]) != 0 {
			t.Errorf("b-02 on reference: %+v", r.Findings)
		}
		if r.Switch == "mds-a-01" && len(k[PMonStricter]) != 1 {
			t.Errorf("a-01 stricter than site reference: %+v", r.Findings)
		}
	}
}
