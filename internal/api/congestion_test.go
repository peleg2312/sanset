package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestClassifyCongestion(t *testing.T) {
	ports := []topology.FabricPort{
		{Switch: "s1", Fabric: "A", Port: "fc1/1", Mode: "F", Logins: 1, WWPN: "20:00:00:25:b5:00:00:01", Host: "vc1/esx1"},
		{Switch: "s1", Fabric: "A", Port: "fc1/2", Mode: "F", Logins: 1, WWPN: "20:00:00:25:b5:00:00:02", Host: "vc1/esx2"},
		{Switch: "s1", Fabric: "A", Port: "fc9/1", Mode: "F", Logins: 1, WWPN: "50:00:09:73:00:00:00:01", Array: "000197900412", ArrayPort: "FA-1D:4"},
		{Switch: "s1", Fabric: "A", Port: "port-channel1", Mode: "E"},
		{Switch: "s2", Fabric: "A", Port: "port-channel1", Mode: "E"},
		{Switch: "s1", Fabric: "A", Port: "fc1/3", Mode: "F", Logins: 1, Host: "vc1/esx3"},
	}
	ticks := func(pct float64) float64 { return pct / 100 * 900 / 2.5e-6 }
	c := congCounters{
		txw:  map[string]float64{"s1/fc1/1": ticks(17), "s2/port-channel1": ticks(5)},
		rxw:  map[string]float64{"s1/fc9/1": ticks(4), "s1/port-channel1": ticks(8)},
		util: map[string]float64{"s1/fc1/2": 0.95, "s1/fc1/3": 0.2},
		loss: map[string]float64{"s1/fc1/1": 2},
	}
	out := classifyCongestion(ports, c, 1, 0.7, 0.9)
	if out.Culprits != 2 || out.Victims != 1 || out.Spreading != 2 || !out.RxWait {
		t.Fatalf("counts %+v", out)
	}
	want := map[string]string{"s1/fc1/1": "slow-drain", "s1/fc1/2": "over-utilization", "s1/fc9/1": "victim", "s1/port-channel1": "isl-rx", "s2/port-channel1": "isl-tx"}
	for _, p := range out.Ports {
		if want[p.Switch+"/"+p.Port] != p.Cause {
			t.Errorf("%s/%s: %s, want %s", p.Switch, p.Port, p.Cause, want[p.Switch+"/"+p.Port])
		}
	}
	if out.Ports[0].Port != "fc1/1" || out.Ports[0].TxWaitPct != 17 || out.Ports[0].Attached != "esx1" {
		t.Errorf("worst culprit first: %+v", out.Ports[0])
	}
	if a := out.Ports[len(out.Ports)-1]; a.Attached != "PowerMax 000197900412 FA-1D:4" || a.Array != "000197900412" || a.ArrayPort != "FA-1D:4" {
		t.Errorf("array port named %q (array %q port %q)", a.Attached, a.Array, a.ArrayPort)
	}
	if out.Ports[0].Array != "" {
		t.Errorf("host port has an array: %+v", out.Ports[0])
	}
}

// Kinds at site shapes: an F port-channel to a UCS FI is a culprit/victim
// port, not a spreading ISL; an NPV MDS's NP uplink spreads as an ISL does.
func TestClassifyCongestionKinds(t *testing.T) {
	ports := []topology.FabricPort{
		{Switch: "s1", Fabric: "A", Port: "port-channel5", Mode: "F", State: "up", Logins: 30, WWPN: "20:00:00:25:b5:00:00:01"},
		{Switch: "s1", Fabric: "A", Port: "fc1/7", Mode: "NP", State: "up"},
		{Switch: "s1", Fabric: "A", Port: "port-channel9", State: "up", MemberModes: []string{"TE"}},
	}
	ticks := func(pct float64) float64 { return pct / 100 * 900 / 2.5e-6 }
	c := congCounters{txw: map[string]float64{"s1/port-channel5": ticks(5), "s1/fc1/7": ticks(5), "s1/port-channel9": ticks(5)},
		util: map[string]float64{"s1/port-channel5": 0.2}}
	out := classifyCongestion(ports, c, 1, 0.7, 0.9)
	want := map[string][2]string{"port-channel5": {"fi", "slow-drain"}, "fc1/7": {"core", "isl-tx"}, "port-channel9": {"isl", "isl-tx"}}
	for _, p := range out.Ports {
		if w := want[p.Port]; p.Kind != w[0] || p.Cause != w[1] {
			t.Errorf("%s: %s/%s, want %v", p.Port, p.Kind, p.Cause, w)
		}
	}
	if len(out.Ports) != 3 {
		t.Errorf("ports %d", len(out.Ports))
	}
}

func TestTxWaitCause(t *testing.T) {
	for _, tc := range []struct {
		util float64
		want string
	}{{0, "slow-drain"}, {0.69, "slow-drain"}, {0.7, "over-utilization"}, {0.95, "over-utilization"}} {
		if got := txWaitCause(tc.util, 0.7); got != tc.want {
			t.Errorf("txWaitCause(%v) = %s, want %s", tc.util, got, tc.want)
		}
	}
}

func TestCongestionView(t *testing.T) {
	v := &congestionResp{Ports: []CongestedPort{
		{Switch: "s1", Port: "fc1/1", Role: "culprit"},
		{Switch: "s2", Port: "fc1/1", Role: "culprit"},
		{Switch: "s1", Port: "port-channel1", Role: "spreading"},
		{Switch: "s1", Port: "fc1/4", Role: "victim"},
	}, Culprits: 2, Spreading: 1, Victims: 1}
	if got := congestionView(v, ""); got != v {
		t.Error("no switch: the cached answer as it is")
	}
	got := congestionView(v, "s1")
	if len(got.Ports) != 3 || got.Culprits != 1 || got.Spreading != 1 || got.Victims != 1 {
		t.Errorf("s1: %+v", got)
	}
	if got := congestionView(v, "s9"); got.Ports == nil || len(got.Ports) != 0 || got.Culprits != 0 {
		t.Errorf("s9: %+v", got)
	}
	if len(v.Ports) != 4 || v.Culprits != 2 {
		t.Fatal("the cached answer changed")
	}
}
