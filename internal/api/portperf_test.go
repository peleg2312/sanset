package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func lifs(busy ...float64) []TargetPortHealth {
	var out []TargetPortHealth
	for i, b := range busy {
		out = append(out, TargetPortHealth{Platform: "netapp", System: "ntap-01", Name: []string{"lif_fc_a1", "lif_fc_a2", "lif_fc_b1", "lif_fc_b2"}[i],
			Busy: fp(b), LatMs: fp(0.5), BusyWarn: fcpUtilWarn, BusyBad: fcpUtilBad})
	}
	return out
}

func TestPortNotesAndStates(t *testing.T) {
	slow := lifs(30, 35, 25, 40)
	slow[3].LatMs, slow[3].Busy = fp(14), fp(40) // slow alone, not busy
	for _, c := range []struct {
		name  string
		ports []TargetPortHealth
		want  string // "" = no note
	}{
		{"all fine", lifs(30, 35, 25, 40), ""},
		{"one of four busy", lifs(30, 35, 25, 92), "1 of 4 NetApp LIFs busy (lif_fc_b2 92%)"},
		{"all busy", lifs(91, 95, 92, 99), "all 4 NetApp LIFs busy, worst lif_fc_b2 99%"},
		{"two of four busy: one line, worst only", lifs(30, 96, 25, 97), "2 of 4 NetApp LIFs busy, worst lif_fc_b2 97%"},
		{"one slow by latency only", slow, "1 of 4 NetApp LIFs slow (lif_fc_b2 14 ms)"},
		{"single port is no comparison", lifs(95)[:1], ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			judgePorts(c.ports)
			got := strings.Join(portNotes(c.ports), "|")
			if c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
				t.Errorf("got %q want %q", got, c.want)
			}
		})
	}
}

// read answers a fixed set of series by metric name found in the query.
func fakeRead(series map[string]map[string]float64) perfRead {
	return func(q string, key func(map[string]string) string) map[string]float64 {
		for name, m := range series {
			if strings.Contains(q, name) {
				return m
			}
		}
		return nil
	}
}

func TestReadTargetPortsVariants(t *testing.T) {
	paths := []topology.PathRow{{Fabric: "B", Targets: []topology.Target{
		{WWPN: "20:01", Cluster: "ntap-01", LIF: "lif_fc_b2", HomeNode: "ntap-01-02", HomePort: "0f", Switch: "mds-b", SwitchPort: "fc1/5"},
		{WWPN: "50:00:09:7a", Array: "000197900412", FEPort: "FA-1D:4"},
		{WWPN: "20:99"}, // no name from any source: left out
	}}}
	for _, c := range []struct {
		name   string
		series map[string]map[string]float64
		lat    float64
		busy   *float64
		mbps   float64
	}{
		{"fcp_lif names", map[string]map[string]float64{
			"fcp_lif_avg_latency": {"ntap-01/lif_fc_b2": 9.5}, "fcp_lif_read_data": {"ntap-01/lif_fc_b2": 3e6}, "fcp_lif_write_data": {"ntap-01/lif_fc_b2": 1e6},
			"fcp_util_percent": {"ntap-01/ntap-01-02/0f": 92}}, 9.5, fp(92), 4},
		{"read and write latency only, total data", map[string]map[string]float64{
			"fcp_lif_avg_read_latency": {"ntap-01/lif_fc_b2": 6}, "fcp_lif_avg_write_latency": {"ntap-01/lif_fc_b2": 8}, "fcp_lif_total_data": {"ntap-01/lif_fc_b2": 5e6},
			"fcp_util_percent": {"ntap-01/ntap-01-02/0f": 50}}, 8, fp(50), 5},
		{"no LIF object: the node port's latency", map[string]map[string]float64{
			"fcp_avg_read_latency": {"ntap-01/ntap-01-02/0f": 3}, "fcp_util_percent": {"ntap-01/ntap-01-02/0f": 50}}, 3, fp(50), -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			ports := readTargetPorts(fakeRead(c.series), targetPortsOf(paths))
			if len(ports) != 2 {
				t.Fatalf("%d ports, want 2 (NetApp LIF and PowerMax port)", len(ports))
			}
			var na TargetPortHealth
			for _, p := range ports {
				if p.Platform == "netapp" {
					na = p
				}
			}
			if na.LatMs == nil || *na.LatMs != c.lat {
				t.Errorf("latency %v, want %v", na.LatMs, c.lat)
			}
			if c.busy != nil && (na.Busy == nil || *na.Busy != *c.busy) {
				t.Errorf("busy %v, want %v", na.Busy, *c.busy)
			}
			if c.mbps >= 0 && (na.MBps == nil || *na.MBps != c.mbps) {
				t.Errorf("MB/s %v, want %v", na.MBps, c.mbps)
			}
		})
	}
}

