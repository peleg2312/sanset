package api

import (
	"testing"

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
		{"txwait under the warning: busy watch", host, ProblemPort{TxWaitPct: f(0.5), Util: f(0.75)}, false, portBusy, ""},
		{"saturated, no txwait", host, ProblemPort{Util: f(0.95)}, false, portBusy, "over-utilization"},
		{"crc beats txwait", host, ProblemPort{CRC: f(500), TxWaitPct: f(5)}, false, portErrors, "slow-drain"},
		{"down", host, ProblemPort{}, true, portDown, ""},
		{"unused", empty, ProblemPort{}, false, portUnused, ""},
		{"not zoned", unzoned, ProblemPort{}, false, portNoZone, ""},
		{"ok", host, ProblemPort{Util: f(0.3)}, false, portOK, ""},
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
		})
	}
}
