package api

import (
	"fmt"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// The fabric page reads TxWait with the congestion page's rule: waiting on a
// busy link is a busy link, not slow drain.
func TestFabricPortState(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	host := topology.FabricPort{Switch: "s1", Port: "fc1/1", Logins: 1, WWPN: "20:00:00:25:b5:00:00:01", Host: "vc1/esx1", Zoned: true}
	unzoned := host
	unzoned.Zoned = false
	empty := topology.FabricPort{Switch: "s1", Port: "fc1/2"}
	fiUp := topology.FabricPort{Switch: "s1", Port: "fc11/5", Logins: 1, WWPN: "20:04:00:de:fb:0d:00:01", FIUplink: true}
	// An ISL has no login of its own: it is used, not "unused" (CRC on it was hidden).
	islPort := topology.FabricPort{Switch: "s1", Port: "fc2/1", State: "trunking", Mode: "TE"}
	fiPC := topology.FabricPort{Switch: "s1", Port: "port-channel5", State: "up", Mode: "F", Logins: 30, WWPN: "20:00:00:25:b5:00:00:09"}
	tests := []struct {
		name      string
		p         topology.FabricPort
		pp        ProblemPort
		mdown     bool
		state     string
		congCause string // what the congestion page calls the same port, "" = not listed
	}{
		{"txwait on a quiet link: slow drain", host, ProblemPort{TxWaitPct: f(5), Util: f(0.2)}, false, portDrain, "slow-drain"},
		{"txwait, no util reading: slow drain", host, ProblemPort{TxWaitPct: f(5)}, false, portDrain, "slow-drain"},
		{"txwait on a busy link: busy", host, ProblemPort{TxWaitPct: f(5), Util: f(0.8)}, false, portBusy, "over-utilization"},
		{"txwait on a saturated link: busy", host, ProblemPort{TxWaitPct: f(2), Util: f(0.95)}, false, portBusy, "over-utilization"},
		{"busy, no txwait, under port_bad: not a culprit", host, ProblemPort{TxWaitPct: f(0.5), Util: f(0.75)}, false, portOK, ""},
		{"just under port_bad, shown as 90%: not busy on either page", host, ProblemPort{Util: f(0.896)}, false, portOK, ""},
		{"saturated, no txwait", host, ProblemPort{Util: f(0.95)}, false, portBusy, "over-utilization"},
		{"crc beats txwait", host, ProblemPort{CRC: f(500), TxWaitPct: f(5)}, false, portErrors, "slow-drain"},
		{"down", host, ProblemPort{}, true, portDown, ""},
		{"unused", empty, ProblemPort{}, false, portUnused, ""},
		{"not zoned", unzoned, ProblemPort{}, false, portNoZone, ""},
		{"UCS FI uplink login, never zoned itself: ok", fiUp, ProblemPort{}, false, portOK, ""},
		{"ok", host, ProblemPort{Util: f(0.3)}, false, portOK, ""},
		{"ISL with CRC: errors, not unused", islPort, ProblemPort{CRC: f(500)}, false, portErrors, ""},
		{"quiet ISL: ok, not unused", islPort, ProblemPort{Util: f(0.1)}, false, portOK, ""},
		{"F port-channel to an FI, first vHBA unzoned: not 'not zoned'", fiPC, ProblemPort{}, false, portOK, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, cause := fabricPortState(tc.p, tc.pp, tc.mdown, 1, 0.7, 0.9)
			if st != tc.state {
				t.Errorf("state %s (%s), want %s", st, cause, tc.state)
			}
			if (st == portOK || st == portUnused) != (cause == "") {
				t.Errorf("state %s with cause %q", st, cause)
			}
			if tc.mdown || tc.p.Logins == 0 {
				return
			}
			// The congestion page on the same counters agrees on drain vs busy.
			ticks := func(pct *float64) float64 {
				if pct == nil {
					return 0
				}
				return *pct / 100 * 900 / 2.5e-6
			}
			k := tc.p.Switch + "/" + tc.p.Port
			c := congCounters{txw: map[string]float64{k: ticks(tc.pp.TxWaitPct)}, util: map[string]float64{}}
			if tc.pp.Util != nil {
				c.util[k] = *tc.pp.Util
			}
			out := classifyCongestion([]topology.FabricPort{tc.p}, c, 1, 0.7, 0.9)
			got := ""
			if len(out.Ports) == 1 {
				got = out.Ports[0].Cause
			}
			if got != tc.congCause {
				t.Errorf("congestion cause %q, want %q", got, tc.congCause)
			}
			if got == "slow-drain" && st != portDrain && st != portErrors {
				t.Errorf("congestion says slow drain, fabric says %s", st)
			}
			if got == "over-utilization" && st != portBusy {
				t.Errorf("congestion says over-utilization, fabric says %s", st)
			}
			// And back: every busy or drain port is a congestion culprit, so the counts agree.
			if (st == portBusy || st == portDrain) && got == "" {
				t.Errorf("fabric says %s, congestion lists no culprit", st)
			}
		})
	}
}