func TestPowerMaxPortLatencyFallback(t *testing.T) {
	ports := targetPortsOf([]topology.PathRow{{Targets: []topology.Target{{WWPN: "50:1", Array: "000197900412", FEPort: "FA-1D:4"}}}})
	got := readTargetPorts(fakeRead(map[string]map[string]float64{
		"fe_port_percent_busy": {"000197900412/FA-1D:4": 80}, "fe_port_write_response_time": {"000197900412/FA-1D:4": 3}, "fe_port_host_mbs": {"000197900412/FA-1D:4": 120}}), ports)
	if p := got[0]; p.LatMs == nil || *p.LatMs != 3 || *p.Busy != 80 || *p.MBps != 120 {
		t.Errorf("port %+v", p)
	}
	// Unisphere sends no per-port latency: busy still shown, latency nil, no crash.
	ports = targetPortsOf([]topology.PathRow{{Targets: []topology.Target{{WWPN: "50:1", Array: "000197900412", FEPort: "FA-1D:4"}}}})
	got = readTargetPorts(fakeRead(map[string]map[string]float64{"fe_port_percent_busy": {"000197900412/FA-1D:4": 80}}), ports)
	if got[0].LatMs != nil {
		t.Errorf("latency %v from nowhere", got[0].LatMs)
	}
}

func TestTargetPortVerdict(t *testing.T) {
	for _, c := range []struct {
		name  string
		ports []TargetPortHealth
		slow  bool
		want  string
	}{
		{"one of four busy", lifs(30, 35, 25, 92), true, "port-one-of-n"},
		{"all busy", lifs(91, 95, 92, 99), true, "port-all-busy"},
		{"all fine", lifs(30, 35, 25, 40), true, ""},
		{"VM not slow", lifs(30, 35, 25, 92), false, ""},
		{"one port only", lifs(92)[:1], true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			judgePorts(c.ports)
			d := &Diagnosis{tports: c.ports}
			d.VM.Slow = c.slow
			var code, title string
			targetPortVerdict(d, "netapp", func(_, cs, ti, _ string, _ ...string) { code, title = cs, ti })
			if code != c.want {
				t.Errorf("case %q (%s), want %q", code, title, c.want)
			}
		})
	}
}

// A slow LIF with no busy number (no fcp_util_percent: port speed not numeric)
// must not crash judgePorts.
func TestJudgePortsSlowWithoutBusy(t *testing.T) {
	ports := lifs(30, 30, 30, 30)
	for i := range ports {
		ports[i].Busy = nil
	}
	ports[3].LatMs = fp(40)
	judgePorts(ports)
	if ports[3].State != "bad" || !ports[3].Slow {
		t.Errorf("port %+v, want bad and slow", ports[3])
	}
}

func TestPowerMaxPortMBsFromReadWritten(t *testing.T) {
	k := "000197900412/FA-1D:4"
	ports := targetPortsOf([]topology.PathRow{{Targets: []topology.Target{{WWPN: "50:1", Array: "000197900412", FEPort: "FA-1D:4"}}}})
	got := readTargetPorts(fakeRead(map[string]map[string]float64{
		"fe_port_percent_busy": {k: 10}, "fe_port_mb_read": {k: 30}, "fe_port_mb_written": {k: 12}}), ports)
	if p := got[0]; p.MBps == nil || *p.MBps != 42 {
		t.Errorf("MB/s %v, want 42", p.MBps)
	}
}

func TestNodePortKey(t *testing.T) {
	if a, b := nodePortKey("c", "Node-01", "port.1A"), nodePortKey("c", "node-01 ", "1a"); a != b {
		t.Errorf("%q != %q", a, b)
	}
}
