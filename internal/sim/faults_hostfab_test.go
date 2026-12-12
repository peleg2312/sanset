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

func TestFaultFabPath(t *testing.T) {
	e := New(Small, 1)
	if a, w := e.FabPathAbortsHost(), e.FabWriteDelayHost(); a == "" || w == "" || a == w || a == e.DegradedPathHost() {
		t.Fatalf("hosts %q %q (degraded %q)", a, w, e.DegradedPathHost())
	}
	var ha, hw *Host
	for i := range e.Hosts {
		switch e.Hosts[i].Name {
		case e.FabPathAbortsHost():
			ha = e.Hosts[i]
		case e.FabWriteDelayHost():
			hw = e.Hosts[i]
		}
	}
	for _, c := range []struct {
		fault  string
		h      *Host
		fab    int
		second bool
		aborts bool
		wdelay bool
	}{
		{"", ha, 0, false, false, false},
		{FaultFabPathAborts, ha, 0, false, true, false},
		{FaultFabPathAborts, ha, 0, true, false, false}, // the other path stays clean
		{FaultFabPathAborts, ha, 1, false, false, false},
		{FaultFabWriteHostDelay, hw, 0, true, false, true},
		{FaultFabWriteHostDelay, ha, 0, false, false, false},
	} {
		e.faults = map[string]bool{c.fault: c.fault != ""}
		var f simFlow
		e.fabPathFlow(&f, c.h, c.fab, c.second)
		if f.aborts != c.aborts || f.wdelay != c.wdelay {
			t.Errorf("%+v: got aborts %v wdelay %v", c, f.aborts, f.wdelay)
		}
	}
	row := map[string]any{"total_read_io_count": "1000000", "total_write_io_count": "500000", "total_write_io_sequences_count": "400000",
		"total_write_io_time": "400000000", "total_time_metric_based_write_io_count": "400000"}
	fabPathRow(row, simFlow{aborts: true, wdelay: true})
	if row["read_io_aborts"] != "100" || row["write_io_aborts"] != "50" {
		t.Errorf("aborts %v %v", row["read_io_aborts"], row["write_io_aborts"])
	}
	if row["total_write_io_host_delay_time"] != "1800000000" || row["total_write_io_time"] != "2400000000" {
		t.Errorf("write delay %v, write time %v", row["total_write_io_host_delay_time"], row["total_write_io_time"])
	}
}
