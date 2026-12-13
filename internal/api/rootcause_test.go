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
		{counterInc("sanset_mds_port_credit_loss_total", "", "24h"), "sum_over_time((increase(sanset_mds_port_credit_loss_total[15m]) <= 1800 and tfirst_over_time(sanset_mds_port_credit_loss_total[1h]) <= time() - 900)[24h:15m])"},
		{counterInc("sanset_mds_port_txwait_total", `{port="fc1/1"}`, "15m"), `(increase(sanset_mds_port_txwait_total{port="fc1/1"}[15m]) <= 7.2e+08 and tfirst_over_time(sanset_mds_port_txwait_total{port="fc1/1"}[1h]) <= time() - 900)`},
		{counterPeak("sanset_mds_port_txwait_total", ""), "max_over_time((increase(sanset_mds_port_txwait_total[15m]) <= 7.2e+08 and tfirst_over_time(sanset_mds_port_txwait_total[1h]) <= time() - 900)[24h:15m])"},
	} {
		if tc.q != tc.want {
			t.Errorf("got %s\nwant %s", tc.q, tc.want)
		}
	}
	if !strings.Contains(counterInc("sanset_mds_port_timeout_discards_total", "", "1h"), "<= 3.6e+07 and ") {
		t.Error("discards bound")
	}
}

// Write-only slowness: an array near its write-pending limit and an SRDF/S
// RDF group each take their slow groups whose reads are normal; a group
// whose reads are slow too stays on its own, and a busy director comes first.
func TestRootCausesWriteOnly(t *testing.T) {
	dm := &topology.DeviceMap{LUNs: []topology.DMLUN{
		{Array: "WP", Groups: []string{"W1"}}, {Array: "WP", Groups: []string{"W2"}}, // 0, 1: write pending
		{Array: "WP", Groups: []string{"WREAD"}}, // 2: reads slow too
		{Array: "WP", Groups: []string{"WDIR"}},  // 3: on a busy director
		{Array: "R1", Groups: []string{"S1"}},    // 4: SRDF/S slow
		{Array: "R1", Groups: []string{"S2"}},    // 5: SRDF/S fast
	}}
	vm := func(name string, luns ...int32) topology.DMVM {
		return topology.DMVM{VC: "vc", Name: name, Host: "h", LUNs: luns}
	}
	dm.VMs = []topology.DMVM{vm("w1", 0), vm("w2", 1), vm("wread", 2), vm("wdir", 3), vm("s1", 4), vm("s2", 5)}
	one := map[string]float64{}
	for _, k := range []string{"WP/W1", "WP/W2", "WP/WREAD", "WP/WDIR", "R1/S1", "R1/S2"} {
		one[k] = 1
	}
	in := rcIn{
		dm:      dm,
		gNow:    map[string]float64{"WP/W1": 9, "WP/W2": 7, "WP/WREAD": 8, "WP/WDIR": 8, "R1/S1": 8, "R1/S2": 8},
		gNorm:   one,
		gRead:   map[string]float64{"WP/W1": 0.8, "WP/W2": 0.7, "WP/WREAD": 6, "WP/WDIR": 0.5, "R1/S1": 0.6, "R1/S2": 0.6},
		ports:   map[topology.GroupKey][]string{{Array: "WP", Group: "WDIR"}: {"FA-1D:4"}},
		dirBusy: map[string]float64{"WP/FA-1D": 95},
		wp:      map[string]float64{"WP": 82.4, "R1": 20},
		sync:    map[string]rdfSync{"R1/S1": {"11", "R9"}, "R1/S2": {"12", "R9"}},
		rdfs:    map[string]float64{"R1/11": 4.2, "R1/12": 0.5},
		slow:    []string{"vc/w1", "vc/w2", "vc/wread", "vc/wdir", "vc/s1", "vc/s2"},
		dirBad:  80,
	}
	out := rootCauses(in)
	for vm, want := range map[string]string{"w1": "writepend:WP", "w2": "writepend:WP", "wread": "group:WP/WREAD", "wdir": "director:WP",
		"s1": "srdf:R1/11", "s2": "group:R1/S2"} {
		if got := out.vmCause["vc/"+vm]; got != want {
			t.Errorf("%s: cause %q, want %q", vm, got, want)
		}
	}
	if c := out.causes["writepend:WP"]; c == nil || c.Objects != 2 || c.Count != 2 || deref(c.Pending) != 82.4 || c.Members[0] != "W1" {
		t.Errorf("write pending: %+v", c)
	} else if got := causeText(*c); got != "PowerMax WP cache write pending 82%, writes slow" {
		t.Errorf("text: %q", got)
	}
	if c := out.causes["srdf:R1/11"]; c == nil || c.Objects != 1 || c.Group != "11" || c.Remote != "R9" || deref(c.RDFTime) != 4.2 {
		t.Errorf("srdf: %+v", c)
	}
	if out.arrays["WP"] != "director" || out.arrays["R1"] != "srdf" {
		t.Errorf("arrays: %v", out.arrays)
	}
	// Without read numbers nothing is called write-only.
	in.gRead = nil
	if out := rootCauses(in); out.causes["writepend:WP"] != nil || out.causes["srdf:R1/11"] != nil {
		t.Error("write-only causes without reads")
	}
}