func TestFabricHealthCut(t *testing.T) {
	h := &FabricHealth{PortsSeen: 6260}
	// worst first, as loadFabric leaves them: down, errors, drain, busy
	for i, st := range []string{portDown, portErrors, portErrors, portDrain, portDrain, portDrain, portBusy} {
		f := "A"
		if i%2 == 1 {
			f = "B"
		}
		h.Problems = append(h.Problems, ProblemPort{Switch: "mds", Port: fmt.Sprint(i), Fabric: f, State: st})
	}
	for _, c := range []struct {
		name            string
		fabric, kind    string
		limit           int
		want, wantTotal int
		truncated       bool
		firstPort       string
	}{
		{"all fits", "", "", 200, 7, 7, false, "0"},
		{"worst two", "", "", 2, 2, 7, true, "0"},
		{"drain only", "", portDrain, 2, 2, 3, true, "3"},
		{"fabric B", "B", "", 10, 3, 3, false, "1"},
		{"fabric B drain", "B", portDrain, 10, 2, 2, false, "3"},
		{"none", "", portNoZone, 10, 0, 0, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := h.cut(c.fabric, c.kind, c.limit)
			if len(out.Problems) != c.want || out.ProblemsTotal != c.wantTotal || out.Truncated != c.truncated {
				t.Fatalf("%d rows, total %d, truncated %t; want %d, %d, %t", len(out.Problems), out.ProblemsTotal, out.Truncated, c.want, c.wantTotal, c.truncated)
			}
			if c.want > 0 && out.Problems[0].Port != c.firstPort {
				t.Errorf("first row %s, want %s", out.Problems[0].Port, c.firstPort)
			}
			if out.ProblemCounts[portDrain] != 3 || out.ProblemCounts[portErrors] != 2 || out.ProblemCounts[portDown] != 1 {
				t.Errorf("counts per kind cover every problem port: %v", out.ProblemCounts)
			}
			if out.Problems == nil {
				t.Error("Problems must stay a list, not null")
			}
		})
	}
	if len(h.Problems) != 7 || h.ProblemCounts != nil {
		t.Error("cut changed the cached answer")
	}
}

func TestClassifyPortUsesThresholds(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	used := topology.FabricPort{Logins: 1, WWPN: "10:00:00:00:00:00:00:01", Zoned: true}
	def := config.DefaultThresholds
	strict := def
	strict.PortWarn, strict.PortBad, strict.TxWaitWarn = 50, 60, 0.5
	for _, c := range []struct {
		name      string
		util, txw *float64
		th        config.Thresholds
		want      string
	}{
		{"util 65% default", f(0.65), nil, def, portOK},
		{"util 65% strict", f(0.65), nil, strict, portBusy},
		{"util 75% default: under port_bad, no TxWait", f(0.75), nil, def, portOK},
		{"util 95% default", f(0.95), nil, def, portBusy},
		{"txwait 0.6% default", nil, f(0.6), def, portOK},
		{"txwait 0.6% strict", nil, f(0.6), strict, portDrain},
		{"txwait 1% default", nil, f(1), def, portDrain},
	} {
		pp := ProblemPort{Util: c.util, TxWaitPct: c.txw}
		classifyPort(&pp, used, false, &c.th)
		if pp.State != c.want {
			t.Errorf("%s: %s, want %s", c.name, pp.State, c.want)
		}
	}
	pp := ProblemPort{Util: f(0.95)}
	classifyPort(&pp, used, false, &def)
	if pp.Cause != "Port saturated" {
		t.Errorf("95%%: cause %q", pp.Cause)
	}
}

// A port with nothing logged in now says what was there last (a flapping HBA).
func TestAttachedLastSeen(t *testing.T) {
	for _, c := range []struct {
		p    topology.FabricPort
		want string
	}{
		{topology.FabricPort{Host: "vc01/esx1", WWPN: "20:00", Logins: 1}, "esx1"},
		{topology.FabricPort{Host: "vc01/esx1", WWPN: "20:00", LastSeen: true}, "esx1 (last seen)"},
		{topology.FabricPort{WWPN: "50:00:09:73:00:00:00:01", LastSeen: true}, "PowerMax front-end port (last seen)"},
		{topology.FabricPort{WWPN: "50:00:09:73:00:00:00:01", Array: "000197900597", ArrayPort: "FA-1D:4"}, "PowerMax 000197900597 FA-1D:4"},
		{topology.FabricPort{WWPN: "20:03:00:a0:98:6e:00:42", Array: "ntap-01", ArrayPort: "svm1/lif2", LastSeen: true}, "ntap-01 svm1/lif2 (last seen)"},
		{topology.FabricPort{}, ""},
	} {
		if got := attached(c.p); got != c.want {
			t.Errorf("attached(%+v) = %q, want %q", c.p, got, c.want)
		}
	}
}

// A link that went down and came back within 15 minutes is not "Link down":
// it is up now and is shown as a bounce. An empty port is never down.
func TestLinkDown(t *testing.T) {
	m := func(v float64) map[string]float64 { return map[string]float64{"sw/fc1/1": v} }
	for _, tc := range []struct {
		name          string
		up, now, was  map[string]float64
		used          bool
		down, bounced bool
	}{
		{"down now, logins", m(0), m(0), m(1), true, true, false},
		{"down now, was up today", m(0), m(0), m(1), false, true, false},
		{"empty port, never up", m(0), m(0), m(0), false, false, false},
		{"came back up", m(0), m(1), m(1), true, false, true},
		{"up all the time", m(1), m(1), m(1), true, false, false},
		{"no last value: the 15-minute minimum", m(0), nil, m(1), true, true, false},
	} {
		d, b := linkDown(tc.up, tc.now, tc.was, "sw/fc1/1", tc.used)
		if d != tc.down || b != tc.bounced {
			t.Errorf("%s: down %v bounced %v, want %v %v", tc.name, d, b, tc.down, tc.bounced)
		}
	}
}
