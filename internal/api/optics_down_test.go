package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// A shut port turns its laser off: its Tx and Rx read at the -40 dBm floor
// with nothing broken. Spare ports with an optic in them must not fill the
// "bad" list; a port that carried a login and went dark still counts on Rx.
func TestClassifyOpticsDownPorts(t *testing.T) {
	ports := []topology.FabricPort{
		{Switch: "s1", Fabric: "A", Port: "fc1/1", State: "down"},                                                  // spare, shut
		{Switch: "s1", Fabric: "A", Port: "fc1/2", State: "down", LastSeen: true, WWPN: "10:00:00:00:c9:00:00:02"}, // was in use, went dark
		{Switch: "s1", Fabric: "A", Port: "fc1/3", State: "down", Logins: 0, WWPN: "10:00:00:00:c9:00:00:03"},      // last login known: Rx judged
		{Switch: "s1", Fabric: "A", Port: "fc1/4", State: "up", Logins: 1, Host: "vc1/esx4"},                       // up: everything judged
		{Switch: "s1", Fabric: "A", Port: "fc1/5", State: "", Logins: 1, Host: "vc1/esx5"},                         // state unknown: judged
	}
	k := func(p string) string { return "s1/" + p }
	o := opticReadings{rx: map[string]float64{}, tx: map[string]float64{}, rxWarn: map[string]float64{}, rxAlarm: map[string]float64{},
		txWarn: map[string]float64{}, txAlarm: map[string]float64{}, rxNorm: map[string]float64{}}
	for _, p := range []string{"fc1/1", "fc1/2", "fc1/3", "fc1/4", "fc1/5"} {
		o.rx[k(p)], o.tx[k(p)] = -40, -40
		o.rxWarn[k(p)], o.rxAlarm[k(p)], o.txWarn[k(p)], o.txAlarm[k(p)] = -11, -15, -7.2, -11.2
		o.rxNorm[k(p)] = -3
	}
	o.rx[k("fc1/3")] = -3 // light arrives, the switch's own laser is off (shut)
	want := map[string]string{"fc1/1": "ok", "fc1/2": "bad", "fc1/3": "ok", "fc1/4": "bad", "fc1/5": "bad"}
	out := classifyOptics(ports, o, 1.5)
	for _, p := range out.Ports {
		if want[p.Port] != p.State {
			t.Errorf("%s: %s, want %s (%s)", p.Port, p.State, want[p.Port], p.Text)
		}
	}
	if out.Bad != 3 {
		t.Errorf("bad %d, want 3", out.Bad)
	}
}