// A slow VM whose LUNs no array reports on (Unisphere not configured, or not
// polled) gets no cause: "host side, storage normal" would be a guess. One
// whose array reports normal numbers is still host side.
func TestRootCauseStorageNotRead(t *testing.T) {
	dm := &topology.DeviceMap{
		LUNs: []topology.DMLUN{{Array: "A1", Groups: []string{"SG_UNREAD"}}, {Array: "A2", Groups: []string{"SG_FINE"}}},
		VMs: []topology.DMVM{{VC: "vc", Name: "unread", Host: "h1", LUNs: []int32{0}}, {VC: "vc", Name: "fine", Host: "h2", LUNs: []int32{1}},
			// Devices on no known array: the array's inventory never came in (its
			// Unisphere down since the collector started; sansim bad day, small scale).
			{VC: "vc", Name: "nfs", Host: "h3"}, {VC: "vc", Name: "partly", Host: "h2", LUNs: []int32{1}, Unplaced: 2}},
	}
	out := rootCauses(rcIn{dm: dm, gNow: map[string]float64{"A2/SG_FINE": 1}, gNorm: map[string]float64{"A2/SG_FINE": 1},
		slow: []string{"vc/unread", "vc/fine", "vc/nfs", "vc/partly"}, dirBad: 80})
	for _, n := range []string{"unread", "partly"} {
		if c, ok := out.vmCause["vc/"+n]; ok {
			t.Errorf("VM %s on an unread array got cause %q", n, c)
		}
	}
	if c := out.vmCause["vc/nfs"]; c != "host:vc/h3" {
		t.Errorf("VM with no SAN device (NFS): cause %q, want host:vc/h3", c)
	}
	if c := out.vmCause["vc/fine"]; c != "host:vc/h2" {
		t.Errorf("VM on a normal array: cause %q, want host:vc/h2", c)
	}
}

// A slow VM with normal storage behind a bad FI goes under the FI, not the
// host side; one behind a bad array stays under the array.
func TestRootCausesFI(t *testing.T) {
	dm := &topology.DeviceMap{LUNs: []topology.DMLUN{{Array: "A1", Groups: []string{"SG_OK"}}, {Array: "A2", Groups: []string{"SG_SLOW"}}}}
	dm.VMs = []topology.DMVM{
		{VC: "vc", Name: "behind-fi", Host: "h1", LUNs: []int32{0}},
		{VC: "vc", Name: "array-slow", Host: "h1", LUNs: []int32{1}},
		{VC: "vc", Name: "elsewhere", Host: "h2", LUNs: []int32{0}},
	}
	in := rcIn{dm: dm,
		gNow: map[string]float64{"A1/SG_OK": 1, "A2/SG_SLOW": 9}, gNorm: map[string]float64{"A1/SG_OK": 1, "A2/SG_SLOW": 1},
		slow:    []string{"vc/behind-fi", "vc/array-slow", "vc/elsewhere"},
		fiBad:   fiBad{"ucs-03/B": "2 of 8 uplinks down, the rest 82% busy"},
		hostFIs: map[string][]string{"vc/h1": {"ucs-03/A", "ucs-03/B"}, "vc/h2": {"ucs-04/A", "ucs-04/B"}},
	}
	out := rootCauses(in)
	for vm, want := range map[string]string{"behind-fi": "fi:ucs-03/B", "array-slow": "group:A2/SG_SLOW", "elsewhere": "host:vc/h2"} {
		if got := out.vmCause["vc/"+vm]; got != want {
			t.Errorf("%s: %q, want %q", vm, got, want)
		}
	}
	c := out.causes["fi:ucs-03/B"]
	if c == nil || c.Kind != "fi" || c.Hosts != 1 || c.VMsOn != 2 || c.Count != 1 || !strings.Contains(causeText(*c), "FI-B of ucs-03: 2 of 8") {
		t.Errorf("cause %+v", c)
	}
}
