package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// Site shape: a UCS FI on an F port-channel. Its members are reported through
// the port-channel, not as four more "other" culprits.
func TestCongestionPortChannelMembersFolded(t *testing.T) {
	ports := []topology.FabricPort{
		{Switch: "sw", Fabric: "A", Port: "port-channel1", Mode: "F", State: "up", Logins: 40},
		{Switch: "sw", Fabric: "A", Port: "fc1/1", Mode: "F", State: "up", Channel: "port-channel1"},
		{Switch: "sw", Fabric: "A", Port: "fc1/2", Mode: "F", State: "up", Channel: "port-channel1"},
		{Switch: "sw", Fabric: "A", Port: "fc1/9", Mode: "F", State: "up", Logins: 1, Host: "vc/esx1"},
	}
	c := congCounters{util: map[string]float64{"sw/port-channel1": 0.95, "sw/fc1/1": 0.95, "sw/fc1/2": 0.95, "sw/fc1/9": 0.1}, txw: map[string]float64{}}
	out := classifyCongestion(ports, c, 1, 0.7, 0.9)
	for _, p := range out.Ports {
		if p.Port == "fc1/1" || p.Port == "fc1/2" {
			t.Errorf("member listed on its own: %+v", p)
		}
		if p.Port == "port-channel1" && p.Kind != "fi" {
			t.Errorf("FI port-channel kind %q", p.Kind)
		}
	}
}
