package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestRootCauses(t *testing.T) {
	dm := &topology.DeviceMap{
		LUNs: []topology.DMLUN{
			{Array: "A1", Groups: []string{"SG_BUSY"}},                                   // 0: on a busy director
			{Array: "A2", Groups: []string{"SG_LONE"}},                                   // 1: lone slow group
			{PFSystem: "pf1", PFPool: "SP1", PFVolume: "v1"},                             // 2: PowerFlex, rebuilding pool
			{NACluster: "c1", NASVM: "svm", NAVolume: "vol1", NAAggr: "aggr1"},           // 3: ONTAP
			{Array: "A3", Groups: []string{"G1"}}, {Array: "A3", Groups: []string{"G2"}}, // 4, 5
			{Array: "A3", Groups: []string{"G3"}}, {Array: "A2", Groups: []string{"SG_FINE"}}, // 6, 7
		},
		NAAggr: map[string]string{"c1/svm/vol1": "aggr1"},
	}
	vm := func(name, host string, luns ...int32) topology.DMVM {
		return topology.DMVM{VC: "vc", Name: name, Host: host, LUNs: luns}
	}
	dm.VMs = []topology.DMVM{
		vm("pmax-busy", "h1", 0, 2), // PowerMax first, even with a slow PowerFlex volume too
		vm("pmax-lone", "h1", 1),
		vm("pflex", "h2", 2),
		vm("ontap", "h2", 3),
		vm("drain", "h3", 7), // nothing slow on the array, host port is slow drain
		vm("guest", "h4", 7), // nothing slow anywhere
		vm("a3", "h4", 4, 5),
		vm("quiet", "h2", 2), // on the pool, not slow: counted on it, not under it
	}
	in := rcIn{
		dm:      dm,
		gNow:    map[string]float64{"A1/SG_BUSY": 12, "A2/SG_LONE": 9, "A3/G1": 8, "A3/G2": 7, "A3/G3": 6, "A2/SG_FINE": 1},
		gNorm:   map[string]float64{"A1/SG_BUSY": 1, "A2/SG_LONE": 1, "A3/G1": 1, "A3/G2": 1, "A3/G3": 1, "A2/SG_FINE": 1},
		ports:   map[topology.GroupKey][]string{{Array: "A1", Group: "SG_BUSY"}: {"FA-1D:4"}, {Array: "A2", Group: "SG_LONE"}: {"FA-2D:4"}},
		dirBusy: map[string]float64{"A1/FA-1D": 95, "A2/FA-2D": 30},
		pfNow:   map[string]float64{"pf1/v1": 9}, pfNorm: map[string]float64{"pf1/v1": 1}, pfPool: map[string]string{"pf1/v1": "SP1"},
		rebuild: map[string]float64{"pf1/SP1": 1e8},
		naNow:   map[string]float64{"c1/svm/vol1": 7},
		culprits: []CongestedPort{{Switch: "mds1", Port: "fc1/1", Kind: "host", Host: "vc/h3", Role: "culprit", Cause: "slow-drain"},
			{Switch: "mds1", Port: "fc1/2", Kind: "isl", Role: "spreading", Cause: "isl-tx"}},
		slow:   []string{"vc/pmax-busy", "vc/pmax-lone", "vc/pflex", "vc/ontap", "vc/drain", "vc/guest", "vc/a3"},
		dirBad: 80,
	}
	out := rootCauses(in)
	for _, tc := range []struct{ vm, cause string }{
		{"pmax-busy", "director:A1"}, {"pmax-lone", "group:A2/SG_LONE"}, {"pflex", "pool:pf1/SP1"},
		{"ontap", "aggr:c1/aggr1"}, {"drain", "fabric:slow-drain"}, {"guest", "host:vc/h4"}, {"a3", "array:A3"},
	} {
		if got := out.vmCause["vc/"+tc.vm]; got != tc.cause {
			t.Errorf("%s: cause %q, want %q", tc.vm, got, tc.cause)
		}
	}
	if _, ok := out.vmCause["vc/quiet"]; ok {
		t.Error("a VM that is not slow got a cause")
	}
	for _, tc := range []struct {
		key           string
		objects, vmOn int
	}{
		{"director:A1", 1, 1}, {"pool:pf1/SP1", 1, 3}, {"array:A3", 3, 1}, {"fabric:slow-drain", 1, 1}, {"aggr:c1/aggr1", 1, 1},
	} {
		c := out.causes[tc.key]
		if c == nil {
			t.Errorf("no cause %s", tc.key)
			continue
		}
		if c.Objects != tc.objects || c.VMsOn != tc.vmOn {
			t.Errorf("%s: %d objects, %d VMs on it; want %d, %d", tc.key, c.Objects, c.VMsOn, tc.objects, tc.vmOn)
		}
	}
	if c := out.causes["director:A1"]; c.Busy == nil || *c.Busy != 95 || len(c.Items) != 1 || c.Items[0] != "FA-1D" {
		t.Errorf("director: %+v", c)
	}
	if !out.causes["pool:pf1/SP1"].Rebuilding {
		t.Error("pool not rebuilding")
	}
	if out.arrays["A1"] != "director" || out.arrays["A3"] != "array" || out.arrays["A2"] != "group" {
		t.Errorf("arrays %v", out.arrays)
	}
	if _, ok := out.causes["fabric:isl-tx"]; ok {
		t.Error("an ISL became a host-side fabric cause")
	}
}

func TestCounterQueries(t *testing.T) {
	if p := ticksPct(2.16e14); p != 100 {
		t.Errorf("TxWait from a counter's first sample: %v%%, want 100", p)
	}
	for _, tc := range []struct{ q, want string }{
		{counterInc("sanset_mds_port_credit_loss_total", "", "24h"), "sum_over_time((increase(sanset_mds_port_credit_loss_total[15m]) <= 1800)[24h:15m])"},
		{counterInc("sanset_mds_port_txwait_total", `{port="fc1/1"}`, "15m"), `(increase(sanset_mds_port_txwait_total{port="fc1/1"}[15m]) <= 7.2e+08)`},
		{counterPeak("sanset_mds_port_txwait_total", ""), "max_over_time((increase(sanset_mds_port_txwait_total[15m]) <= 7.2e+08)[24h:15m])"},
	} {
		if tc.q != tc.want {
			t.Errorf("got %s\nwant %s", tc.q, tc.want)
		}
	}
	if !strings.Contains(counterInc("sanset_mds_port_timeout_discards_total", "", "1h"), "<= 3.6e+07)[1h:15m]") {
		t.Error("discards bound")
	}
}
