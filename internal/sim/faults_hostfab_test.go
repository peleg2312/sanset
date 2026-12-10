package sim

import "testing"

func TestFaultHostFab(t *testing.T) {
	e := New(Small, 1)
	q, s := e.HostFabQDepthHost(), e.HostFabSlowLUNHost()
	naa := e.Hosts[q].LUNs[0]
	for _, c := range []struct {
		fault bool
		host  int
		naa   string
		stat  string
		base  float64
		want  float64
	}{
		{false, q, naa, "maxQueueDepth_average", 64, 64},
		{true, q, naa, "maxQueueDepth_average", 64, 16},
		{true, q, naa, "queueLatency_average", 0.03, 6},
		{true, s, e.Hosts[s].LUNs[0], "deviceLatency_average", 1, 40},
		{true, s, e.Hosts[s].LUNs[len(e.Hosts[s].LUNs)-1], "deviceLatency_average", 1, 1},
	} {
		e.faults = map[string]bool{FaultHostFab: c.fault}
		if got := e.hostFabDisk(c.host, c.naa, c.stat, c.base); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
	e.faults = map[string]bool{FaultHostFab: true}
	if e.flowWeight(e.Hosts[e.HostFabNoisyHost()]) != 30 || e.flowWeight(e.Hosts[1]) != 1 {
		t.Error("noisy host weight")
	}
}
